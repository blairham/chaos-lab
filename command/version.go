// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

// VersionCommand prints the version.
type VersionCommand struct{ Meta }

// Synopsis implements cli.Command.
func (c *VersionCommand) Synopsis() string { return "Print the version" }

// Help implements cli.Command.
func (c *VersionCommand) Help() string { return "Usage: chaos-lab version" }

// Run implements cli.Command.
func (c *VersionCommand) Run([]string) int {
	c.UI.Output(Name + " " + Version)
	return 0
}
