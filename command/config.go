// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"sigs.k8s.io/yaml"
)

// ConfigEnv names the config file, overriding the lookup.
const ConfigEnv = "CHAOS_LAB_CONFIG"

// configFile is the config's name in the working directory.
const configFile = "chaos-lab.yaml"

// ConfigOptions are taken by every command that reads the config.
type ConfigOptions struct {
	Config string `long:"config"`
}

const configOptionsUsage = `
  -config=<path>
    chaos-lab's config file (registry mirrors and signer trust). Defaults to
    $CHAOS_LAB_CONFIG, else ./chaos-lab.yaml when it exists, else
    $XDG_CONFIG_HOME/chaos-lab/config.yaml (~/.config when unset).
`

// Config is chaos-lab's config file: where plugins are fetched from and whom
// to trust for them. Environments are not here: they come from backends.yaml.
type Config struct {
	// Mirrors maps "<registry>/<namespace>" to where to read it from instead.
	Mirrors map[string]string
	// Trust replaces the default signer policy for plugins.
	Trust []Trust
}

// Trust is one signer policy: plugins in Namespace must be signed by
// Identity (a regular expression) through Issuer.
type Trust struct {
	Namespace string `json:"namespace"`
	Issuer    string `json:"issuer"`
	Identity  string `json:"identity"`
}

// rawMode is a run mode as chaos-lab before v0.14.0 read it, kept only to
// write the migration error.
type rawMode struct {
	Options  map[string]any `json:"options"`
	Provider string         `json:"provider"`
}

type rawRequires struct {
	Providers map[string]string `json:"providers"`
}

type rawConfig struct {
	Modes       map[string]rawMode `json:"modes"`
	Mirrors     map[string]string  `json:"mirrors"`
	Requires    *rawRequires       `json:"requires"`
	DefaultMode string             `json:"default-mode"`
	Trust       []Trust            `json:"trust"`
}

// configPath finds the config file: the flag, then $CHAOS_LAB_CONFIG, then
// ./chaos-lab.yaml, then $XDG_CONFIG_HOME/chaos-lab/config.yaml. A path that
// was named must exist; a default location that does not is no config ("").
func configPath(flag string) (string, error) {
	for _, named := range []string{flag, os.Getenv(ConfigEnv)} {
		if named == "" {
			continue
		}
		if _, err := os.Stat(named); err != nil { //nolint:gosec // the config the user named
			return "", fmt.Errorf("config: %w", err)
		}
		return named, nil
	}
	for _, p := range defaultConfigPaths() {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, nil
		}
	}
	return "", nil
}

// defaultConfigPaths are the places looked in when no config is named.
func defaultConfigPaths() []string {
	paths := []string{configFile}
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		if home, err := os.UserHomeDir(); err == nil {
			dir = filepath.Join(home, ".config")
		}
	}
	if dir != "" {
		paths = append(paths, filepath.Join(dir, "chaos-lab", "config.yaml"))
	}
	return paths
}

// loadConfig finds and reads the config. No config file anywhere is a nil
// Config and no error; a malformed one is an error naming the file.
func loadConfig(flag string) (*Config, string, error) {
	path, err := configPath(flag)
	if err != nil || path == "" {
		return nil, "", err
	}
	raw, err := os.ReadFile(path) //nolint:gosec // the config file the user named or keeps
	if err != nil {
		return nil, path, fmt.Errorf("config: %w", err)
	}
	cfg, err := parseConfig(raw)
	if err != nil {
		return nil, path, fmt.Errorf("config %s: %w", path, err)
	}
	return cfg, path, nil
}

// parseConfig decodes and checks a config. Unknown fields and an incomplete
// trust entry are errors. modes, default-mode and requires, which chaos-lab
// read before v0.14.0, are a migration error with a backends.yaml to start
// from: a config that still has them would otherwise run somewhere else
// than it says.
func parseConfig(raw []byte) (*Config, error) {
	var rc rawConfig
	if err := yaml.UnmarshalStrict(raw, &rc); err != nil {
		return nil, err
	}
	if len(rc.Modes) > 0 || rc.DefaultMode != "" || rc.Requires != nil {
		return nil, migrationError(rc)
	}
	cfg := &Config{Mirrors: rc.Mirrors, Trust: rc.Trust}
	for i, t := range cfg.Trust {
		if t.Namespace == "" || t.Issuer == "" || t.Identity == "" {
			return nil, fmt.Errorf("trust entry %d: namespace, issuer and identity are all required", i+1)
		}
	}
	return cfg, nil
}

// MigrationGuide is the guide a migration error points at.
const MigrationGuide = "https://github.com/blairham/chaos-lab/blob/main/docs/migrating-from-providers.md"

// errMigration marks a config or flag chaos-lab no longer reads.
var errMigration = errors.New("removed in v0.14.0")

// migrationError says the config's modes, default-mode and requires are gone,
// and writes out a backends.yaml that keeps what they chose: one backend per
// mode, on the cluster provider the mode's provider plugin ran on, with the
// add-ons that plugin installed. Provider options are not translated: they
// are quoted, as comments, for the person to carry over.
func migrationError(rc rawConfig) error {
	var b strings.Builder
	fmt.Fprintf(&b, "modes, default-mode and requires.providers were %s: environments come from "+
		"backends.yaml now (%s).\n", errMigration, MigrationGuide)
	if len(rc.Modes) == 0 {
		b.WriteString("Delete them from the config, and give each environment a backend in backends.yaml.")
		return errors.New(b.String())
	}
	b.WriteString("A backends.yaml to start from, beside your stack or in " +
		"$XDG_CONFIG_HOME/chaos-lab/backends.yaml:\n\n")
	if rc.DefaultMode != "" {
		fmt.Fprintf(&b, "default: %s\n", rc.DefaultMode)
	}
	b.WriteString("backends:\n")
	for _, name := range slices.Sorted(maps.Keys(rc.Modes)) {
		m := rc.Modes[name]
		fmt.Fprintf(&b, "  %s:\n", name)
		fmt.Fprintf(&b, "    # was provider %s", m.Provider)
		for _, k := range slices.Sorted(maps.Keys(m.Options)) {
			v, _ := scalar(m.Options[k])
			fmt.Fprintf(&b, ", %s=%s", k, v)
		}
		b.WriteString(": set this provider's options from its reference\n")
		fmt.Fprintf(&b, "    cluster: {provider: %s}\n", clusterProviderFor(m.Provider))
		b.WriteString("    addons: [{name: chaosmesh}, {name: prometheus}]\n")
	}
	b.WriteString("\nThen delete modes, default-mode and requires from the config, and run with " +
		"-backend <name> instead of -mode <name>.")
	return errors.New(b.String())
}

// clusterProviderFor is the cluster provider a provider plugin of chaos-lab
// before v0.14.0 ran its environments on.
func clusterProviderFor(plugin string) string {
	switch plugin {
	case "kind-compose":
		return "kind"
	default:
		return plugin
	}
}

// scalar spells a YAML scalar the way it was written, as near as JSON allows.
func scalar(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case bool:
		return strconv.FormatBool(x), true
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64), true
	case int64:
		return strconv.FormatInt(x, 10), true
	}
	return "", false
}
