// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package rig renders the environment a scenario declares (a RigSpec) into a
// docker-compose project. It is the only place a RigSpec gets its meaning:
// every provider that can run a compose project renders through it, so the
// same scenario gets the same environment whichever backend runs it.
//
// A component is one compose service. Its knobs are named
// "<component>.<knob>":
//
//	image          the image to run; this or build is required
//	build          a build context instead of an image
//	dockerfile     the Dockerfile in the build context
//	build_args     K1=V1,K2=V2
//	entrypoint     a JSON array (exec form), or a shell command line
//	command        the same, for the command
//	restart        a compose restart policy; "always" when unset, so a killed
//	               container comes back; "no" makes a one-shot
//	replicas       how many containers
//	depends_on     other[:condition],...; the condition is compose's
//	healthcheck    compose's healthcheck as JSON
//	volumes        source:target[:ro],...; a source with a slash or a leading
//	               dot is a host path, any other a named volume
//	cpu_limit      CPUs, as 0.5 or 500m
//	cpu_request    CPUs reserved, the same way
//	http_port      the container port the HTTP primitives use
//	extra_ports    more container ports the component serves, 9401,9500,...
//	               (other services dial them by service name)
//	ready_path     the path HttpReady asks for
//
// Anything else is an error: a knob that did nothing would leave the scenario
// testing an environment it did not ask for.
package rig

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// Options are what rendering needs besides the RigSpec.
type Options struct {
	// BaseDir is what relative build contexts and host paths are resolved
	// against: the run's working directory. Required, because the rendered
	// file does not live there.
	BaseDir string
}

// Component is what a compose project cannot say about a component, for the
// provider's environment descriptor.
type Component struct {
	// ReadyPath is HttpReady's path; "" when the scenario named none.
	ReadyPath string
	// HTTPPort is the container port HTTP primitives use; 0 when the
	// scenario named none.
	HTTPPort int32
}

// Project is a rendered environment.
type Project struct {
	// Components has an entry for every declared component.
	Components map[string]Component
	// YAML is the compose file. It names no project: the provider does, after
	// the run id. It can hold secrets passed as environment variables.
	YAML []byte
}

type composeFile struct {
	Services map[string]*service `json:"services"`
	Volumes  map[string]struct{} `json:"volumes,omitempty"`
}

type service struct {
	Build       *build                `json:"build,omitempty"`
	Healthcheck *healthcheck          `json:"healthcheck,omitempty"`
	Deploy      *deploy               `json:"deploy,omitempty"`
	Scale       *int                  `json:"scale,omitempty"`
	Environment map[string]string     `json:"environment,omitempty"`
	DependsOn   map[string]dependency `json:"depends_on,omitempty"`
	Image       string                `json:"image,omitempty"`
	Restart     string                `json:"restart"`
	Entrypoint  []string              `json:"entrypoint,omitempty"`
	Command     []string              `json:"command,omitempty"`
	Expose      []string              `json:"expose,omitempty"`
	Volumes     []volume              `json:"volumes,omitempty"`
}

type build struct {
	Args       map[string]string `json:"args,omitempty"`
	Context    string            `json:"context"`
	Dockerfile string            `json:"dockerfile,omitempty"`
}

type dependency struct {
	Condition string `json:"condition"`
}

type healthcheck struct {
	Interval    string   `json:"interval,omitempty"`
	Timeout     string   `json:"timeout,omitempty"`
	StartPeriod string   `json:"start_period,omitempty"`
	Test        []string `json:"test"`
	Retries     int      `json:"retries,omitempty"`
}

type deploy struct {
	Resources resources `json:"resources"`
}

type resources struct {
	Limits       *cpus `json:"limits,omitempty"`
	Reservations *cpus `json:"reservations,omitempty"`
}

type cpus struct {
	CPUs string `json:"cpus"`
}

type volume struct {
	Type     string `json:"type"`
	Source   string `json:"source"`
	Target   string `json:"target"`
	ReadOnly bool   `json:"read_only,omitempty"`
}

// knobs is one component's knobs, and where they are applied.
type knobs struct {
	file    *composeFile
	svc     *service
	comp    *Component
	all     map[string]bool
	baseDir string
}

// setters apply a knob. They are the whole vocabulary: a knob missing here is
// refused.
var setters = map[string]func(*knobs, string) error{
	"image":       func(k *knobs, v string) error { k.svc.Image = v; return nil },
	"build":       func(k *knobs, v string) error { k.build().Context = k.hostPath(v); return nil },
	"dockerfile":  func(k *knobs, v string) error { k.build().Dockerfile = v; return nil },
	"build_args":  (*knobs).buildArgs,
	"entrypoint":  func(k *knobs, v string) (err error) { k.svc.Entrypoint, err = argv(v); return err },
	"command":     func(k *knobs, v string) (err error) { k.svc.Command, err = argv(v); return err },
	"restart":     func(k *knobs, v string) error { k.svc.Restart = v; return nil },
	"replicas":    (*knobs).replicas,
	"depends_on":  (*knobs).dependsOn,
	"healthcheck": (*knobs).healthcheck,
	"volumes":     (*knobs).volumes,
	"cpu_limit":   func(k *knobs, v string) (err error) { k.deploy().Limits, err = parseCPUs(v); return err },
	"cpu_request": func(k *knobs, v string) (err error) { k.deploy().Reservations, err = parseCPUs(v); return err },
	"http_port":   (*knobs).httpPort,
	"extra_ports": (*knobs).extraPorts,
	"ready_path":  (*knobs).readyPath,
}

// Compose renders spec. Its errors name the component and the knob.
func Compose(spec *chaos.RigSpec, o Options) (*Project, error) {
	if !filepath.IsAbs(o.BaseDir) {
		return nil, fmt.Errorf("rig: base directory %q is not absolute", o.BaseDir)
	}
	if len(spec.GetComponents()) == 0 {
		return nil, errors.New("rig: the scenario declares no components")
	}
	all := map[string]bool{}
	for _, name := range spec.GetComponents() {
		if name == "" || all[name] {
			return nil, fmt.Errorf("rig: component %q is empty or declared twice", name)
		}
		all[name] = true
	}
	byComponent, err := splitKnobs(spec.GetKnobs(), all)
	if err != nil {
		return nil, err
	}

	file := &composeFile{Services: map[string]*service{}, Volumes: map[string]struct{}{}}
	p := &Project{Components: map[string]Component{}}
	for _, name := range spec.GetComponents() {
		comp := Component{}
		svc := &service{Restart: "always", Environment: spec.GetEnvOverrides()[name].GetEnv()}
		k := &knobs{file: file, svc: svc, comp: &comp, all: all, baseDir: o.BaseDir}
		for _, knob := range slices.Sorted(maps.Keys(byComponent[name])) {
			if serr := setters[knob](k, byComponent[name][knob]); serr != nil {
				return nil, fmt.Errorf("rig: %s.%s: %w", name, knob, serr)
			}
		}
		if cerr := checkSource(svc); cerr != nil {
			return nil, fmt.Errorf("rig: component %q %w", name, cerr)
		}
		file.Services[name], p.Components[name] = svc, comp
	}
	if p.YAML, err = marshal(file); err != nil {
		return nil, fmt.Errorf("rig: %w", err)
	}
	return p, nil
}

// splitKnobs groups "<component>.<knob>" by component. An empty value is an
// unset knob.
func splitKnobs(in map[string]string, components map[string]bool) (map[string]map[string]string, error) {
	out := map[string]map[string]string{}
	for _, key := range slices.Sorted(maps.Keys(in)) {
		i := strings.LastIndex(key, ".")
		if i < 0 {
			return nil, fmt.Errorf("rig: knob %q: want <component>.<knob>", key)
		}
		comp, knob := key[:i], key[i+1:]
		if !components[comp] {
			return nil, fmt.Errorf("rig: knob %q: the scenario declares no component %q", key, comp)
		}
		if setters[knob] == nil {
			return nil, fmt.Errorf("rig: knob %q is not supported (supported: %s)",
				key, strings.Join(slices.Sorted(maps.Keys(setters)), ", "))
		}
		if in[key] == "" {
			continue
		}
		if out[comp] == nil {
			out[comp] = map[string]string{}
		}
		out[comp][knob] = in[key]
	}
	return out, nil
}

func checkSource(s *service) error {
	switch {
	case s.Build != nil && s.Build.Context == "":
		return errors.New("sets dockerfile or build_args without build")
	case s.Build == nil && s.Image == "":
		return errors.New("has neither an image nor a build knob")
	case s.Build != nil && s.Image != "":
		return errors.New("has both an image and a build knob")
	}
	return nil
}

// marshal writes the file with every "$" doubled: compose interpolates
// variables in values, and a scenario's values are meant literally.
func marshal(f *composeFile) ([]byte, error) {
	b, err := json.Marshal(f)
	if err != nil {
		return nil, err
	}
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return nil, err
	}
	return yaml.Marshal(escape(v))
}

func escape(v any) any {
	switch v := v.(type) {
	case string:
		return strings.ReplaceAll(v, "$", "$$")
	case []any:
		for i := range v {
			v[i] = escape(v[i])
		}
	case map[string]any:
		for k := range v {
			v[k] = escape(v[k])
		}
	}
	return v
}

func (k *knobs) build() *build {
	if k.svc.Build == nil {
		k.svc.Build = &build{}
	}
	return k.svc.Build
}

func (k *knobs) deploy() *resources {
	if k.svc.Deploy == nil {
		k.svc.Deploy = &deploy{}
	}
	return &k.svc.Deploy.Resources
}

// hostPath resolves a path against the base directory. A remote build context
// and a home-relative path are left for compose.
func (k *knobs) hostPath(p string) string {
	if filepath.IsAbs(p) || strings.HasPrefix(p, "~") || strings.Contains(p, "://") || strings.HasPrefix(p, "git@") {
		return p
	}
	return filepath.Join(k.baseDir, p)
}

func (k *knobs) buildArgs(v string) error {
	args := map[string]string{}
	for _, pair := range splitList(v) {
		name, value, ok := strings.Cut(pair, "=")
		if !ok || name == "" {
			return fmt.Errorf("%q: want NAME=value", pair)
		}
		args[name] = value
	}
	k.build().Args = args
	return nil
}

func (k *knobs) replicas(v string) error {
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return fmt.Errorf("%q: want a number of containers", v)
	}
	k.svc.Scale = &n
	return nil
}

func (k *knobs) dependsOn(v string) error {
	k.svc.DependsOn = map[string]dependency{}
	for _, entry := range splitList(v) {
		name, cond, _ := strings.Cut(entry, ":")
		if !k.all[name] {
			return fmt.Errorf("the scenario declares no component %q", name)
		}
		switch cond {
		case "":
			cond = "service_started"
		case "service_started", "service_healthy", "service_completed_successfully":
		default:
			return fmt.Errorf("unknown condition %q", cond)
		}
		k.svc.DependsOn[name] = dependency{Condition: cond}
	}
	return nil
}

func (k *knobs) healthcheck(v string) error {
	dec := json.NewDecoder(strings.NewReader(v))
	dec.DisallowUnknownFields()
	hc := &healthcheck{}
	if err := dec.Decode(hc); err != nil {
		return fmt.Errorf("want compose's healthcheck as JSON: %w", err)
	}
	if len(hc.Test) == 0 {
		return errors.New("has no test")
	}
	k.svc.Healthcheck = hc
	return nil
}

func (k *knobs) volumes(v string) error {
	for _, entry := range splitList(v) {
		parts := strings.Split(entry, ":")
		if len(parts) < 2 || len(parts) > 3 || parts[0] == "" || !strings.HasPrefix(parts[1], "/") {
			return fmt.Errorf("%q: want source:/target[:ro]", entry)
		}
		vol := volume{Type: "volume", Source: parts[0], Target: parts[1]}
		if len(parts) == 3 {
			if parts[2] != "ro" && parts[2] != "rw" {
				return fmt.Errorf("%q: unknown mode %q", entry, parts[2])
			}
			vol.ReadOnly = parts[2] == "ro"
		}
		if strings.Contains(vol.Source, "/") || strings.HasPrefix(vol.Source, ".") || strings.HasPrefix(vol.Source, "~") {
			vol.Type, vol.Source = "bind", k.hostPath(vol.Source)
		} else {
			k.file.Volumes[vol.Source] = struct{}{}
		}
		k.svc.Volumes = append(k.svc.Volumes, vol)
	}
	return nil
}

func (k *knobs) httpPort(v string) error {
	n, err := strconv.ParseUint(v, 10, 16)
	if err != nil || n == 0 {
		return fmt.Errorf("%q: want a port number", v)
	}
	k.comp.HTTPPort = int32(n) //nolint:gosec // parsed as 16 bits
	// Exposed, not published: every run would fight over one host port.
	k.expose(v)
	return nil
}

func (k *knobs) extraPorts(v string) error {
	for _, p := range splitList(v) {
		if n, err := strconv.ParseUint(p, 10, 16); err != nil || n == 0 {
			return fmt.Errorf("%q: want port numbers, comma-separated", p)
		}
		k.expose(p)
	}
	return nil
}

// expose adds a container port once.
func (k *knobs) expose(port string) {
	if !slices.Contains(k.svc.Expose, port) {
		k.svc.Expose = append(k.svc.Expose, port)
	}
}

func (k *knobs) readyPath(v string) error {
	if !strings.HasPrefix(v, "/") {
		return fmt.Errorf("%q: want a path starting with /", v)
	}
	k.comp.ReadyPath = v
	return nil
}

// argv parses a command: a JSON array is the arguments themselves, anything
// else a line for the shell. Compose would split a plain string into words
// without running a shell, so the shell is spelled out.
func argv(v string) ([]string, error) {
	if !strings.HasPrefix(strings.TrimSpace(v), "[") {
		return []string{"/bin/sh", "-c", v}, nil
	}
	var out []string
	if err := json.Unmarshal([]byte(v), &out); err != nil {
		return nil, fmt.Errorf("starts with [ but is not a JSON array of strings: %w", err)
	}
	return out, nil
}

// parseCPUs reads a Kubernetes CPU quantity (0.5, 500m) as compose's decimal.
func parseCPUs(v string) (*cpus, error) {
	num, milli := strings.CutSuffix(v, "m")
	n, err := strconv.ParseFloat(num, 64)
	if err != nil || n <= 0 || math.IsInf(n, 0) || math.IsNaN(n) {
		return nil, fmt.Errorf("%q: want CPUs, as 0.5 or 500m", v)
	}
	if milli {
		n /= 1000
	}
	return &cpus{CPUs: strconv.FormatFloat(n, 'f', -1, 64)}, nil
}

// splitList splits a comma-separated value into trimmed, non-empty entries.
func splitList(v string) []string {
	var out []string
	for e := range strings.SplitSeq(v, ",") {
		if e = strings.TrimSpace(e); e != "" {
			out = append(out, e)
		}
	}
	return out
}
