// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/blairham/chaos-lab/internal/host"
	"github.com/blairham/chaos-lab/internal/kubetarget"
	"github.com/blairham/chaos-lab/internal/runstore"
	"github.com/blairham/chaos-lab/pkg/chaos"
)

// RunCommand runs one scenario.
type RunCommand struct{ Meta }

// RunOptions are run's options.
type RunOptions struct {
	PluginOptions
	ConfigOptions
	Scenario    string   `long:"scenario"     short:"s"`
	Mode        string   `long:"mode"         short:"m"`
	Provider    string   `long:"provider"     short:"p"`
	WorkDir     string   `long:"work-dir"`
	ModeOpt     []string `long:"mode-opt"`
	ProviderOpt []string `long:"provider-opt"`
	Set         []string `long:"set"`
	AttachOptions
	Keep       bool `long:"keep"`
	FailOnSkip bool `long:"fail-on-skip"`
	NoHistory  bool `long:"no-history"`
}

// Synopsis implements cli.Command.
func (c *RunCommand) Synopsis() string { return "Run a scenario" }

// Help implements cli.Command.
func (c *RunCommand) Help() string {
	return `Usage: chaos-lab run -s <scenario> [-mode=<name> | -provider=<name> | -attach -context=<ctx> ...] [options]

  Gets an environment from a provider (or attaches to one that already
  exists), runs the scenario against it, prints the verdict and tears down
  what was provisioned.

  A mode says how to run (local, remote, container, ...): a name in the
  config that maps to a provider and its options. With no -mode, -provider
  or -attach, the config's default-mode is used.

  Exit status: 0 for PASS, and for SKIP unless -fail-on-skip; 1 for FAIL, an
  unknown status, or a run that could not start or broke off; 2 for SKIP
  with -fail-on-skip. A run whose provider died during it is an ERROR, not
  a FAIL: it stops at once and says nothing about the scenario.

Options:

  -s, -scenario=<name>
    The scenario to run (see chaos-lab list). Required.

  -m, -mode=<name>
    How to run: a mode from the config (see chaos-lab modes). It names the
    provider and its options, so it conflicts with -provider and
    -provider-opt. With -attach, the mode's provider describes an
    environment that already exists.

  -mode-opt=<key>=<value>
    Overrides one of the mode's provider options for this run. Repeatable.

  -p, -provider=<name>
    The environment provider: from the plugin registry (requires.providers,
    else the newest), <name>-provider in the plugin dir, or a path to the
    binary. It provisions the environment unless -attach.

  -provider-opt=<key>=<value>
    An option passed to the provider, unread by chaos-lab. Repeatable.

  -set=<key>=<value>
    A run parameter passed to the scenario, unread by chaos-lab. Repeatable.

  -keep
    Leave a provisioned environment standing after the run.

  -work-dir=<path>
    Where the scenario's relative environment files resolve. Defaults to the
    current directory.

  -fail-on-skip
    Exit 2 when the scenario is skipped: a check that skipped checked nothing.

  -no-history
    Do not record the run in ~/.chaos-lab/history.jsonl.
` + attachOptionsUsage + configOptionsUsage + pluginOptionsUsage
}

// Run implements cli.Command.
func (c *RunCommand) Run(args []string) int {
	var opts RunOptions
	rest, err := parse(&opts, args)
	if err != nil || len(rest) > 0 {
		c.UI.Error(usageError(err, rest, c.Help()))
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
	var cfg *Config
	var cfgPath string
	if needsConfig(opts) {
		if cfg, cfgPath, err = loadConfig(opts.Config); err != nil {
			c.UI.Error(err.Error())
			return 1
		}
	}
	sel, err := selectProvider(opts, cfg, cfgPath)
	if err != nil {
		c.UI.Error("run: " + err.Error())
		return 1
	}

	if cfg == nil && cfgPath == "" {
		// The config is not needed to pick the provider, but its
		// requires.providers still says where the provider comes from.
		cfg, cfgPath = c.lenientConfig(opts.Config)
	}
	mgr, reg, err := c.providerManager(pluginDir(opts.PluginDir), cfg, cfgPath)
	if err != nil {
		c.UI.Error("run: " + err.Error())
		return 1
	}
	defer mgr.Close()
	// Until the run's own handler is armed below, a signal stops the plugins
	// started so far and exits: there is nothing to tear down yet.
	disarm := stopPluginsOnSignal(mgr)
	defer disarm()

	provider, label, closeProvider, err := c.provider(mgr, sel, opts)
	if err != nil {
		c.UI.Error(err.Error())
		return 1
	}
	defer closeProvider()
	loaded, err := mgr.Discover()
	if err != nil {
		c.UI.Error(err.Error())
		return 1
	}

	// From here a signal cancels the run, which tears down what it provisioned;
	// the deferred Close then stops the plugins.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	disarm()
	res, runErr := host.Run(ctx, loaded, opts.Scenario, host.RunOptions{
		Params:          params,
		Provider:        provider,
		Attach:          opts.Attach,
		ProviderOptions: sel.Options,
		Keep:            opts.Keep,
		Relaunch:        relaunch(mgr, sel.Provider),
		WorkDir:         opts.WorkDir,
		NewTarget:       newKubeTarget,
		BuiltinCaps:     kubetarget.BuiltinCaps,
		Extensions:      mgr.Extensions(),
	}, &uiSink{c.Meta})
	if res != nil {
		c.report(res)
		if !opts.NoHistory {
			c.record(res, label, sel.Mode, lockedPlugins(reg))
		}
	}
	if runErr != nil {
		c.UI.Error("run: " + runErr.Error())
		return 1
	}
	return exitCode(res.Status, opts.FailOnSkip)
}

// selection is the provider a run's options resolve to, before any plugin
// starts: the mode it came from (if any), its name and its options.
type selection struct {
	Options  map[string]string
	Mode     string
	Provider string
}

// needsConfig says whether opts can resolve to a mode: one is named, or
// nothing else is and the config's default-mode applies. A run that names
// its provider never reads the config, so a broken one cannot stop it.
func needsConfig(opts RunOptions) bool {
	return opts.Mode != "" || (opts.Provider == "" && !opts.Attach)
}

// selectProvider resolves -mode, the config's default-mode, or the explicit
// -provider and -provider-opt into a selection. A mode and the explicit form
// conflict; one never silently overrides the other. The mode's name goes no
// further than the record: the host sees only a provider and its options.
func selectProvider(opts RunOptions, cfg *Config, cfgPath string) (selection, error) {
	mode := opts.Mode
	if mode == "" && opts.Provider == "" && !opts.Attach && cfg != nil {
		mode = cfg.DefaultMode
	}
	if mode != "" && (opts.Provider != "" || len(opts.ProviderOpt) > 0) {
		return selection{}, fmt.Errorf("mode %s conflicts with -provider and -provider-opt: "+
			"a mode names its provider and options (override one with -mode-opt)", mode)
	}
	if mode == "" {
		if len(opts.ModeOpt) > 0 {
			return selection{}, errors.New("-mode-opt needs a mode: name one with -mode, or set default-mode in the config")
		}
		popts, err := keyValues("-provider-opt", opts.ProviderOpt)
		if err != nil {
			return selection{}, err
		}
		return selection{Provider: opts.Provider, Options: popts}, nil
	}
	m, err := cfg.lookupMode(mode, cfgPath)
	if err != nil {
		return selection{}, err
	}
	overrides, err := keyValues("-mode-opt", opts.ModeOpt)
	if err != nil {
		return selection{}, err
	}
	popts := make(map[string]string, len(m.Options)+len(overrides))
	maps.Copy(popts, m.Options)
	maps.Copy(popts, overrides)
	return selection{Mode: mode, Provider: m.Provider, Options: popts}, nil
}

// provider picks the run's provider: a named plugin, or the built-in attach
// provider from the attach options. The returned close is always non-nil when
// err is nil; it stops the provider process.
func (c *RunCommand) provider(
	mgr *host.Manager,
	sel selection,
	opts RunOptions,
) (host.Provider, string, func(), error) {
	if sel.Provider != "" {
		lp, err := mgr.LoadProvider(sel.Provider)
		if err != nil {
			if sel.Mode != "" {
				return nil, "", nil, fmt.Errorf("run: mode %s: %w", sel.Mode, err)
			}
			return nil, "", nil, err
		}
		return lp, sel.Provider, lp.Close, nil
	}
	if !opts.Attach {
		return nil, "", nil, errors.New("run: name a -mode or a -provider, or -attach to an existing environment")
	}
	env, err := opts.descriptor()
	if err != nil {
		return nil, "", nil, err
	}
	return host.StaticProvider{
		Env:      env,
		Detected: kubetarget.DetectedCaps,
	}, "attach:" + env.GetKubeContext(), func() {}, nil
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

// relaunch starts a new process of the named provider, for tearing down after
// the run's own died; nil for the built-in attach provider, which owns nothing.
func relaunch(mgr *host.Manager, name string) func() (host.Provider, func(), error) {
	if name == "" {
		return nil
	}
	return func() (host.Provider, func(), error) {
		lp, err := mgr.LoadProvider(name)
		if err != nil {
			return nil, nil, err
		}
		return lp, lp.Close, nil
	}
}
