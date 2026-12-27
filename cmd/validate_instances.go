// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package cmd

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/runatlantis/atlantis/server/core/federation"
)

// ValidateInstancesCmd checks an installation map before it's deployed, with
// the same rules an instance applies when it starts.
type ValidateInstancesCmd struct {
	Stdout io.Writer
}

// Init returns the runnable cobra command.
func (v *ValidateInstancesCmd) Init() *cobra.Command {
	return &cobra.Command{
		Use:   "validate-instances <file>",
		Short: "Check a federation mode installation map",
		Long: `Checks the installation map that federation mode instances share, and prints
who owns what and the map's hash. It applies the rules every instance applies at startup, so run
it in CI for changes to the map. It doesn't contact GitHub.`,
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(_ *cobra.Command, args []string) error {
			return v.run(args[0])
		},
	}
}

func (v *ValidateInstancesCmd) run(file string) error {
	m, err := federation.Load(file)
	if err != nil {
		return err
	}
	w := tabwriter.NewWriter(v.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "INSTANCE\tCOMMAND\tGITHUB ACCOUNT\tOWNED DIRECTORIES")
	for _, instance := range m.Instances() {
		owned := instance.OwnedDirs
		if instance.Name == m.DefaultInstance {
			owned = slices.Concat(owned, []string{"(everything else)"})
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", instance.Name, instance.Command, instance.Login(), strings.Join(owned, " "))
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if m.SharedCommand != "" {
		fmt.Fprintf(v.Stdout, "\nEvery instance also answers to %q.\n", m.SharedCommand)
	}
	automerge := "off"
	if m.Automerge.Enabled {
		automerge = "on"
		if m.Automerge.Method != "" {
			automerge += ", method " + m.Automerge.Method
		}
		if m.Automerge.DisableLabel != "" {
			automerge += fmt.Sprintf(", except with label %q", m.Automerge.DisableLabel)
		}
	}
	fmt.Fprintf(v.Stdout, "\nAutomerge: %s.\n", automerge)
	fmt.Fprintf(v.Stdout, "\nSHA-256: %s\n", m.Hash())
	return nil
}
