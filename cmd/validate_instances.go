// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package cmd

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/runatlantis/atlantis/server/core/instance"
	"github.com/spf13/cobra"
)

// ValidateInstancesCmd validates an operator-owned installation map without
// starting the server.
type ValidateInstancesCmd struct {
	Stdout io.Writer
}

// Init returns the runnable Cobra command.
func (v *ValidateInstancesCmd) Init() *cobra.Command {
	return &cobra.Command{
		Use:          "validate-instances INSTALLATION.yaml",
		Short:        "Validate a multi-instance installation map",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(_ *cobra.Command, args []string) error {
			installation, err := instance.Load(args[0])
			if err != nil {
				return err
			}
			out := v.Stdout
			if out == nil {
				out = os.Stdout
			}
			_, err = fmt.Fprintf(out, "instance configuration is valid: %s\n", strings.Join(installation.Names(), ", "))
			return err
		},
	}
}
