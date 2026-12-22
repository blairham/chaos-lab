// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/hashicorp/cli"
	flags "github.com/jessevdk/go-flags"

	"github.com/blairham/chaos-lab/internal/host"
	"github.com/blairham/chaos-lab/internal/logging"
)

// PluginDirEnv overrides where plugin binaries are found.
const PluginDirEnv = "CHAOS_LAB_PLUGIN_DIR"

// Meta is embedded in every command: the UI and the raw streams.
type Meta struct {
	UI cli.Ui

	// Out and Err are the raw streams; plugin stderr is copied to Err.
	Out, Err io.Writer
}

// PluginOptions are taken by every command that loads plugins.
type PluginOptions struct {
	PluginDir string `long:"plugin-dir"`
}

const pluginOptionsUsage = `
  -plugin-dir=<path>
    Where *-scenario, *-extension and *-provider binaries are found. Defaults
    to $CHAOS_LAB_PLUGIN_DIR, else ./bin/plugins when it exists, else
    $XDG_DATA_HOME/chaos-lab/plugins. A provider not here comes from the
    plugin registry; PATH is never searched.
`

// parse parses args into opts with go-flags. Unknown options are errors, and
// so are positional arguments unless the command takes them.
func parse(opts any, args []string) ([]string, error) {
	p := flags.NewParser(opts, flags.PassDoubleDash)
	rest, err := p.ParseArgs(normalizeFlags(args))
	if err != nil {
		var fe *flags.Error
		if errors.As(err, &fe) {
			return nil, errors.New(fe.Message)
		}
		return nil, err
	}
	return rest, nil
}

// normalizeFlags accepts single-dash long options (-attach, -context=x), as
// the help spells them, as well as --attach. A single letter (-s) stays a
// short option, and so does one with its value attached (-s=X). Everything
// after "--" is left alone.
func normalizeFlags(args []string) []string {
	out := make([]string, 0, len(args))
	for i, a := range args {
		if a == "--" {
			return append(out, args[i:]...)
		}
		if len(a) > 2 && a[0] == '-' && a[1] != '-' && a[2] != '=' {
			a = "-" + a
		}
		out = append(out, a)
	}
	return out
}

// pluginDir resolves where plugin binaries live.
func pluginDir(flag string) string {
	if flag != "" {
		return flag
	}
	if env := os.Getenv(PluginDirEnv); env != "" {
		return env
	}
	if st, err := os.Stat(filepath.Join("bin", "plugins")); err == nil && st.IsDir() {
		return filepath.Join("bin", "plugins")
	}
	data := os.Getenv("XDG_DATA_HOME")
	if data == "" {
		if home, err := os.UserHomeDir(); err == nil {
			data = filepath.Join(home, ".local", "share")
		}
	}
	return filepath.Join(data, "chaos-lab", "plugins")
}

// manager starts a plugin manager over dir, copying plugin stderr to the
// command's error stream only at debug level: at info, a list would print a
// screen of plugin lifecycle before its table.
func (m Meta) manager(dir string) *host.Manager {
	log := slog.New(logging.Handler(m.Err))
	var stderr io.Writer
	if logging.Level() <= slog.LevelDebug {
		stderr = m.Err
	}
	return host.NewManager(dir, log, stderr)
}

// keyValues parses repeated key=value options.
func keyValues(what string, pairs []string) (map[string]string, error) {
	out := make(map[string]string, len(pairs))
	for _, p := range pairs {
		k, v, ok := strings.Cut(p, "=")
		if !ok || k == "" {
			return nil, fmt.Errorf("%s %q: want key=value", what, p)
		}
		out[k] = v
	}
	return out, nil
}
