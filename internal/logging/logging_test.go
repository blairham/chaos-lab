// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package logging

import (
	"bytes"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestLevelFromEnv(t *testing.T) {
	for _, tc := range []struct {
		env  string
		want slog.Level
	}{
		{"debug", slog.LevelDebug},
		{"DEBUG", slog.LevelDebug},
		{"  debug  ", slog.LevelDebug},
		{"info", slog.LevelInfo},
		{"warn", slog.LevelWarn},
		{"warning", slog.LevelWarn},
		{"error", slog.LevelError},
		// Unset and unrecognized both fall back to the default rather than erroring —
		// failing a command over a typo'd log setting is the worse trade.
		{"", slog.LevelInfo},
		{"lowd", slog.LevelInfo},
	} {
		t.Setenv(EnvVar, tc.env)
		if got := Level(); got != tc.want {
			t.Errorf("%s=%q -> %v, want %v", EnvVar, tc.env, got, tc.want)
		}
	}
}

// The point of the change: lifecycle narration is DEBUG, so it is absent by default and
// present when asked for. Anything a user acts on is WARN or above and always shows.
func TestHandlerHidesDebugByDefaultAndShowsItOnRequest(t *testing.T) {
	emit := func() string {
		var buf bytes.Buffer
		log := slog.New(Handler(&buf))
		log.Debug("loaded scenario plugin", "binary", "magellan-scenario")
		log.Info("waiting for scenario child to register…", "elapsed", "3s")
		log.Warn("skipping plugin that failed to load", "plugin", "broken")
		return buf.String()
	}

	t.Setenv(EnvVar, "")
	out := emit()
	if strings.Contains(out, "loaded scenario plugin") {
		t.Error("lifecycle narration must be hidden by default")
	}
	for _, want := range []string{"waiting for scenario child", "skipping plugin that failed"} {
		if !strings.Contains(out, want) {
			t.Errorf("default output lost %q — it is actionable and must survive", want)
		}
	}

	t.Setenv(EnvVar, "debug")
	if !strings.Contains(emit(), "loaded scenario plugin") {
		t.Error("debug must bring the lifecycle narration back")
	}

	t.Setenv(EnvVar, "error")
	quiet := emit()
	if strings.Contains(quiet, "skipping plugin") || strings.Contains(quiet, "waiting for") {
		t.Errorf("error level should suppress warn and info, got %q", quiet)
	}
}

// ApplyFlag is argv rewriting, which is the part of this knob most likely to be wrong in
// a way nothing else notices: the flag either never reaches the level, or it reaches it
// and is ALSO left in argv for a subcommand's go-flags parser to reject.
func TestApplyFlagStripsTheFlagAndSetsTheLevel(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		rest []string
		want slog.Level
	}{
		{"equals form before the subcommand", []string{"--log-level=debug", "up"}, []string{"up"}, slog.LevelDebug},
		{"space form after the subcommand", []string{"up", "--log-level", "warn"}, []string{"up"}, slog.LevelWarn},
		{"between a subcommand's own flags", []string{"logs", "--log-level=error", "-f"}, []string{"logs", "-f"}, slog.LevelError},
		{"case and padding, as the env var accepts", []string{"--log-level", " DEBUG "}, []string{}, slog.LevelDebug},
		{"absent leaves argv untouched", []string{"run", "-t", "compose"}, []string{"run", "-t", "compose"}, slog.LevelInfo},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(EnvVar, "")
			rest, err := ApplyFlag(tc.args)
			if err != nil {
				t.Fatalf("ApplyFlag(%q): %v", tc.args, err)
			}
			if !slices.Equal(rest, tc.rest) {
				t.Errorf("remaining args = %q, want %q — the dispatcher sees these", rest, tc.rest)
			}
			// Level(), not a returned value: the flag works by writing the variable the
			// bridge and the scenario child already read, so this is what actually ships.
			if got := Level(); got != tc.want {
				t.Errorf("Level() = %v, want %v", got, tc.want)
			}
		})
	}
}

// The value written back is canonical, not the user's spelling, so a child process
// inheriting it never has to re-do the parsing the host already did.
func TestApplyFlagWritesBackACanonicalValue(t *testing.T) {
	t.Setenv(EnvVar, "")
	if _, err := ApplyFlag([]string{"--log-level", "WARNING"}); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv(EnvVar); got != "WARN" {
		t.Errorf("%s = %q, want the canonical %q", EnvVar, got, "WARN")
	}
	if got := Level(); got != slog.LevelWarn {
		t.Errorf("the canonical value must round-trip through Level: got %v", got)
	}
}

// Precedence, which is the whole reason the flag sets the variable instead of keeping a
// level of its own: one resolution path, flag beats env beats default.
func TestFlagBeatsEnv(t *testing.T) {
	t.Setenv(EnvVar, "error")
	if _, err := ApplyFlag([]string{"--log-level=debug", "list"}); err != nil {
		t.Fatal(err)
	}
	if got := Level(); got != slog.LevelDebug {
		t.Errorf("Level() = %v, want DEBUG — the flag must override an existing %s", got, EnvVar)
	}
}

// Unlike the env var, a typed flag fails loudly. Getting INFO after asking for debug is
// the exact silence this flag exists to end.
func TestApplyFlagRejectsWhatLevelWouldIgnore(t *testing.T) {
	for _, tc := range []struct {
		name string
		want string
		args []string
	}{
		{"unknown level", `unknown --log-level "trace"`, []string{"--log-level=trace"}},
		{"unknown level, space form", `unknown --log-level "loud"`, []string{"up", "--log-level", "loud"}},
		{"no value at all", "--log-level needs a value", []string{"up", "--log-level"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(EnvVar, "")
			if _, err := ApplyFlag(tc.args); err == nil {
				t.Fatalf("ApplyFlag(%q) succeeded, want an error", tc.args)
			} else if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %q, want it to contain %q", err, tc.want)
			}
			// A rejected flag must not have half-applied on its way out.
			if got := os.Getenv(EnvVar); got != "" {
				t.Errorf("%s = %q after a rejected flag, want it untouched", EnvVar, got)
			}
		})
	}
	// The error names the accepted values, since a user who typed the wrong one is
	// exactly the user who does not know what the right ones are.
	_, err := ApplyFlag([]string{"--log-level=trace"})
	if err == nil || !strings.Contains(err.Error(), levelNames) {
		t.Errorf("error %q should list the accepted levels (%s)", err, levelNames)
	}
}

// Everything past a bare "--" belongs to whatever chaos-lab is about to exec, so rewriting it
// would silently eat a child's own flag.
func TestApplyFlagStopsAtDoubleDash(t *testing.T) {
	t.Setenv(EnvVar, "")
	args := []string{"run", "--log-level=debug", "--", "child", "--log-level=error"}
	rest, err := ApplyFlag(args)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"run", "--", "child", "--log-level=error"}
	if !slices.Equal(rest, want) {
		t.Errorf("remaining args = %q, want %q — the child's copy must survive verbatim", rest, want)
	}
	if got := Level(); got != slog.LevelDebug {
		t.Errorf("Level() = %v, want DEBUG from the flag BEFORE the separator", got)
	}
}
