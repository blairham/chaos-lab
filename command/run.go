// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/stack-spec/engine"

	"github.com/blairham/chaos-lab/internal/dockertarget"
	"github.com/blairham/chaos-lab/internal/environment"
	"github.com/blairham/chaos-lab/internal/kubetarget"
	"github.com/blairham/chaos-lab/pkg/chaos"
	"github.com/blairham/chaos-lab/pkg/host"
	"github.com/blairham/chaos-lab/pkg/runstore"
)

// RunCommand runs one scenario.
type RunCommand struct{ Meta }

// RunOptions are run's options.
type RunOptions struct {
	PluginOptions
	ConfigOptions
	Scenario string   `long:"scenario"     short:"s"`
	WorkDir  string   `long:"work-dir"`
	Set      []string `long:"set"`
	Stack    []string `long:"stack"`
	BackendOptions
	AttachOptions
	RemovedOptions
	Keep       bool `long:"keep"`
	FailOnSkip bool `long:"fail-on-skip"`
	NoHistory  bool `long:"no-history"`
}

// BackendOptions choose the backend a run's environment comes from, as every
// tool on stack-spec's backends names them; -backend-set is their --set,
// since -set is the scenario's.
type BackendOptions struct {
	Backend    string   `long:"backend"`
	Cluster    string   `long:"cluster"`
	Engine     string   `long:"engine"`
	Addons     []string `long:"addon"`
	NoAddons   []string `long:"no-addon"`
	BackendSet []string `long:"backend-set"`
	VCluster   bool     `long:"vcluster"`
	NoVCluster bool     `long:"no-vcluster"`
}

const backendOptionsUsage = `
  -backend=<name>
    The backend to run on, from backends.yaml in the work dir or in
    $XDG_CONFIG_HOME/chaos-lab/ (~/.config, or the platform's config
    directory). Defaults to the files' default; with none, a kind cluster.

  -cluster=<provider>
    The cluster provider, over the backend's: kind, existing, docker, or a
    plugin (k3s, eks, ...).

  -engine=<name>
    The stack engine that deploys the scenario's stack. Defaults to the
    backend's, else k8s-rigging.

  -vcluster, -no-vcluster
    Layer a vcluster on the cluster, or do not, over the backend's choice.

  -addon=<name>, -no-addon=<name>
    Install an add-on (chaosmesh, prometheus, ...), or do not. Repeatable.

  -backend-set=<path>=<value>
    Override one of the backend's options: cluster.<key>, engine.<key>,
    vcluster.<key>, addons.<name>.<key> or blocks.chaos-lab.<key>.
    Repeatable. $CHAOS_LAB_SET holds more, ';'-separated; these win.
`

// RemovedOptions are the options chaos-lab took before v0.14.0, when
// environments came from provider plugins. Each is a migration error.
type RemovedOptions struct {
	Mode        string   `long:"mode"         short:"m"`
	Provider    string   `long:"provider"     short:"p"`
	ModeOpt     []string `long:"mode-opt"`
	ProviderOpt []string `long:"provider-opt"`
}

const removedOptionsUsage = `
Removed in v0.14.0 (environments come from backends.yaml; see
docs/migrating-from-providers.md):

  -m, -mode=<name>, -mode-opt=<key>=<value>
    Use -backend and -backend-set.

  -p, -provider=<name>, -provider-opt=<key>=<value>
    Use -backend, or -cluster for a provider, and -backend-set.
`

// used names the first removed option given, or "".
func (o RemovedOptions) used() string {
	switch {
	case o.Mode != "":
		return "-mode"
	case len(o.ModeOpt) > 0:
		return "-mode-opt"
	case o.Provider != "":
		return "-provider"
	case len(o.ProviderOpt) > 0:
		return "-provider-opt"
	}
	return ""
}

// Synopsis implements cli.Command.
func (c *RunCommand) Synopsis() string { return "Run a scenario" }

// Help implements cli.Command.
func (c *RunCommand) Help() string {
	return `Usage: chaos-lab run -s <scenario> [-backend=<name>] [options]
       chaos-lab run -s <scenario> -attach -context=<ctx> ... [options]

  Brings up the backend's cluster (kind, k3s, eks, an existing one, with a
  vcluster and add-ons as backends.yaml says), deploys the environment the
  scenario declares with the backend's stack engine, runs the scenario
  against it, prints the verdict and tears down what the run created. A
  cluster, host or add-on that existed before the run is never removed.
  With -attach, it runs against an environment that already exists.

  Exit status: 0 for PASS, and for SKIP unless -fail-on-skip; 1 for FAIL, an
  unknown status, or a run that could not start or broke off; 2 for SKIP
  with -fail-on-skip.

Options:

  -s, -scenario=<name>
    The scenario to run (see chaos-lab list). Required.

  -set=<key>=<value>
    A run parameter passed to the scenario, unread by chaos-lab. Repeatable.

  -stack=<path>
    A stack file (stack-spec's stack.yaml) to deploy in place of the
    environment the scenario declares; later files merge over earlier ones.
    Repeatable. A service whose readiness is an HTTP probe is reached on
    that port, and HttpReady polls that path.

  -keep
    Leave the environment standing after the run: the stack, and a cluster
    the run created.

  -work-dir=<path>
    Where backends.yaml and the scenario's relative stack files are found.
    Defaults to the current directory.

  -fail-on-skip
    Exit 2 when the scenario is skipped: a check that skipped checked nothing.

  -no-history
    Do not record the run in ~/.chaos-lab/history.jsonl.
` + backendOptionsUsage + attachOptionsUsage + configOptionsUsage + pluginOptionsUsage + removedOptionsUsage
}

// Run implements cli.Command.
func (c *RunCommand) Run(args []string) int {
	var opts RunOptions
	rest, err := parse(&opts, args)
	if err != nil || len(rest) > 0 {
		c.UI.Error(usageError(err, rest, c.Help()))
		return 1
	}
	if flag := opts.used(); flag != "" {
		c.UI.Error(fmt.Sprintf("run: %s was %s: environments come from backends.yaml now; "+
			"run with -backend <name> (%s)", flag, errMigration, MigrationGuide))
		return 1
	}
	if opts.Scenario == "" {
		c.UI.Error("run: -scenario is required\n\n" + c.Help())
		return 1
	}
	params, err := keyValues("-set", opts.Set)
	if err != nil {
		c.UI.Error(err.Error())
		return 1
	}
	workDir, err := absWorkDir(opts.WorkDir)
	if err != nil {
		c.UI.Error("run: " + err.Error())
		return 1
	}

	mgr := c.manager(pluginDir(opts.PluginDir))
	defer mgr.Close()
	// Until the run's own handler is armed below, a signal stops the plugins
	// started so far and exits: there is nothing to tear down yet.
	disarm := stopPluginsOnSignal(mgr)
	defer disarm()

	env, err := c.environment(opts, workDir)
	if err != nil {
		c.UI.Error("run: " + err.Error())
		return 1
	}
	defer env.close()
	loaded, err := mgr.Discover()
	if err != nil {
		c.UI.Error(err.Error())
		return 1
	}

	// From here a signal cancels the run, which tears down what it provisioned;
	// the deferred closes then stop the plugins.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	disarm()
	res, runErr := host.Run(ctx, loaded, opts.Scenario, host.RunOptions{
		Params:      params,
		Provider:    env.provider,
		Attach:      opts.Attach,
		Keep:        opts.Keep,
		KeepNote:    keepNote,
		StackFiles:  opts.Stack,
		WorkDir:     workDir,
		NewTarget:   newTarget(env.services),
		BuiltinCaps: kubetarget.BuiltinCaps,
		Extensions:  mgr.Extensions(),
	}, &uiSink{c.Meta})
	if res != nil {
		c.report(res)
		if !opts.NoHistory {
			c.record(res, env.label, env.backend, lockedPlugins(env.registry()))
		}
	}
	if runErr != nil {
		c.UI.Error("run: " + runErr.Error())
		return 1
	}
	return exitCode(res.Status, opts.FailOnSkip)
}

// runEnvironment is where a run's environment comes from, and how the run
// record names it.
type runEnvironment struct {
	provider host.Provider
	// services is the engine's service operations for a docker
	// environment the provider described; nil for one described by hand.
	services func(*chaos.EnvironmentDescriptor) dockertarget.Services
	// registry is the plugin host, once a plugin was resolved through it.
	registry func() *pluginHost
	close    func()
	label    string
	// backend is the backend's name, recorded as the run's mode.
	backend string
}

// absWorkDir is the work dir, the current directory when empty, absolute.
func absWorkDir(dir string) (string, error) {
	if dir == "" {
		return os.Getwd()
	}
	return filepath.Abs(dir)
}

// environment picks the run's environment: the attach options' own
// descriptor, or a backend through the cluster-providers runtime.
func (c *RunCommand) environment(opts RunOptions, workDir string) (*runEnvironment, error) {
	if opts.AttachOwner != "" && opts.AttachName == "" {
		return nil, errors.New("-attach-owner needs -attach-name")
	}
	if opts.Attach && opts.described() {
		env, err := opts.descriptor()
		if err != nil {
			return nil, err
		}
		detected, label := kubetarget.DetectedCaps, "attach:"+env.GetKubeContext()
		if env.GetDockerHost() != "" {
			detected, label = dockertarget.DetectedCaps, "attach:"+env.GetDockerHost()
		}
		return &runEnvironment{
			provider: host.StaticProvider{Env: env, Detected: detected},
			registry: func() *pluginHost { return nil },
			close:    func() {},
			label:    label,
		}, nil
	}
	if opts.AttachName != "" && !opts.Attach {
		return nil, errors.New("-attach-name needs -attach")
	}
	cfg, cfgPath, err := loadConfig(opts.Config)
	if err != nil {
		return nil, err
	}
	src := &environment.Source{Host: func() (*pluginHost, error) { return c.registryHost(cfg, cfgPath, workDir) }}
	var p *environment.Provider
	rt, err := environment.NewRuntime(environment.RuntimeOptions{
		Plugins: src,
		Progress: func(e cluster.Event) {
			if p != nil {
				p.Progress(e)
			}
		},
		Stderr: c.Err,
		Env:    os.Environ(),
	})
	if err != nil {
		return nil, err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	res, err := environment.Resolve(ctx, rt, workDir, environment.Flags{
		Backend: opts.Backend, Cluster: opts.Cluster, Engine: opts.Engine,
		VCluster: opts.VCluster, NoVCluster: opts.NoVCluster,
		Addons: opts.Addons, NoAddons: opts.NoAddons, Sets: opts.BackendSet,
	}, environment.EnvSets(os.Getenv(environment.EnvSet)))
	if err == nil {
		p, err = environment.NewProvider(rt, res)
	}
	if err != nil {
		return nil, errors.Join(err, rt.Close())
	}
	if opts.AttachName != "" {
		p.WithAttach(engine.Ref{Name: opts.AttachName, Owner: opts.AttachOwner})
		if len(opts.Stack) > 0 {
			files := make([]string, len(opts.Stack))
			for i, f := range opts.Stack {
				if !filepath.IsAbs(f) {
					f = filepath.Join(workDir, f)
				}
				files[i] = f
			}
			p.WithAttachStack(workDir, files)
		}
	}
	return &runEnvironment{
		provider: p,
		services: p.DockerServices,
		registry: src.Built,
		close: func() {
			//nolint:errcheck // shutting down: an attached session or a plugin that will not stop
			_ = errors.Join(p.Close(), rt.Close())
		},
		label:   "backend:" + p.Label(),
		backend: p.Label(),
	}, nil
}

// keepNote is what -keep prints for the environment it leaves standing: the
// flags that attach to it again.
func keepNote(runID string) string {
	return fmt.Sprintf("--keep: environment %s will be left standing; attach to it with "+
		"-attach -attach-name %s -attach-owner chaos-lab", runID, runID)
}

// newTarget builds the Target a descriptor calls for: the docker Target
// for one that names a docker host, else the kube Target.
func newTarget(services func(*chaos.EnvironmentDescriptor) dockertarget.Services) host.TargetFactory {
	return func(ctx context.Context, env *chaos.EnvironmentDescriptor) (chaos.TargetServer, func(), error) {
		if env.GetDockerHost() == "" {
			return newKubeTarget(ctx, env)
		}
		var opts dockertarget.Options
		if services != nil {
			opts.Services = services(env)
		}
		t, err := dockertarget.New(ctx, env, opts)
		if err != nil {
			return nil, nil, err
		}
		return t, t.Close, nil
	}
}

func newKubeTarget(ctx context.Context, env *chaos.EnvironmentDescriptor) (chaos.TargetServer, func(), error) {
	t, err := kubetarget.New(ctx, env)
	if err != nil {
		return nil, nil, err
	}
	return t, t.Close, nil
}

func (c *RunCommand) report(res *host.RunResult) {
	c.UI.Output(fmt.Sprintf("%s  %s  %s", res.StatusName(), res.Scenario, res.Summary))
}

// record appends the run to the history. mode is the backend's name: the
// record's mode, which named a run mode before v0.14.0, is what
// history -coverage -by-mode groups by.
func (c *RunCommand) record(res *host.RunResult, target, mode string, plugins []runstore.Plugin) {
	err := runstore.New(runstore.DefaultDir()).Append(runstore.Record{
		Scenario: res.Scenario,
		Target:   target,
		Mode:     mode,
		Status:   res.StatusName(),
		Summary:  runstore.CapSummary(res.Summary),
		AtUnix:   time.Now().Unix(),

		Provider:        res.Backend.Provider,
		ProviderVersion: res.Backend.ProviderVersion,
		TargetKind:      res.Backend.Target,
		Environment:     res.Backend.Environment,
		Missing:         res.Missing,
		Plugins:         plugins,
	})
	if err != nil {
		c.UI.Warn("could not record the run: " + err.Error())
	}
}

// exitCode maps a verdict onto the process exit status.
func exitCode(s chaos.Status, failOnSkip bool) int {
	switch {
	case s == chaos.Status_STATUS_PASS:
		return 0
	case s == chaos.Status_STATUS_SKIP && failOnSkip:
		return 2
	case s == chaos.Status_STATUS_SKIP:
		return 0
	default: // FAIL, and any status this build does not know
		return 1
	}
}

// uiSink prints a run's steps and log lines as they stream.
type uiSink struct{ m Meta }

func (s *uiSink) Step(text string) { s.m.UI.Output("  > " + text) }

func (s *uiSink) Log(component, line string) {
	s.m.UI.Output(fmt.Sprintf("  [%s] %s", component, line))
}
