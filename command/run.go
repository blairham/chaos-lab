// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"context"
	"errors"
	"fmt"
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
	Scenario    string   `long:"scenario"     short:"s"`
	Provider    string   `long:"provider"     short:"p"`
	WorkDir     string   `long:"work-dir"`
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
	return `Usage: chaos-lab run -s <scenario> (-provider=<name> | -attach -context=<ctx> ...) [options]

  Gets an environment from a provider (or attaches to one that already
  exists), runs the scenario against it, prints the verdict and tears down
  what was provisioned.

  Exit status: 0 for PASS, and for SKIP unless -fail-on-skip; 1 for FAIL, an
  unknown status, or a run that could not start or broke off; 2 for SKIP
  with -fail-on-skip.

Options:

  -s, -scenario=<name>
    The scenario to run (see chaos-lab list). Required.

  -p, -provider=<name>
    The environment provider: <name>-provider in the plugin dir or on PATH,
    or a path to the binary. It provisions the environment unless -attach.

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
` + attachOptionsUsage + pluginOptionsUsage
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
	popts, err := keyValues("-provider-opt", opts.ProviderOpt)
	if err != nil {
		c.UI.Error(err.Error())
		return 1
	}

	mgr := c.manager(pluginDir(opts.PluginDir))
	defer mgr.Close()

	provider, label, closeProvider, err := c.provider(mgr, opts)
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

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	res, runErr := host.Run(ctx, loaded, opts.Scenario, host.RunOptions{
		Params:          params,
		Provider:        provider,
		Attach:          opts.Attach,
		ProviderOptions: popts,
		Keep:            opts.Keep,
		WorkDir:         opts.WorkDir,
		NewTarget:       newKubeTarget,
		BuiltinCaps:     kubetarget.BuiltinCaps,
		Extensions:      mgr.Extensions(),
	}, &uiSink{c.Meta})
	if res != nil {
		c.report(res)
		if !opts.NoHistory {
			c.record(res, label)
		}
	}
	if runErr != nil {
		c.UI.Error("run: " + runErr.Error())
		return 1
	}
	return exitCode(res.Status, opts.FailOnSkip)
}

// provider picks the run's provider: a named plugin, or the built-in attach
// provider from the attach options. The returned close is always non-nil when
// err is nil; it stops the provider process.
func (c *RunCommand) provider(mgr *host.Manager, opts RunOptions) (host.Provider, string, func(), error) {
	if opts.Provider != "" {
		lp, err := mgr.LoadProvider(opts.Provider)
		if err != nil {
			return nil, "", nil, err
		}
		return lp, opts.Provider, lp.Close, nil
	}
	if !opts.Attach {
		return nil, "", nil, errors.New("run: name a -provider, or -attach to an existing environment")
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
	c.UI.Output(fmt.Sprintf("%s  %s  %s", chaos.StatusName(res.Status), res.Scenario, res.Summary))
}

func (c *RunCommand) record(res *host.RunResult, target string) {
	err := runstore.New(runstore.DefaultDir()).Append(runstore.Record{
		Scenario: res.Scenario,
		Target:   target,
		Status:   chaos.StatusName(res.Status),
		Summary:  runstore.CapSummary(res.Summary),
		AtUnix:   time.Now().Unix(),

		Provider:        res.Backend.Provider,
		ProviderVersion: res.Backend.ProviderVersion,
		TargetKind:      res.Backend.Target,
		Environment:     res.Backend.Environment,
		Missing:         res.Missing,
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
