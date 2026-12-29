// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package stackrender renders the environment a scenario declares (a
// chaos.Stack) into a stack-spec stack (github.com/blairham/stack-spec), the
// neutral service model every engine reads. It gives knobs the same meaning
// sdk/go/rig gives them for docker-compose, so a scenario gets the same
// environment whichever renderer a provider uses.
//
// A component is one service. Its knobs are named "<component>.<knob>":
//
//	image          the image to run; this or build is required
//	build          a build context instead of an image, under BaseDir
//	dockerfile     the Dockerfile in the build context
//	build_args     K1=V1,K2=V2
//	entrypoint     a JSON array (an argument list), or a shell command line
//	command        the same, for the command
//	restart        "always", or unset, which is the same: a killed container
//	               comes back on every engine
//	replicas       how many containers
//	depends_on     other[:condition],...; the condition is compose's:
//	               service_started (the default) is started, service_healthy
//	               is ready, service_completed_successfully is completed
//	healthcheck    compose's healthcheck as JSON, the service's readiness:
//	               a test of ["CMD", ...] runs those arguments,
//	               ["CMD-SHELL", line] runs line through /bin/sh -c
//	volumes        source:target[:ro],...; a source with a slash or a leading
//	               dot is a path under BaseDir, any other a named volume
//	cpu_limit      CPUs, as 0.5 or 500m
//	cpu_request    CPUs reserved, the same way
//	http_port      the container port the HTTP primitives use: a port named
//	               http, and Component.HTTPPort
//	extra_ports    more container ports the component serves, 9401,9500,...
//	               (other services dial them by service name)
//	ready_path     the path HttpReady asks for (Component.ReadyPath only)
//	readiness_http_path
//	               a path the service's own readiness probe GETs on the http
//	               port, so a replica that reports not ready leaves its
//	               Service. Needs http_port. Not ready_path, which only the
//	               host polls
//	tls            "true": http_port serves TLS; the host asks it over https
//	kafka_broker   "true": a Kafka broker, one of Result.KafkaBrokers; the
//	               component named kafka is one unless this says "false"
//
// Three things rig renders are refused here, because the stack model cannot
// say them yet:
//
//   - build_secrets: the model has no build secrets
//     (https://github.com/blairham/stack-spec/issues/48).
//   - tls with readiness_http_path: the model's HTTP probe has no scheme, so
//     an HTTPS probe would be sent plain
//     (https://github.com/blairham/stack-spec/issues/49). tls alone is fine.
//   - restart other than always: the model has no one-shot services
//     (https://github.com/blairham/stack-spec/issues/50).
//
// Two knobs a scenario might reach for are refused, as rig refuses them,
// with what to do instead: stateful_replicas (declare one component per
// broker: kafka, kafka-1, kafka-2, with kafka_broker) and publish_not_ready
// (every backend already resolves a container before it is ready).
//
// Anything else is an error: a knob that did nothing would leave the scenario
// testing an environment it did not ask for.
//
// Paths. The model holds build contexts and bind sources relative to the
// stack's root, and refuses one that leaves it. BaseDir is that root: a
// relative path is taken against it, an absolute one must lie under it, and
// both are rendered relative to it. A home-relative path or a remote build
// context, which rig leaves to compose, is an error.
package stackrender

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
	"time"

	"github.com/blairham/stack-spec/stack"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// Options are what rendering needs besides the Stack.
type Options struct {
	// BaseDir is the stack's root: relative build contexts and host paths
	// are taken against it. Absolute, and required.
	BaseDir string
	// Name is the stack's name, the run id. Required.
	Name string
}

// Component is what the stack model cannot say about a component, for
// chaos-lab's environment descriptor.
type Component struct {
	// ReadyPath is HttpReady's path; "" when the scenario named none.
	ReadyPath string
	// HTTPPort is the container port HTTP primitives use; 0 when the
	// scenario named none.
	HTTPPort int32
	// TLS is HTTPPort serving TLS: the descriptor's ComponentRef.http_tls.
	TLS bool
	// KafkaBroker is the component being a Kafka broker.
	KafkaBroker bool
}

// Result is a rendered environment.
type Result struct {
	// Stack is the rendered stack, valid by stack.Validate.
	Stack *stack.Stack
	// Components has an entry for every declared component.
	Components map[string]Component
}

// KafkaBrokers are the components that are Kafka brokers, sorted: the
// services whose endpoints a provider joins into the kafka bootstrap list.
func (r *Result) KafkaBrokers() []string {
	var out []string
	for _, name := range slices.Sorted(maps.Keys(r.Components)) {
		if r.Components[name].KafkaBroker {
			out = append(out, name)
		}
	}
	return out
}

// The stack-spec issues for what the model cannot say yet.
const (
	issueBuildSecrets = "https://github.com/blairham/stack-spec/issues/48"
	issueHTTPSProbe   = "https://github.com/blairham/stack-spec/issues/49"
	issueOneShot      = "https://github.com/blairham/stack-spec/issues/50"
)

// refused are knobs a scenario might reach for that are not taken, with what
// to do instead or why.
var refused = map[string]string{
	"stateful_replicas": "declare one component per broker (kafka, kafka-1, kafka-2) and mark the extra ones " +
		"kafka_broker; each is then its own stable name on every backend",
	"publish_not_ready": "every backend already resolves a container before it is ready (docker's DNS does, " +
		"and kind-compose's Services publish not-ready addresses), so a KRaft quorum forms without it",
	"build_secrets": "the stack model has no build secrets yet (" + issueBuildSecrets + ")",
}

// httpPortName is the name of the port http_port renders.
const httpPortName = "http"

// knobs is one component's knobs, and where they are applied.
type knobs struct {
	svc     *stack.Service
	comp    *Component
	all     map[string]bool
	baseDir string
	// readinessPath is readiness_http_path, rendered once every knob is in,
	// as it needs http_port and tls.
	readinessPath string
	// extraPorts are extra_ports, rendered after the http port.
	extraPorts []int
}

// setters apply a knob. They are the whole vocabulary: a knob missing here is
// refused.
var setters = map[string]func(*knobs, string) error{
	"image":       func(k *knobs, v string) error { k.svc.Image = v; return nil },
	"build":       (*knobs).buildContext,
	"dockerfile":  func(k *knobs, v string) error { k.build().Dockerfile = v; return nil },
	"build_args":  (*knobs).buildArgs,
	"entrypoint":  func(k *knobs, v string) (err error) { k.svc.Entrypoint, err = command(v); return err },
	"command":     func(k *knobs, v string) (err error) { k.svc.Command, err = command(v); return err },
	"restart":     restart,
	"replicas":    (*knobs).replicas,
	"depends_on":  (*knobs).dependsOn,
	"healthcheck": (*knobs).healthcheck,
	"volumes":     (*knobs).volumes,
	"cpu_limit":   func(k *knobs, v string) (err error) { k.resources().CPULimit, err = parseCPUs(v); return err },
	"cpu_request": func(k *knobs, v string) (err error) { k.resources().CPURequest, err = parseCPUs(v); return err },
	"http_port":   (*knobs).httpPort,
	"extra_ports": (*knobs).extraPortsKnob,
	"ready_path": func(k *knobs, v string) (err error) {
		k.comp.ReadyPath, err = urlPath(v)
		return err
	},
	"readiness_http_path": func(k *knobs, v string) (err error) {
		k.readinessPath, err = urlPath(v)
		return err
	},
	"tls":          func(k *knobs, v string) (err error) { k.comp.TLS, err = parseBool(v); return err },
	"kafka_broker": func(k *knobs, v string) (err error) { k.comp.KafkaBroker, err = parseBool(v); return err },
}

// Render renders s. Its errors name the component and the knob.
func Render(s *chaos.Stack, o Options) (*Result, error) {
	if !filepath.IsAbs(o.BaseDir) {
		return nil, fmt.Errorf("stackrender: base directory %q is not absolute", o.BaseDir)
	}
	if o.Name == "" {
		return nil, errors.New("stackrender: the stack needs a name")
	}
	if len(s.GetComponents()) == 0 {
		return nil, errors.New("stackrender: the scenario declares no components")
	}
	all := map[string]bool{}
	for _, name := range s.GetComponents() {
		if name == "" || all[name] {
			return nil, fmt.Errorf("stackrender: component %q is empty or declared twice", name)
		}
		all[name] = true
	}
	byComponent, err := splitKnobs(s.GetKnobs(), all)
	if err != nil {
		return nil, err
	}

	st := &stack.Stack{Name: o.Name, Services: map[string]stack.Service{}}
	r := &Result{Stack: st, Components: map[string]Component{}}
	for _, name := range s.GetComponents() {
		comp := Component{KafkaBroker: name == "kafka"}
		svc := stack.Service{Environment: maps.Clone(s.GetEnvOverrides()[name].GetEnv())}
		k := &knobs{svc: &svc, comp: &comp, all: all, baseDir: o.BaseDir}
		for _, knob := range slices.Sorted(maps.Keys(byComponent[name])) {
			if serr := setters[knob](k, byComponent[name][knob]); serr != nil {
				return nil, fmt.Errorf("stackrender: %s.%s: %w", name, knob, serr)
			}
		}
		k.ports()
		if rerr := k.readinessProbe(); rerr != nil {
			return nil, fmt.Errorf("stackrender: %s.readiness_http_path: %w", name, rerr)
		}
		if cerr := checkSource(&svc); cerr != nil {
			return nil, fmt.Errorf("stackrender: component %q %w", name, cerr)
		}
		st.Services[name], r.Components[name] = svc, comp
	}
	if err := stack.Validate(st); err != nil {
		return nil, fmt.Errorf("stackrender: %w", err)
	}
	return r, nil
}

// Overlay applies a scenario's env_overrides onto st, a stack loaded from a
// stack file the scenario names. Knobs beside a stack file are an error: the
// file says what they would. An override for a service the file does not
// have is an error naming it.
func Overlay(st *stack.Stack, s *chaos.Stack) error {
	if len(s.GetKnobs()) > 0 {
		keys := slices.Sorted(maps.Keys(s.GetKnobs()))
		return fmt.Errorf("stackrender: knobs do not apply to a stack file; say it in the file (knobs: %s)",
			strings.Join(keys, ", "))
	}
	overrides := s.GetEnvOverrides()
	for _, name := range slices.Sorted(maps.Keys(overrides)) {
		svc, ok := st.Services[name]
		if !ok {
			return fmt.Errorf("stackrender: an environment override names service %q, which the stack file does not have",
				name)
		}
		env := overrides[name].GetEnv()
		if len(env) == 0 {
			continue
		}
		merged := maps.Clone(svc.Environment)
		if merged == nil {
			merged = map[string]string{}
		}
		maps.Copy(merged, env)
		svc.Environment = merged
		st.Services[name] = svc
	}
	if err := stack.Validate(st); err != nil {
		return fmt.Errorf("stackrender: %w", err)
	}
	return nil
}

// splitKnobs groups "<component>.<knob>" by component. An empty value is an
// unset knob.
func splitKnobs(in map[string]string, components map[string]bool) (map[string]map[string]string, error) {
	out := map[string]map[string]string{}
	for _, key := range slices.Sorted(maps.Keys(in)) {
		i := strings.LastIndex(key, ".")
		if i < 0 {
			return nil, fmt.Errorf("stackrender: knob %q: want <component>.<knob>", key)
		}
		comp, knob := key[:i], key[i+1:]
		if !components[comp] {
			return nil, fmt.Errorf("stackrender: knob %q: the scenario declares no component %q", key, comp)
		}
		if instead, ok := refused[knob]; ok {
			return nil, fmt.Errorf("stackrender: knob %q is not supported: %s", key, instead)
		}
		if setters[knob] == nil {
			return nil, fmt.Errorf("stackrender: knob %q is not supported (supported: %s)",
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

func checkSource(s *stack.Service) error {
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

// restart takes only what every engine already does.
func restart(_ *knobs, v string) error {
	if v != "always" {
		return fmt.Errorf("%q: only always is supported, the default on every engine; "+
			"the stack model has no one-shot services yet (%s)", v, issueOneShot)
	}
	return nil
}

// parseBool is a boolean knob: true or false, as strconv spells them.
func parseBool(v string) (bool, error) {
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("%q: want true or false", v)
	}
	return b, nil
}

func urlPath(v string) (string, error) {
	if !strings.HasPrefix(v, "/") {
		return "", fmt.Errorf("%q: want a path starting with /", v)
	}
	return v, nil
}

// readinessProbe renders readiness_http_path on the service, over the http
// port.
func (k *knobs) readinessProbe() error {
	if k.readinessPath == "" {
		return nil
	}
	if k.comp.HTTPPort == 0 {
		return errors.New("readiness_http_path needs http_port: the port the probe asks")
	}
	if k.comp.TLS {
		return fmt.Errorf("refused beside tls: the stack model's HTTP probe has no scheme, "+
			"so it would ask an HTTPS port in plain HTTP (%s)", issueHTTPSProbe)
	}
	if k.svc.Readiness != nil {
		return errors.New("refused beside healthcheck: a service has one readiness probe")
	}
	k.svc.Readiness = &stack.Readiness{HTTP: &stack.HTTPProbe{Port: httpPortName, Path: k.readinessPath}}
	return nil
}

func (k *knobs) build() *stack.Build {
	if k.svc.Build == nil {
		k.svc.Build = &stack.Build{}
	}
	return k.svc.Build
}

func (k *knobs) resources() *stack.Resources {
	if k.svc.Resources == nil {
		k.svc.Resources = &stack.Resources{}
	}
	return k.svc.Resources
}

// rootPath renders a host path relative to the base directory, the stack's
// root: a relative path is taken against it, an absolute one must lie under
// it.
func (k *knobs) rootPath(p string) (string, error) {
	if strings.HasPrefix(p, "~") || strings.Contains(p, "://") || strings.HasPrefix(p, "git@") {
		return "", fmt.Errorf("%q: want a path under the base directory %s", p, k.baseDir)
	}
	abs := p
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(k.baseDir, p)
	}
	rel, err := filepath.Rel(k.baseDir, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%q is outside the base directory %s, the stack's root", p, k.baseDir)
	}
	return filepath.ToSlash(rel), nil
}

func (k *knobs) buildContext(v string) error {
	ctx, err := k.rootPath(v)
	if err != nil {
		return err
	}
	k.build().Context = ctx
	return nil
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
	k.svc.Replicas = &n
	return nil
}

// conditions maps compose's depends_on conditions onto the model's.
var conditions = map[string]stack.Condition{
	"":                               stack.Started,
	"service_started":                stack.Started,
	"service_healthy":                stack.Ready,
	"service_completed_successfully": stack.Completed,
}

func (k *knobs) dependsOn(v string) error {
	k.svc.DependsOn = map[string]stack.Dependency{}
	for _, entry := range splitList(v) {
		name, cond, _ := strings.Cut(entry, ":")
		if !k.all[name] {
			return fmt.Errorf("the scenario declares no component %q", name)
		}
		c, ok := conditions[cond]
		if !ok {
			return fmt.Errorf("unknown condition %q", cond)
		}
		k.svc.DependsOn[name] = stack.Dependency{Condition: c}
	}
	return nil
}

// composeHealthcheck is compose's healthcheck, as the knob writes it.
type composeHealthcheck struct {
	Interval    string   `json:"interval"`
	Timeout     string   `json:"timeout"`
	StartPeriod string   `json:"start_period"`
	Test        []string `json:"test"`
	Retries     int      `json:"retries"`
}

func (k *knobs) healthcheck(v string) error {
	dec := json.NewDecoder(strings.NewReader(v))
	dec.DisallowUnknownFields()
	hc := &composeHealthcheck{}
	if err := dec.Decode(hc); err != nil {
		return fmt.Errorf("want compose's healthcheck as JSON: %w", err)
	}
	r := &stack.Readiness{Retries: hc.Retries}
	switch {
	case len(hc.Test) == 0:
		return errors.New("has no test")
	case hc.Test[0] == "CMD" && len(hc.Test) > 1:
		r.Exec = slices.Clone(hc.Test[1:])
	case hc.Test[0] == "CMD-SHELL" && len(hc.Test) == 2:
		r.Exec = []string{"/bin/sh", "-c", hc.Test[1]}
	default:
		return fmt.Errorf("test %q: want [\"CMD\", args...] or [\"CMD-SHELL\", line]", hc.Test)
	}
	for _, d := range []struct {
		out  *time.Duration
		name string
		in   string
	}{
		{name: "interval", in: hc.Interval, out: &r.Interval},
		{name: "timeout", in: hc.Timeout, out: &r.Timeout},
		{name: "start_period", in: hc.StartPeriod, out: &r.StartPeriod},
	} {
		if d.in == "" {
			continue
		}
		dur, err := time.ParseDuration(d.in)
		if err != nil || dur < 0 {
			return fmt.Errorf("%s %q: want a duration such as 2s", d.name, d.in)
		}
		*d.out = dur
	}
	k.svc.Readiness = r
	return nil
}

func (k *knobs) volumes(v string) error {
	for _, entry := range splitList(v) {
		parts := strings.Split(entry, ":")
		if len(parts) < 2 || len(parts) > 3 || parts[0] == "" || !strings.HasPrefix(parts[1], "/") {
			return fmt.Errorf("%q: want source:/target[:ro]", entry)
		}
		vol := stack.Volume{Type: stack.VolumeNamed, Source: parts[0], Target: parts[1]}
		if len(parts) == 3 {
			if parts[2] != "ro" && parts[2] != "rw" {
				return fmt.Errorf("%q: unknown mode %q", entry, parts[2])
			}
			vol.ReadOnly = parts[2] == "ro"
		}
		if strings.Contains(vol.Source, "/") || strings.HasPrefix(vol.Source, ".") || strings.HasPrefix(vol.Source, "~") {
			src, err := k.rootPath(vol.Source)
			if err != nil {
				return err
			}
			vol.Type, vol.Source = stack.VolumeBind, src
		}
		k.svc.Volumes = append(k.svc.Volumes, vol)
	}
	return nil
}

func parsePort(v string) (int, bool) {
	n, err := strconv.ParseUint(v, 10, 16)
	if err != nil || n == 0 {
		return 0, false
	}
	return int(n), true
}

func (k *knobs) httpPort(v string) error {
	n, ok := parsePort(v)
	if !ok {
		return fmt.Errorf("%q: want a port number", v)
	}
	k.comp.HTTPPort = int32(n) //nolint:gosec // parsed as 16 bits
	return nil
}

func (k *knobs) extraPortsKnob(v string) error {
	for _, p := range splitList(v) {
		n, ok := parsePort(p)
		if !ok {
			return fmt.Errorf("%q: want port numbers, comma-separated", p)
		}
		k.extraPorts = append(k.extraPorts, n)
	}
	return nil
}

// ports renders the http port, then each extra port once. None is
// published on the host: every run would fight over one host port.
func (k *knobs) ports() {
	seen := map[int]bool{}
	if k.comp.HTTPPort != 0 {
		n := int(k.comp.HTTPPort)
		k.svc.Ports = append(k.svc.Ports, stack.Port{Name: httpPortName, Container: n})
		seen[n] = true
	}
	for _, n := range k.extraPorts {
		if !seen[n] {
			k.svc.Ports = append(k.svc.Ports, stack.Port{Container: n})
			seen[n] = true
		}
	}
}

// command parses a command: a JSON array is the arguments themselves,
// anything else a line for the shell.
func command(v string) (*stack.Command, error) {
	if !strings.HasPrefix(strings.TrimSpace(v), "[") {
		return stack.ShellCommand(v), nil
	}
	var out []string
	if err := json.Unmarshal([]byte(v), &out); err != nil {
		return nil, fmt.Errorf("starts with [ but is not a JSON array of strings: %w", err)
	}
	return stack.ArgsCommand(out...), nil
}

// parseCPUs checks a CPU quantity (0.5, 500m), which the model takes as it
// is written.
func parseCPUs(v string) (string, error) {
	num, _ := strings.CutSuffix(v, "m")
	n, err := strconv.ParseFloat(num, 64)
	if err != nil || n <= 0 || math.IsInf(n, 0) || math.IsNaN(n) || strings.ContainsAny(num, "eE+-") {
		return "", fmt.Errorf("%q: want CPUs, as 0.5 or 500m", v)
	}
	return v, nil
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
