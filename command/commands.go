// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package command is the chaos-lab command line: one type per command, each
// embedding Meta, gathered by Commands into a hashicorp/cli factory.
package command

import (
	"fmt"
	"io"
	"maps"
	"os"
	"sort"
	"strings"

	"github.com/hashicorp/cli"

	"github.com/blairham/chaos-lab/internal/logging"
)

// Version is stamped via -ldflags at build time.
var Version = "dev"

// Name is the command's name.
const Name = "chaos-lab"

// Command names, shared by the factory, each command's Name and the help.
const (
	cmdList      = "list"
	cmdRun       = "run"
	cmdProviders = "providers"
	cmdHistory   = "history"
	cmdModes     = "modes"
	cmdVersion   = "version"
)

// Commands returns every command by name: chaos-lab's own and the plugin
// registry's (init, update, providers list/search/path/mirror, cache prune,
// dev ...).
func Commands(meta Meta) map[string]cli.CommandFactory {
	m := func() Meta { return meta }
	cmds := registryCommands(meta)
	providers := func() (cli.Command, error) { return &ProvidersCommand{Meta: m()}, nil }
	describe := func() (cli.Command, error) { return &ProvidersCommand{Meta: m(), describe: true}, nil }
	group := func(synopsis string) cli.CommandFactory {
		return func() (cli.Command, error) { return groupCommand(synopsis), nil }
	}
	maps.Copy(cmds, map[string]cli.CommandFactory{
		cmdList:                    func() (cli.Command, error) { return &ListCommand{Meta: m()}, nil },
		cmdRun:                     func() (cli.Command, error) { return &RunCommand{Meta: m()}, nil },
		cmdProviders:               providers,
		cmdProviders + " describe": describe,
		cmdHistory:                 func() (cli.Command, error) { return &HistoryCommand{Meta: m()}, nil },
		cmdModes:                   func() (cli.Command, error) { return &ModesCommand{Meta: m()}, nil },
		cmdVersion:                 func() (cli.Command, error) { return &VersionCommand{Meta: m()}, nil },
		"cache":                    group("Manage the plugin cache"),
		"dev":                      group("Run local builds of plugins in place of the pinned ones"),
	})
	return cmds
}

// groupCommand is a command that only holds subcommands: run alone, it
// prints its help, which lists them.
type groupCommand string

func (g groupCommand) Synopsis() string { return string(g) }
func (g groupCommand) Help() string     { return string(g) + "." }
func (g groupCommand) Run([]string) int { return cli.RunResultHelp }

// Run runs the command line with the process's streams and returns the exit
// code.
func Run(args []string) int { return RunCustom(args, os.Stdin, os.Stdout, os.Stderr) }

// RunCustom runs the command line with the given streams. Tests use it.
func RunCustom(args []string, in io.Reader, out, errOut io.Writer) int {
	meta := Meta{UI: &cli.BasicUi{Reader: in, Writer: out, ErrorWriter: errOut}, Out: out, Err: errOut}
	args, err := logging.ApplyFlag(args)
	if err != nil {
		meta.UI.Error(err.Error())
		return 1
	}
	c := &cli.CLI{
		Name:        Name,
		Version:     Version,
		Args:        args,
		Commands:    Commands(meta),
		HelpFunc:    helpFunc,
		HelpWriter:  out,
		ErrorWriter: errOut,
	}
	code, err := c.Run()
	if err != nil {
		meta.UI.Error("Error executing CLI: " + err.Error())
		return 1
	}
	return code
}

func helpFunc(commands map[string]cli.CommandFactory) string {
	var b strings.Builder
	b.WriteString("Usage: chaos-lab [-version] [-help] [--log-level=<level>] <command> [args]\n\n")
	b.WriteString("chaos-lab: run chaos and integration scenarios against environments other tools stand up.\n\n")
	b.WriteString("Commands:\n")
	names := make([]string, 0, len(commands))
	for n := range commands {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		c, err := commands[n]()
		if err != nil {
			continue
		}
		fmt.Fprintf(&b, "    %-10s %s\n", n, c.Synopsis())
	}
	b.WriteString("\nOptions:\n" + logging.FlagHelp())
	return b.String()
}
