// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package logging resolves the one knob chaos-lab has for how much it says.
//
// It exists because the level was hardcoded to INFO in two places — the host's plugin
// logger and the chaos-lab-exec-scenario bridge — which made a read-only command like `chaos-lab list`
// print five lines of plugin lifecycle before its two-line table, and gave no way to
// turn detail UP when something was actually wrong. The second half cost more: the only
// way to see more was to add prints and rebuild.
package logging

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
)

// EnvVar is the environment variable that sets the level. It is read rather than passed
// as a flag on purpose: the bridge and the scenario child are SEPARATE PROCESSES that
// inherit the host's environment, so one variable reaches all three without threading a
// flag through every subcommand and then through the plugin launch path.
const EnvVar = "CHAOS_LAB_LOG_LEVEL"

// FlagName is the command-line spelling of the same knob, and levelNames is what both
// the flag's errors and the root help text call the accepted values.
//
// Only the long form is claimed. A single-letter -v would be a global reservation taken
// out of a namespace ~20 subcommands parse for themselves — three of them already define
// short flags — and -v is the natural short for `version`, which chaos-lab has.
const (
	FlagName   = "--log-level"
	levelNames = "debug, info, warn, error"
)

// ParseLevel maps a level name to a slog level. ok is false for anything unrecognized,
// which the two callers treat differently on purpose — see Level and ApplyFlag. It is
// the ONE place a name becomes a level, so the flag and the variable cannot drift.
func ParseLevel(s string) (slog.Level, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug, true
	case "info":
		return slog.LevelInfo, true
	case "warn", "warning":
		return slog.LevelWarn, true
	case "error":
		return slog.LevelError, true
	default:
		return slog.LevelInfo, false
	}
}

// ApplyFlag consumes a --log-level flag out of args, applies it, and returns args with
// the flag removed. Callers hand it os.Args[1:] before the CLI dispatcher sees them.
//
// It reads raw argv rather than being a field on each command struct because
// hashicorp/cli dispatches on argv and every subcommand parses its OWN go-flags struct:
// there is no shared flag set to hang a global on. The alternative was the same field
// repeated in ~20 structs, which the next command added would forget.
//
// "Applies" means it SETS EnvVar rather than stashing a level somewhere in this package.
// That is the whole reason the flag can work at all: the chaos-lab-exec-scenario bridge and the
// scenario child are separate processes that inherit the host's environment, and EnvVar
// is already what they read. It also settles precedence without a second rule — the flag
// overwrites the variable, so flag beats env beats default, with ParseLevel behind all
// three. The value written back is the canonical name, so what a child inherits is never
// the user's spelling.
//
// Scanning stops at a bare "--": everything past it is some child's argv, not ours.
//
// An unrecognized value is an ERROR here, where Level ignores one. The variable is
// usually set once in a shell profile, so failing every chaos-lab command over a stale typo is
// the worse trade; a flag was typed deliberately, seconds ago, and silently getting INFO
// when you asked for debug is the exact frustration the flag exists to end.
func ApplyFlag(args []string) ([]string, error) {
	rest := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		var raw string
		switch {
		case arg == "--":
			return append(rest, args[i:]...), nil
		case arg == FlagName:
			if i+1 >= len(args) {
				return nil, fmt.Errorf("%s needs a value (%s)", FlagName, levelNames)
			}
			i++
			raw = args[i]
		case strings.HasPrefix(arg, FlagName+"="):
			raw = strings.TrimPrefix(arg, FlagName+"=")
		default:
			rest = append(rest, arg)
			continue
		}
		level, ok := ParseLevel(raw)
		if !ok {
			return nil, fmt.Errorf("unknown %s %q (want %s)", FlagName, raw, levelNames)
		}
		if err := os.Setenv(EnvVar, level.String()); err != nil {
			return nil, fmt.Errorf("setting %s: %w", EnvVar, err)
		}
	}
	return rest, nil
}

// FlagHelp is the Global options block the root help appends, so the knob is findable at
// the moment it is wanted — which is when something is already wrong. heading styles the
// block's title.
func FlagHelp(heading func(...string) string) string {
	return fmt.Sprintf(
		heading("Global options")+":\n"+
			"    %s=<level>  How much chaos-lab says: %s (default info).\n"+
			"                         Also settable as $%s, which the\n"+
			"                         chaos-lab-exec-scenario bridge and the scenario child\n"+
			"                         inherit.\n",
		FlagName, levelNames, EnvVar,
	)
}

// Level resolves EnvVar to a slog level, defaulting to INFO.
//
// The default stays INFO deliberately. The noise this package was written for is fixed
// by moving the lifecycle narration ("loaded scenario plugin", "bridge ready") DOWN to
// DEBUG, not by raising the floor — lowering the default to WARN would also silence the
// slow-start heartbeat, which exists precisely to tell a user that a cold .NET bridge is
// working rather than hung, and would quieten a `run` that is meant to stay loud.
//
// An unrecognized value falls back to the default rather than erroring: failing a
// command over a typo in a log setting is a worse trade than ignoring it.
func Level() slog.Level {
	level, _ := ParseLevel(os.Getenv(EnvVar))
	return level
}

// Handler builds the text handler both processes log through, at the resolved level.
// Callers pass os.Stderr: stdout carries piped output on the host and the go-plugin
// handshake in the bridge, so neither can afford diagnostics.
func Handler(w io.Writer) slog.Handler {
	return slog.NewTextHandler(w, &slog.HandlerOptions{Level: Level()})
}
