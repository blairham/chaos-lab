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
    The config file that defines the modes. Defaults to $CHAOS_LAB_CONFIG,
    else ./chaos-lab.yaml when it exists, else
    $XDG_CONFIG_HOME/chaos-lab/config.yaml (~/.config when unset).
`

// Config is chaos-lab's config file: how to run, by name.
type Config struct {
	Modes       map[string]Mode `json:"modes"`
	DefaultMode string          `json:"default-mode"`
}

// Mode is a named way to run: a provider and the options it is given. The
// host never interprets a mode's name or its options; the provider does
// everything behind it.
type Mode struct {
	Options  map[string]string
	Provider string
}

// rawMode is a mode as written: option values may be any YAML scalar.
type rawMode struct {
	Options  map[string]any `json:"options"`
	Provider string         `json:"provider"`
}

type rawConfig struct {
	Modes       map[string]rawMode `json:"modes"`
	DefaultMode string             `json:"default-mode"`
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

// parseConfig decodes and checks a config. Unknown fields, a mode without a
// provider, an option that is not a scalar and a default-mode that names no
// mode are all errors: a typo must not silently run somewhere else.
func parseConfig(raw []byte) (*Config, error) {
	var rc rawConfig
	if err := yaml.UnmarshalStrict(raw, &rc); err != nil {
		return nil, err
	}
	cfg := &Config{DefaultMode: rc.DefaultMode, Modes: make(map[string]Mode, len(rc.Modes))}
	for name, rm := range rc.Modes {
		if name == "" {
			return nil, errors.New("a mode has an empty name")
		}
		if rm.Provider == "" {
			return nil, fmt.Errorf("mode %q names no provider", name)
		}
		opts := make(map[string]string, len(rm.Options))
		for k, v := range rm.Options {
			s, ok := scalar(v)
			if !ok {
				return nil, fmt.Errorf("mode %q: option %q is not a string, number or boolean", name, k)
			}
			opts[k] = s
		}
		cfg.Modes[name] = Mode{Provider: rm.Provider, Options: opts}
	}
	if cfg.DefaultMode != "" {
		if _, ok := cfg.Modes[cfg.DefaultMode]; !ok {
			return nil, fmt.Errorf("default-mode %q is not a mode (%s)", cfg.DefaultMode, cfg.modeNames())
		}
	}
	return cfg, nil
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

// modeNames lists the configured modes for an error message.
func (c *Config) modeNames() string {
	if c == nil || len(c.Modes) == 0 {
		return "none are configured"
	}
	return "configured: " + strings.Join(slices.Sorted(maps.Keys(c.Modes)), ", ")
}

// lookupMode returns the named mode, or an error that says where modes come
// from.
func (c *Config) lookupMode(name, path string) (Mode, error) {
	if c == nil {
		return Mode{}, fmt.Errorf("unknown mode %q: no config file (-config, $%s, ./%s or %s)",
			name, ConfigEnv, configFile, filepath.Join("$XDG_CONFIG_HOME", "chaos-lab", "config.yaml"))
	}
	m, ok := c.Modes[name]
	if !ok {
		return Mode{}, fmt.Errorf("unknown mode %q in %s (%s)", name, path, c.modeNames())
	}
	return m, nil
}
