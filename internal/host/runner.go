// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package host

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// RunResult is the outcome of a scenario run, surfaced to the CLI.
type RunResult struct {
	Scenario string
	Summary  string
	Steps    []string
	// Missing are the required capabilities a SKIP lacked.
	Missing []string
	Backend Backend
	Status  chaos.Status
	// EnvironmentError says the environment was lost, so the run says nothing
	// about the scenario. Status is then FAIL.
	EnvironmentError bool
}

// StatusError is the recorded status of a run whose environment was lost.
const StatusError = "ERROR"

// StatusName is the outcome as reported and recorded: the verdict's name, or
// ERROR when the environment was lost.
func (r *RunResult) StatusName() string {
	if r.EnvironmentError {
		return StatusError
	}
	return chaos.StatusName(r.Status)
}

// Backend is what a scenario ran on, as far as the run got: the provider is
// known from the start, the Target only once one was built.
type Backend struct {
	Provider        string // the provider's name ("attach" for -attach)
	ProviderVersion string
	Target          string // the Target's name ("kube")
	Environment     string // the Target's label for the environment
}

// String is the backend as one word: provider/target, or the provider alone
// when no Target was built.
func (b Backend) String() string {
	if b.Target == "" {
		return b.Provider
	}
	return b.Provider + "/" + b.Target
}

// Sink receives streamed run events for live display.
type Sink interface {
	Step(text string)
	Log(component, line string)
}

// TargetFactory builds the Target a scenario drives from the environment a
// provider described. release frees what the Target holds (port-forwards,
// clients); it is always non-nil when err is nil.
type TargetFactory func(
	ctx context.Context, env *chaos.EnvironmentDescriptor,
) (ts chaos.TargetServer, release func(), err error)

// RunOptions is everything a run needs besides the scenario's name.
type RunOptions struct {
	Provider        Provider
	Params          map[string]string
	ProviderOptions map[string]string
	NewTarget       TargetFactory
	WorkDir         string
	BuiltinCaps     []string
	Extensions      []*LoadedExtension
	// Relaunch starts a new process of the run's provider and returns it with
	// its close, for tearing the environment down when the provider died
	// during the run. Nil when the provider cannot be started again.
	Relaunch func() (Provider, func(), error)
	Attach   bool
	Keep     bool
}

// Catalog is a scenario together with the plugin binary that serves it.
type Catalog struct {
	Info   *chaos.ScenarioInfo
	Plugin string
}

// ListAll enumerates every scenario across the loaded plugins.
func ListAll(ctx context.Context, loaded []*Loaded) []Catalog {
	var out []Catalog
	for _, l := range loaded {
		list, err := l.Client.List(ctx, &chaos.Empty{})
		if err != nil {
			continue
		}
		for _, si := range list.GetScenarios() {
			out = append(out, Catalog{Plugin: l.BinName, Info: si})
		}
	}
	return out
}

// Run finds the scenario across the loaded plugins, gets an environment for it
// from the provider, builds a Target over that environment, serves the Target on
// a per-run unix socket, runs the scenario and streams its events to sink.
//
// A missing capability is a SKIP, not an error. It is checked twice: once before
// provisioning, against everything this run could possibly offer (the Target's
// built-in capabilities, the extensions', and the provider's promise), so a
// scenario that can never run here stands nothing up; and once after, against
// what the environment actually advertised.
//
// When the plugin breaks off the run, Run returns BOTH a FAIL result (summary =
// the error) and the error, so callers record the run; see collect for the rules.
// The same goes for a provider whose process exits during the run: the run is
// canceled at once and is an environment error (providerWatch).
func Run(ctx context.Context, loaded []*Loaded, scenario string, opts RunOptions, sink Sink) (*RunResult, error) {
	var b Backend
	res, err := run(ctx, loaded, scenario, opts, sink, &b)
	if res != nil {
		res.Backend = b
	}
	return res, err
}

func run(
	ctx context.Context, loaded []*Loaded, scenario string, opts RunOptions, sink Sink, b *Backend,
) (res *RunResult, err error) {
	if opts.Provider == nil || opts.NewTarget == nil {
		return nil, errors.New("run: a provider and a target factory are required")
	}
	pl, info, err := find(ctx, loaded, scenario)
	if err != nil {
		return nil, err
	}
	pinfo, err := opts.Provider.Info(ctx)
	if err != nil {
		return nil, fmt.Errorf("provider info: %w", err)
	}
	b.Provider, b.ProviderVersion = pinfo.GetName(), pinfo.GetVersion()

	required := chaos.RequiredNames(info)
	possible := append(append([]string(nil), opts.BuiltinCaps...), pinfo.GetCapabilityNames()...)
	for _, e := range opts.Extensions {
		possible = append(possible, e.Info.GetProvides()...)
	}
	if missing := chaos.MissingCaps(required, possible); len(missing) > 0 {
		return skipped(
			scenario,
			fmt.Sprintf("provider %q cannot offer required capabilities: %v", pinfo.GetName(), missing),
			missing,
		), nil
	}

	// The Target socket directory is made BEFORE provisioning: a socket path the OS
	// cannot bind (sun_path) must fail the run before an environment is stood up.
	sockDir, err := newTargetSocketDir()
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(sockDir) }() //nolint:errcheck // best-effort cleanup of a temp dir

	watch := newProviderWatch(opts.Provider, pinfo.GetName())
	ctx, unwatch := watch.watch(ctx)
	defer unwatch()
	env, teardown, err := environment(ctx, info, pinfo, opts, sink)
	defer teardown()
	// Before the teardown: a provider that dies in that has not lost the run.
	defer func() { res, err = watch.blame(ctx, scenario, res, err) }()
	if err != nil {
		return nil, err
	}

	base, closeTarget, err := opts.NewTarget(ctx, env)
	if err != nil {
		return nil, fmt.Errorf("target: %w", err)
	}
	defer closeTarget()
	ts := WrapTarget(base, opts.Extensions)

	ti, err := ts.Info(ctx, &chaos.Empty{})
	if err != nil {
		return nil, fmt.Errorf("target info: %w", err)
	}
	b.Target, b.Environment = ti.GetName(), ti.GetLabel()
	if missing := chaos.MissingCaps(required, chaos.TargetCapabilityNames(ti)); len(missing) > 0 {
		return skipped(
			scenario,
			fmt.Sprintf("environment %q lacks required capabilities: %v%s", ti.GetLabel(), missing, whyMissing(ti, missing)),
			missing,
		), nil
	}

	st, err := serveTarget(ctx, ts, sockDir)
	if err != nil {
		return nil, err
	}
	defer st.stop()

	token, err := nonce()
	if err != nil {
		return nil, err
	}
	stream, err := pl.Client.Run(ctx, &chaos.RunRequest{
		Scenario:       scenario,
		TargetEndpoint: st.endpoint,
		RunToken:       token,
		Params:         opts.Params,
	})
	if err != nil {
		return crashed(scenario, nil, fmt.Errorf("start run: %w", err))
	}
	return collect(scenario, stream, sink)
}

// whyMissing is the reasons the target gave for missing capabilities, as
// " (cap: reason; ...)", or "" when it gave none.
func whyMissing(ti *chaos.TargetInfo, missing []string) string {
	var why []string
	for _, c := range missing {
		if r := ti.GetUnavailable()[c]; r != "" {
			why = append(why, c+": "+r)
		}
	}
	if len(why) == 0 {
		return ""
	}
	return " (" + strings.Join(why, "; ") + ")"
}

func skipped(scenario, why string, missing []string) *RunResult {
	return &RunResult{Scenario: scenario, Status: chaos.Status_STATUS_SKIP, Summary: why, Missing: missing}
}

// environment gets the run's environment from the provider: Attach when asked
// to (or when the provider cannot provision), else Provision. It returns a
// teardown func, always non-nil, that the caller defers whatever the error.
//
// Teardown is armed BEFORE Provision is called, so a failed or interrupted
// Provision is torn down too. A provider's Teardown must therefore be safe after
// a partial or zero provision.
func environment(
	ctx context.Context, info *chaos.ScenarioInfo, pinfo *chaos.ProviderInfo, opts RunOptions, sink Sink,
) (env *chaos.EnvironmentDescriptor, teardown func(), err error) {
	teardown = func() {}
	if opts.Attach || !pinfo.GetCanProvision() {
		if !pinfo.GetCanAttach() {
			return nil, teardown, fmt.Errorf("provider %q can neither provision nor attach", pinfo.GetName())
		}
		env, err = opts.Provider.Attach(ctx, opts.ProviderOptions)
		return env, teardown, err
	}
	runID, err := newRunID()
	if err != nil {
		return nil, teardown, err
	}
	if opts.Keep {
		note(sink, fmt.Sprintf("--keep: environment %s will be left standing", runID))
	} else {
		teardown = deferTeardown(
			ctx,
			opts.Provider,
			opts.Relaunch,
			&chaos.TeardownRequest{RunId: runID, Options: opts.ProviderOptions},
			sink,
		)
	}
	files, err := resolveFiles(opts.WorkDir, info.GetStackFiles())
	if err != nil {
		return nil, teardown, err
	}
	env, err = opts.Provider.Provision(ctx, &chaos.ProvisionRequest{
		RunId:            runID,
		Stack:            info.GetStack(),
		EnvironmentFiles: files,
		WorkDir:          opts.WorkDir,
		Options:          opts.ProviderOptions,
	}, sink)
	return env, teardown, err
}

func resolveFiles(workDir string, files []string) ([]string, error) {
	if workDir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		workDir = wd
	}
	out := make([]string, 0, len(files))
	for _, f := range files {
		if !filepath.IsAbs(f) {
			f = filepath.Join(workDir, f)
		}
		out = append(out, f)
	}
	return out, nil
}

// newRunID is unique per run and safe as part of a Kubernetes name: providers
// name what they create after it.
func newRunID() (string, error) {
	n, err := nonce()
	if err != nil {
		return "", err
	}
	return "chaos-" + n[:10], nil
}

func note(sink Sink, text string) {
	if sink != nil {
		sink.Step(text)
	}
}

// eventStream is the receive half of a Run stream (the seam collect is tested on).
type eventStream interface {
	Recv() (*chaos.RunEvent, error)
}

// collect drains a Run stream into a RunResult. The verdict rules:
//
//   - The FIRST verdict is final. Steps and log lines after it are dropped (and
//     counted, so the drop is visible), and a later verdict with the same status
//     is ignored.
//   - A later verdict with a DIFFERENT status makes the run a FAIL: a scenario
//     that reported both outcomes has not passed, whichever came first.
//   - A verdict whose status was never set (chaos.VerdictUnset) is a FAIL, never
//     the proto3 default PASS.
//   - A stream that ends with no verdict is a FAIL.
//   - A stream that breaks before the verdict (the plugin crashed) returns a FAIL
//     result carrying the error as its summary AND the error, so the caller both
//     records the run and reports it as an error.
func collect(scenario string, stream eventStream, sink Sink) (*RunResult, error) {
	c := &collector{scenario: scenario, sink: sink}
	for {
		ev, recvErr := stream.Recv()
		if errors.Is(recvErr, io.EOF) {
			break
		}
		if recvErr != nil {
			if c.first != nil {
				break // the verdict is already in; a broken stream after it changes nothing
			}
			return crashed(scenario, c.steps, fmt.Errorf("run stream: %w", recvErr))
		}
		c.handle(ev)
	}
	return c.result(), nil
}

// collector accumulates one Run stream for collect.
type collector struct {
	sink     Sink
	first    *chaos.Verdict
	second   *chaos.Verdict
	scenario string
	steps    []string
	dropped  int
}

func (c *collector) handle(ev *chaos.RunEvent) {
	if c.first != nil {
		if v := ev.GetVerdict(); v != nil && c.second == nil && effectiveStatus(v) != effectiveStatus(c.first) {
			c.second = v
			return
		}
		c.dropped++
		return
	}
	switch k := ev.GetKind().(type) {
	case *chaos.RunEvent_Step:
		c.steps = append(c.steps, k.Step.GetText())
		if c.sink != nil {
			c.sink.Step(k.Step.GetText())
		}
	case *chaos.RunEvent_Log:
		if c.sink != nil {
			c.sink.Log(k.Log.GetComponent(), k.Log.GetLine())
		}
	case *chaos.RunEvent_Verdict:
		c.first = k.Verdict
	}
}

func (c *collector) result() *RunResult {
	if c.dropped > 0 && c.sink != nil {
		c.sink.Log("chaos-lab", fmt.Sprintf("ignored %d event(s) the scenario sent after its verdict", c.dropped))
	}
	if c.first == nil {
		return &RunResult{
			Scenario: c.scenario,
			Status:   chaos.Status_STATUS_FAIL,
			Summary:  "no verdict received",
			Steps:    c.steps,
		}
	}
	res := &RunResult{
		Scenario: c.scenario,
		Status:   effectiveStatus(c.first),
		Summary:  c.first.GetSummary(),
		Steps:    c.first.GetSteps(),
	}
	if len(res.Steps) == 0 {
		res.Steps = c.steps
	}
	if chaos.VerdictUnset(c.first) {
		res.Summary = "scenario returned a verdict with no status set (failing closed rather than reading it as PASS)"
	}
	if c.second != nil {
		res.Status = chaos.Status_STATUS_FAIL
		res.Summary = fmt.Sprintf("contradictory verdicts: first %s (%s), then %s (%s)",
			chaos.StatusName(effectiveStatus(c.first)), c.first.GetSummary(),
			chaos.StatusName(effectiveStatus(c.second)), c.second.GetSummary())
	}
	return res
}

// effectiveStatus is the status the host acts on: an unset verdict is a FAIL.
func effectiveStatus(v *chaos.Verdict) chaos.Status {
	if chaos.VerdictUnset(v) {
		return chaos.Status_STATUS_FAIL
	}
	return v.GetStatus()
}

// crashed is the result of a run the plugin broke off: a FAIL whose summary is
// the error, returned together with the error itself. Returning a result (not
// nil) is what lets the CLI and TUI record the run in the history and the
// chaos-result ConfigMap instead of dropping it.
func crashed(scenario string, steps []string, err error) (*RunResult, error) {
	return &RunResult{
		Scenario: scenario,
		Status:   chaos.Status_STATUS_FAIL,
		Summary:  "plugin crashed mid-run: " + err.Error(),
		Steps:    steps,
	}, err
}

// teardownTimeout bounds an environment teardown. It runs on a context
// detached from the run's (see deferTeardown), so it needs its own bound.
const teardownTimeout = 5 * time.Minute

// deferTeardown returns the func that tears the environment down at the end of
// a run. It runs on context.WithoutCancel(ctx): the run's own context is exactly
// what is canceled when a run is interrupted (SIGINT), and a teardown on it
// would fail at once and leave the environment up. A teardown error is reported
// to the sink, never discarded: it means an environment may still be standing.
// A provider whose process is gone is not asked: a new process of it is
// started with relaunch, once, and asked instead, since Teardown needs only the
// run id and the options. Without relaunch, or when that fails or the new
// process dies too, it is reported the same way, never retried.
func deferTeardown(
	ctx context.Context, p Provider, relaunch func() (Provider, func(), error), req *chaos.TeardownRequest, sink Sink,
) func() {
	report := func(msg string) {
		if sink != nil {
			sink.Step(msg)
			return
		}
		slog.Warn(msg)
	}
	return func() {
		id := req.GetRunId()
		if newProviderWatch(p, "").died() != nil {
			if relaunch == nil {
				report("the provider is gone, so environment " + id +
					" was not torn down: it may still be up unless the provider cleans up after itself")
				return
			}
			note(sink, "the provider died, so environment "+id+" is torn down by a new provider process")
			fresh, closeFresh, err := relaunch()
			if err != nil {
				report(fmt.Sprintf("the provider died and could not be started again, so environment %s "+
					"was not torn down: it may still be up: %v", id, err))
				return
			}
			defer closeFresh()
			p = fresh
		}
		note(sink, "tearing down environment "+id)
		tctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), teardownTimeout)
		defer cancel()
		if err := p.Teardown(tctx, req, sink); err != nil {
			var de *ProviderDiedError
			if errors.As(newProviderWatch(p, "").died(), &de) {
				err = fmt.Errorf("%w (the provider process exited: %s)", err, de.Status)
			}
			report(fmt.Sprintf("teardown failed, environment %s may still be up: %v", id, err))
		}
	}
}

func find(ctx context.Context, loaded []*Loaded, scenario string) (*Loaded, *chaos.ScenarioInfo, error) {
	for _, l := range loaded {
		list, err := l.Client.List(ctx, &chaos.Empty{})
		if err != nil {
			continue
		}
		for _, si := range list.GetScenarios() {
			if si.GetName() == scenario {
				return l, si, nil
			}
		}
	}
	return nil, nil, fmt.Errorf("scenario %q not found in any plugin", scenario)
}

func nonce() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
