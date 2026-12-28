package kubedb_test

import (
	"context"
	"strings"
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/runatlantis/atlantis/server/core/db"
	"github.com/runatlantis/atlantis/server/core/db/dbtest"
	"github.com/runatlantis/atlantis/server/core/kube/kubedb"
	"github.com/runatlantis/atlantis/server/core/kube/kubetest"
	"github.com/runatlantis/atlantis/server/events/command"
	"github.com/runatlantis/atlantis/server/events/models"
	. "github.com/runatlantis/atlantis/testing"
)

func newDB(t *testing.T) (*kubedb.KubeDB, client.Client, string) {
	c, ns := kubetest.Client(t)
	d, err := kubedb.New(kubedb.Config{Client: c, Namespace: ns, Identity: "atlantis-0"})
	Ok(t, err)
	return d, c, ns
}

func TestConformance(t *testing.T) {
	dbtest.Run(t, func(t *testing.T) db.Database {
		d, _, _ := newDB(t)
		return d
	})
}

func TestUnlockByPullMatchesRepoExactly(t *testing.T) {
	d, _, _ := newDB(t)
	lock := func(repo string) models.ProjectLock {
		return models.ProjectLock{
			Project:   models.NewProject(repo, ".", ""),
			Pull:      models.PullRequest{Num: 1, BaseRepo: models.Repo{FullName: repo}},
			Workspace: "default",
			Time:      time.Now(),
		}
	}
	_, _, err := d.TryLock(lock("org/repo"))
	Ok(t, err)
	_, _, err = d.TryLock(lock("org/repo2"))
	Ok(t, err)

	unlocked, err := d.UnlockByPull(models.Repo{FullName: "org/repo"}, 1)
	Ok(t, err)
	Equals(t, 1, len(unlocked))
	remaining, err := d.List()
	Ok(t, err)
	Equals(t, "org/repo2", remaining[0].Project.RepoFullName)
}

func TestLockDoesNotStoreCredentials(t *testing.T) {
	d, c, ns := newDB(t)
	l := models.ProjectLock{
		Project:   models.NewProject("org/repo", ".", ""),
		Pull:      models.PullRequest{Num: 1, Body: "long body", BaseRepo: models.Repo{CloneURL: "https://user:s3cret@github.com/org/repo.git"}},
		Workspace: "default",
		Time:      time.Now(),
	}
	_, _, err := d.TryLock(l)
	Ok(t, err)

	var leases coordinationv1.LeaseList
	Ok(t, c.List(context.Background(), &leases, client.InNamespace(ns)))
	Equals(t, 1, len(leases.Items))
	for k, v := range leases.Items[0].Annotations {
		Assert(t, !strings.Contains(v, "s3cret"), "annotation %s leaks credentials", k)
	}
}

func TestPlanHolderIsTheReplicaThatPlanned(t *testing.T) {
	c, ns := kubetest.Client(t)
	a, err := kubedb.New(kubedb.Config{Client: c, Namespace: ns, Identity: "atlantis-0"})
	Ok(t, err)
	b, err := kubedb.New(kubedb.Config{Client: c, Namespace: ns, Identity: "atlantis-1"})
	Ok(t, err)
	repo := models.Repo{FullName: "org/repo", VCSHost: models.VCSHost{Hostname: "github.com"}}
	pull := models.PullRequest{Num: 3, HeadCommit: "sha", BaseRepo: repo}
	plan := command.ProjectResult{Command: command.Plan, RepoRelDir: ".", Workspace: "default",
		ProjectCommandOutput: command.ProjectCommandOutput{PlanSuccess: &models.PlanSuccess{TerraformOutput: "Plan: 1 to add"}}}

	holder, err := a.PlanHolder(repo, 3)
	Ok(t, err)
	Equals(t, "", holder)

	_, err = a.UpdatePullWithResults(pull, []command.ProjectResult{plan})
	Ok(t, err)
	holder, err = b.PlanHolder(repo, 3)
	Ok(t, err)
	Equals(t, "atlantis-0", holder)

	// Non-plan updates from other replicas keep the holder.
	policy := plan
	policy.Command = command.PolicyCheck
	_, err = b.UpdatePullWithResults(pull, []command.ProjectResult{policy})
	Ok(t, err)
	Ok(t, b.UpdateProjectStatus(pull, "default", ".", "", models.AppliedPlanStatus))
	holder, err = b.PlanHolder(repo, 3)
	Ok(t, err)
	Equals(t, "atlantis-0", holder)

	// A new plan elsewhere moves it.
	_, err = b.UpdatePullWithResults(pull, []command.ProjectResult{plan})
	Ok(t, err)
	holder, err = a.PlanHolder(repo, 3)
	Ok(t, err)
	Equals(t, "atlantis-1", holder)
}

func TestPullStatusExistsIgnoresVCSHost(t *testing.T) {
	d, _, _ := newDB(t)
	pull := models.PullRequest{Num: 4, HeadCommit: "sha", BaseRepo: models.Repo{FullName: "org/repo", VCSHost: models.VCSHost{Hostname: "gitlab.example.com"}}}
	ok, err := d.PullStatusExists("org/repo", 4)
	Ok(t, err)
	Assert(t, !ok, "no status yet")
	_, err = d.UpdatePullWithResults(pull, []command.ProjectResult{{Command: command.Plan, RepoRelDir: ".", Workspace: "default",
		ProjectCommandOutput: command.ProjectCommandOutput{PlanSuccess: &models.PlanSuccess{TerraformOutput: "x"}}}})
	Ok(t, err)
	ok, err = d.PullStatusExists("org/repo", 4)
	Ok(t, err)
	Assert(t, ok, "status must be found without the VCS host")
	ok, _ = d.PullStatusExists("org/repo", 5)
	Assert(t, !ok, "other pull must not match")
	Ok(t, d.DeletePullStatus(pull))
	ok, _ = d.PullStatusExists("org/repo", 4)
	Assert(t, !ok, "deleted status must be gone")
}

// If its CRD is outdated, the API server drops the policy check state without
// an error. A plan must not be recorded as if no policies applied to it.
func TestPolicyCheckNotStored(t *testing.T) {
	d, c, _ := newDB(t)
	ctx := context.Background()
	getCRD := func() (*unstructured.Unstructured, map[string]any) {
		crd := &unstructured.Unstructured{}
		crd.SetGroupVersionKind(schema.GroupVersionKind{Group: "apiextensions.k8s.io", Version: "v1", Kind: "CustomResourceDefinition"})
		Ok(t, c.Get(ctx, client.ObjectKey{Name: "pullstatuses.atlantis.runatlantis.io"}, crd))
		version := crd.Object["spec"].(map[string]any)["versions"].([]any)[0].(map[string]any)
		fields, found, err := unstructured.NestedFieldNoCopy(version, "schema", "openAPIV3Schema", "properties", "spec", "properties", "projects", "items", "properties")
		Ok(t, err)
		Assert(t, found, "expected project fields in the CRD")
		return crd, fields.(map[string]any)
	}
	crd, fields := getCRD()
	field := fields["policyCheck"]
	delete(fields, "policyCheck")
	Ok(t, c.Update(ctx, crd))
	plan := command.ProjectResult{
		Command: command.Plan, RepoRelDir: ".", Workspace: "default", PolicyCheckRequired: true,
		ProjectCommandOutput: command.ProjectCommandOutput{PlanSuccess: &models.PlanSuccess{TerraformOutput: "Plan: 1 to add, 0 to change, 0 to destroy."}},
	}
	pull := models.PullRequest{Num: 1, HeadCommit: "sha", BaseRepo: models.Repo{FullName: "org/repo"}}
	// The API server takes a moment to use a changed CRD.
	eventually := func(done func(error) bool) error {
		var err error
		for range 100 {
			if _, err = d.UpdatePullWithResults(pull, []command.ProjectResult{plan}); done(err) {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		return err
	}
	t.Cleanup(func() {
		crd, fields := getCRD()
		fields["policyCheck"] = field
		Ok(t, c.Update(ctx, crd))
		Ok(t, eventually(func(err error) bool { return err == nil }))
	})

	ErrContains(t, "CRD is outdated", eventually(func(err error) bool { return err != nil }))
	// Creating the record fails too, not only updating it.
	pull.Num = 2
	_, err := d.UpdatePullWithResults(pull, []command.ProjectResult{plan})
	ErrContains(t, "CRD is outdated", err)
}
