// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package federation

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"

	tally "github.com/uber-go/tally/v4"
)

// Revision says which installation map an instance uses. Instances whose
// hashes differ can disagree on who owns a directory.
type Revision struct {
	Instance string `json:"instance"`
	// SHA256 is the map's Hash.
	SHA256 string `json:"sha256"`
}

// Revision returns the revision of the map this instance uses.
func (s *Scope) Revision() Revision {
	return Revision{Instance: s.Instance.Name, SHA256: s.Map.Hash()}
}

// Report sets the metric federation_installation_map_info, which is always 1
// and has the revision in its labels. The label isn't "instance", because
// Prometheus uses that for the scraped address.
func (r Revision) Report(scope tally.Scope) {
	scope.SubScope("federation").Tagged(map[string]string{
		"federation_instance": r.Instance,
		"sha256":              r.SHA256,
	}).Gauge("installation_map_info").Update(1)
}

// hashedMap is what Hash covers. Hashes of all instances change if its JSON
// does, also for the same map, so give new fields omitempty.
type hashedMap struct {
	SharedCommand   string           `json:"shared_command"`
	DefaultInstance string           `json:"default_instance"`
	Automerge       hashedAutomerge  `json:"automerge"`
	Instances       []hashedInstance `json:"instances"`
}

type hashedAutomerge struct {
	Enabled      bool   `json:"enabled"`
	Method       string `json:"method"`
	DisableLabel string `json:"disable_label"`
}

type hashedInstance struct {
	Name       string   `json:"name"`
	Bot        string   `json:"bot"`
	User       string   `json:"user"`
	Command    string   `json:"command"`
	StatusName string   `json:"status_name"`
	Address    string   `json:"address"`
	OwnedDirs  []string `json:"owned_dirs"`
}

// Hash returns the hex SHA-256 of what the map means. Maps that differ only in
// comments, formatting, order or spelled-out defaults have the same hash.
func (m *Map) Hash() string {
	hashed := hashedMap{
		SharedCommand:   m.SharedCommand,
		DefaultInstance: m.DefaultInstance,
		Automerge:       hashedAutomerge(m.Automerge),
	}
	for _, i := range m.Instances() {
		dirs := slices.Clone(i.OwnedDirs)
		slices.Sort(dirs)
		hashed.Instances = append(hashed.Instances, hashedInstance{
			Name: i.Name, Bot: i.Bot, User: i.User, Command: i.Command, StatusName: i.StatusName, Address: i.Address,
			OwnedDirs: append([]string{}, slices.Compact(dirs)...),
		})
	}
	data, err := json.Marshal(hashed)
	if err != nil {
		panic(fmt.Sprintf("hashing the installation map: %s", err)) // It has only strings and bools.
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
