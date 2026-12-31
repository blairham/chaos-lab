// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package environment is where a run's environment comes from: a backend in
// backends.yaml (github.com/blairham/stack-spec's backends), brought up by
// the cluster-providers runtime, with kind, existing and docker compiled in
// and every other provider, add-on and stack engine a plugin the runtime
// launches. chaos-lab holds no cluster code of its own: the runtime makes or
// finds the cluster and installs the add-ons, a stack engine deploys the
// scenario's stack, and Provider turns what they report into the
// EnvironmentDescriptor the kube Target is built from.
package environment

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/docker"
	"github.com/blairham/cluster-providers/existing"
	"github.com/blairham/cluster-providers/kind"
	"github.com/blairham/cluster-providers/runtime"
	"github.com/blairham/stack-spec/backends"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

const (
	// Tool is chaos-lab's name to the runtime, in plugin errors.
	Tool = "chaos-lab"
	// Owner is the owner mark on every cluster chaos-lab creates: the
	// runtime refuses to take or delete a cluster carrying another.
	Owner = "chaos-lab"
	// BlockName is chaos-lab's own block in a backend (blocks.chaos-lab).
	BlockName = "chaos-lab"
	// EnvSet is the environment variable holding ';'-separated
	// --backend-set assignments, as backends.Override names it for a tool.
	EnvSet = "CHAOS_LAB_SET"
	// DefaultCluster is the cluster a backend runs on when its block names
	// none.
	DefaultCluster = "chaos-lab"
	// DefaultEngine deploys a scenario's stack when the backend names no
	// engine.
	DefaultEngine = "k8s-rigging"
)

// Block is what chaos-lab needs of a backend that neither the provider nor
// the engine says.
type Block struct {
	// Cluster is the cluster's name within its provider (the vcluster's,
	// when the backend layers one). Empty means DefaultCluster.
	Cluster string `yaml:"cluster"`
	// Host is the host cluster's name when the backend layers a vcluster.
	// Empty means Cluster.
	Host string `yaml:"host"`
	// Prometheus is the Prometheus ContainerUsage reads, for a cluster
	// whose owner runs one: <namespace>/<service>:<port>, or a URL. It wins
	// over the prometheus add-on's.
	Prometheus string `yaml:"prometheus"`
	// Docker tunes the docker Target, for a backend whose provider makes
	// docker sessions.
	Docker DockerBlock `yaml:"docker"`
}

// DockerBlock is blocks.chaos-lab.docker.
type DockerBlock struct {
	// PrivilegedHelpers lets the docker Target run short-lived privileged
	// containers in the host's pid namespace, which can see and signal
	// every process on the daemon's host (root-equivalent there): they kill
	// a container as a crash would, run tc in its network namespace and run
	// stressors in its cgroup. Unset means true. false turns them off:
	// HardKill then replaces containers, and kill-in-place,
	// network-partition, network-delay, cpu-stress and memory-stress are
	// not offered.
	PrivilegedHelpers *bool `yaml:"privilegedHelpers"`
}

// helpersOff is whether the block turns the privileged helpers off.
func (d DockerBlock) helpersOff() bool {
	return d.PrivilegedHelpers != nil && !*d.PrivilegedHelpers
}

// Compiled returns the cluster providers compiled into chaos-lab: kind,
// existing and docker. Every other provider (k3s, eks, the vcluster layer)
// is a plugin the runtime launches.
func Compiled() (*cluster.Registry, error) {
	r := cluster.NewRegistry()
	for _, d := range []cluster.Driver{kind.Driver(), existing.Driver(), docker.Driver()} {
		if err := r.Register(d); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// The plugin types chaos-lab launches through the runtime.
const (
	providerType = runtime.ProviderType + "/"
	addonType    = runtime.AddonType + "/"
	engineType   = runtime.EngineType + "/"
)

// DefaultPlugins are the plugins a backend may use without naming them in
// its file's plugins:, with the version range chaos-lab pins for each: a
// provider, add-on or engine a backend names that is not compiled in
// resolves to one of these. They are pinned in chaos-lab.lock on first use,
// and chaos-lab init fetches them ahead of an offline run. A backends file's
// plugins: entry for one replaces its range here.
var DefaultPlugins = map[string]string{
	providerType + "k3s":       zeroDotZero,
	providerType + "eks":       zeroDotZero,
	providerType + "vcluster":  zeroDotOne,
	addonType + "chaosmesh":    zeroDotOne, // placement
	addonType + "prometheus":   zeroDotOne, // relay
	engineType + DefaultEngine: zeroDotOne,
	// The engine a docker backend deploys with (the docker Target's). The
	// plugin is versioned apart from its module: plugins/docker-compose/v0.1.x.
	engineType + "docker-compose": zeroDotOne,
}

// zeroDotOne is any 0.1.x release.
const zeroDotOne = ">= 0.1.0, < 0.2.0"

// zeroDotZero is any 0.0.x release: a 0.x minor may break its options.
const zeroDotZero = ">= 0.0.0, < 0.1.0"

// AddonCapabilities are the capabilities an add-on can give an environment,
// for the gate before provisioning: a scenario no add-on of the backend
// could satisfy is skipped with nothing stood up. Whether it does is the
// Target's to say once the environment is up.
var AddonCapabilities = map[string][]string{
	// Chaos Mesh, and what the kube Target delivers through it.
	"chaosmesh": {
		chaos.CapChaosMesh, chaos.CapKillInPlace, chaos.CapNetworkPartition, chaos.CapNetworkDelay,
		chaos.CapCPUStress, chaos.CapMemoryStress,
	},
	"prometheus": {"container-usage"},
}

// Runtime is the cluster-providers runtime with chaos-lab's providers.
type Runtime struct {
	*runtime.Runtime
}

// RuntimeOptions configure NewRuntime.
type RuntimeOptions struct {
	// Plugins finds the plugins that are not compiled in.
	Plugins runtime.Source
	// Progress receives the progress of long operations.
	Progress cluster.ProgressFunc
	Stderr   io.Writer
	// StateDir is where providers keep ownership records and kubeconfigs;
	// default StateDir(Env).
	StateDir string
	// Env is the whole environment of every child process.
	Env []string
}

// StateDir is chaos-lab's state directory in env: $XDG_STATE_HOME/chaos-lab,
// else $HOME/.local/state/chaos-lab, as XDG says on every platform.
func StateDir(env []string) (string, error) {
	get := func(k string) string {
		for i := len(env) - 1; i >= 0; i-- {
			if v, ok := strings.CutPrefix(env[i], k+"="); ok {
				return v
			}
		}
		return ""
	}
	if d := get("XDG_STATE_HOME"); filepath.IsAbs(d) {
		return filepath.Join(d, Tool), nil
	}
	if h := get("HOME"); filepath.IsAbs(h) {
		return filepath.Join(h, ".local", "state", Tool), nil
	}
	return "", errors.New("no state directory: neither XDG_STATE_HOME nor HOME is an absolute path")
}

// NewRuntime returns the runtime: the compiled-in providers, and the
// plugins o.Plugins finds.
func NewRuntime(o RuntimeOptions) (*Runtime, error) {
	providers, err := Compiled()
	if err != nil {
		return nil, err
	}
	if o.StateDir == "" {
		if o.StateDir, err = StateDir(o.Env); err != nil {
			return nil, err
		}
	}
	rt, err := runtime.New(runtime.Options{
		Providers: providers,
		Plugins:   o.Plugins,
		Progress:  o.Progress,
		Stderr:    o.Stderr,
		Tool:      Tool,
		Owner:     Owner,
		StateDir:  o.StateDir,
		Env:       o.Env,
	})
	if err != nil {
		return nil, err
	}
	return &Runtime{Runtime: rt}, nil
}

// Registry returns a backends registry with every provider, add-on and
// engine the runtime has (compiled in, launched, and the plugins named) and
// chaos-lab's block.
func (r *Runtime) Registry(ctx context.Context, plugins ...string) (*backends.Registry, error) {
	b := backends.NewRegistry()
	if err := r.AddTo(ctx, b, plugins...); err != nil {
		return nil, err
	}
	if err := b.AddBlock(backends.BlockDecoder{Name: BlockName, New: func() any { return &Block{} }}); err != nil {
		return nil, err
	}
	return b, nil
}

// Flags are the backend flags run takes, filled in by hand: --set is
// already the scenario's parameters, so the overrides are --backend-set.
type Flags struct {
	Backend    string
	Cluster    string
	Engine     string
	Addons     []string
	NoAddons   []string
	Sets       []string
	VCluster   bool
	NoVCluster bool
}

// EnvSets are the assignments in value, CHAOS_LAB_SET's form: ';'-separated,
// empty ones skipped.
func EnvSets(value string) []string {
	var out []string
	for a := range strings.SplitSeq(value, ";") {
		if a = strings.TrimSpace(a); a != "" {
			out = append(out, a)
		}
	}
	return out
}

// UserDir is where the user's backends.yaml lives: chaos-lab/ in the user's
// config directory.
func UserDir() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, Tool), nil
}

// Files are the backends files that apply to a run in dir: dir's
// backends.yaml and the user's. Either may be nil.
func Files(ctx context.Context, dir string) (project, user *backends.File, err error) {
	if project, err = load(ctx, dir); err != nil {
		return nil, nil, err
	}
	if udir, uerr := UserDir(); uerr == nil {
		if user, err = load(ctx, udir); err != nil {
			return nil, nil, err
		}
	}
	return project, user, nil
}

// FilePlugins are the plugins: entries of the files, the project's winning
// over the user's, address by address.
func FilePlugins(files ...*backends.File) map[string]string {
	out := map[string]string{}
	for _, f := range slices.Backward(files) {
		if f == nil {
			continue
		}
		for a, p := range f.Plugins {
			out[a] = p.Constraint
		}
	}
	return out
}

// Resolve resolves the backend for a run in dir from its backends.yaml, the
// user's and the flags, then applies env (CHAOS_LAB_SET's assignments) and
// the flags' --backend-set with backends.Override.
//
// Only the plugins the backend needs are launched: the files' plugins:
// entries, and a default plugin for each provider, add-on, engine or
// vcluster layer the backend names that is not compiled in.
func Resolve(ctx context.Context, rt *Runtime, dir string, f Flags, env []string) (*backends.Resolved, error) {
	project, user, err := Files(ctx, dir)
	if err != nil {
		return nil, err
	}
	// The default engine is always registered: a backend that names no
	// engine gets it, as the only one stack-spec knows, and one that names
	// another engine still resolves that one by name.
	plugins := []string{engineType + DefaultEngine}
	for a := range FilePlugins(project, user) {
		if !slices.Contains(plugins, a) {
			plugins = append(plugins, a)
		}
	}
	slices.Sort(plugins)
	in := backends.Input{
		Flags: &backends.Flags{
			Backend: f.Backend, Cluster: f.Cluster, Engine: f.Engine, VCluster: f.VCluster,
			NoVCluster: f.NoVCluster, Addons: f.Addons, NoAddons: f.NoAddons,
		},
		Project: project,
		User:    user,
	}
	res, reg, err := resolve(ctx, rt, in, plugins)
	if err == nil && res.Engine.Value == "" {
		// A backend's plugins: brought in a second engine and no layer
		// chose: the default deploys the stack, as the flag would choose it.
		in.Flags.Engine = DefaultEngine
		res, reg, err = resolve(ctx, rt, in, plugins)
	}
	if err != nil {
		return nil, err
	}
	if err := backends.Override(res, reg, env, f.Sets); err != nil {
		return nil, err
	}
	return res, nil
}

// resolve resolves in, launching the default plugins it turns out to need
// beside plugins.
func resolve(
	ctx context.Context, rt *Runtime, in backends.Input, plugins []string,
) (*backends.Resolved, *backends.Registry, error) {
	plugins = slices.Clone(plugins)
	for {
		reg, err := rt.Registry(ctx, plugins...)
		if err != nil {
			return nil, nil, err
		}
		res, err := backends.Resolve(in, reg)
		need := missingPlugins(reg, res, err)
		need = slices.DeleteFunc(need, func(a string) bool { return slices.Contains(plugins, a) })
		if len(need) == 0 {
			return res, reg, err
		}
		plugins = append(plugins, need...)
	}
}

// missingPlugins are the default plugins a resolution lacked: one for each
// unknown provider, add-on or engine DefaultPlugins has, and the vcluster
// layer when the backend asks for one and it is not registered.
func missingPlugins(reg *backends.Registry, res *backends.Resolved, err error) []string {
	var out []string
	add := func(a string) {
		if _, ok := DefaultPlugins[a]; ok && !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	hasVCluster := slices.Contains(reg.Names(backends.KindVCluster), cluster.VClusterLayer())
	for _, e := range leafErrors(err) {
		var ue *backends.UnknownError
		var oe *backends.OptionError
		switch {
		case errors.As(e, &ue) && ue.Name != "":
			switch ue.Kind {
			case backends.KindProvider:
				add(providerType + ue.Name)
			case backends.KindAddon:
				add(addonType + ue.Name)
			case backends.KindEngine:
				add(engineType + ue.Name)
			}
		case errors.As(e, &oe) && oe.Kind == backends.KindVCluster && !hasVCluster:
			add(providerType + cluster.VClusterLayer())
		}
	}
	if err == nil && res != nil && res.VCluster.Value && !hasVCluster {
		add(providerType + cluster.VClusterLayer())
	}
	return out
}

// leafErrors flattens err's joined and wrapped errors into the ones that
// wrap nothing further, in order.
func leafErrors(err error) []error {
	if err == nil {
		return nil
	}
	if j, ok := err.(interface{ Unwrap() []error }); ok { //nolint:errorlint // walking the tree itself
		var out []error
		for _, e := range j.Unwrap() {
			out = append(out, leafErrors(e)...)
		}
		return out
	}
	return []error{err}
}

// load reads dir's backends.yaml; a missing file is an empty one.
func load(ctx context.Context, dir string) (*backends.File, error) {
	return backends.Load(ctx, os.DirFS(dir), backends.FileName())
}
