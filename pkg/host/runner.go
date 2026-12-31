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
}

// StatusName is the outcome as reported and recorded: the verdict's name.
// (Records from before v0.14.0 may also say ERROR, for a run whose provider
// plugin died.)
func (r *RunResult) StatusName() string { return chaos.StatusName(r.Status) }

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
	Provider    Provider
	Params      map[string]string
	NewTarget   TargetFactory
	WorkDir     string
	BuiltinCaps []string
	Extensions  []*LoadedExtension
	// StackFiles, when set, are the environment to provision in place of
	// the one the scenario declares: its stack files and its Stack are
	// then not used.
	StackFiles []string
	// HostName names the tool hosting the run where the run puts a name on
	// the machine or in its output: the short socket fallback directory
	// (/tmp/<name>-<uid>) and the component of the host's own log lines.
	// Empty is DefaultName.
	HostName string
	// KeepNote, when set and Keep is, is the step the run prints for the
	// environment it leaves standing (how to reach it again, in the caller's
	// own terms). Nil prints nothing.
	KeepNote func(runID string) string
	Attach   bool
	Keep     bool
}

// DefaultName is the host name used when the caller sets none.
const DefaultName = "chaos-lab"

func (o RunOptions) hostName() string {
	if o.HostName == "" {
		return DefaultName
	}
	return o.HostName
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
	b.Provider, b.ProviderVersion = pinfo.Name, pinfo.Version

	required := chaos.RequiredNames(info)
	possible := possibleCaps(opts.BuiltinCaps, pinfo.Capabilities, opts.Extensions)
	if missing := chaos.MissingCaps(required, possible); len(missing) > 0 {
		return skipped(
			scenario,
			fmt.Sprintf("backend %q cannot offer required capabilities: %v", pinfo.Name, missing),
			missing,
		), nil
	}

	// The Target socket directory is made BEFORE provisioning: a socket path the OS
	// cannot bind (sun_path) must fail the run before an environment is stood up.
	sockDir, err := newTargetSocketDir(opts.hostName())
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(sockDir) }() //nolint:errcheck // best-effort cleanup of a temp dir

	env, teardown, err := environment(ctx, info, pinfo, opts, sink)
	defer teardown()
	if reason, ok := skipReason(err); ok {
		return skipped(scenario, reason, nil), nil
	}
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
	return collect(scenario, stream, sink, opts.hostName())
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
	ctx context.Context, info *chaos.ScenarioInfo, pinfo *ProviderInfo, opts RunOptions, sink Sink,
) (env *chaos.EnvironmentDescriptor, teardown func(), err error) {
	teardown = func() {}
	if opts.Attach || !pinfo.CanProvision {
		if !pinfo.CanAttach {
			return nil, teardown, fmt.Errorf("backend %q can neither provision nor attach", pinfo.Name)
		}
		env, err = opts.Provider.Attach(ctx)
		return env, teardown, err
	}
	runID, err := newRunID()
	if err != nil {
		return nil, teardown, err
	}
	if opts.Keep {
		if opts.KeepNote != nil {
			note(sink, opts.KeepNote(runID))
		}
	} else {
		teardown = deferTeardown(ctx, opts.Provider, runID, sink)
	}
	declared, stackFiles := info.GetStack(), info.GetStackFiles()
	if len(opts.StackFiles) > 0 {
		declared, stackFiles = nil, opts.StackFiles
	}
	workDir, files, err := resolveFiles(opts.WorkDir, stackFiles)
	if err != nil {
		return nil, teardown, err
	}
	env, err = opts.Provider.Provision(ctx, &ProvisionRequest{
		RunID:            runID,
		Stack:            declared,
		EnvironmentFiles: files,
		WorkDir:          workDir,
		Required:         chaos.RequiredNames(info),
	}, sink)
	return env, teardown, err
}

// possibleCaps is everything a run could offer before anything is stood up:
// the Target's built-in capabilities, the provider's promise, and what each
// extension provides, counted only when that extension's own requirements are
// among the first two (as WrapTarget decides at the second gate). Counting an
// extension that cannot run here would pass the first gate, provision, and
// SKIP at the second.
func possibleCaps(builtin, promised []string, exts []*LoadedExtension) []string {
	base := append(append([]string(nil), builtin...), promised...)
	possible := append([]string(nil), base...)
	for _, e := range exts {
		if len(chaos.MissingCaps(e.Info.GetRequires(), base)) == 0 {
			possible = append(possible, e.Info.GetProvides()...)
		}
	}
	return possible
}

// resolveFiles makes workDir (the current directory when empty) and every
// relative file in files absolute.
func resolveFiles(workDir string, files []string) (string, []string, error) {
	if workDir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return "", nil, err
		}
		workDir = wd
	}
	workDir, err := filepath.Abs(workDir)
	if err != nil {
		return "", nil, err
	}
	out := make([]string, 0, len(files))
	for _, f := range files {
		if !filepath.IsAbs(f) {
			f = filepath.Join(workDir, f)
		}
		out = append(out, f)
	}
	return workDir, out, nil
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
func collect(scenario string, stream eventStream, sink Sink, source string) (*RunResult, error) {
	c := &collector{scenario: scenario, sink: sink, source: source}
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
	source   string // the component the collector's own log lines carry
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
		c.sink.Log(c.source, fmt.Sprintf("ignored %d event(s) the scenario sent after its verdict", c.dropped))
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
func deferTeardown(ctx context.Context, p Provider, runID string, sink Sink) func() {
	return func() {
		tctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), teardownTimeout)
		defer cancel()
		if err := p.Teardown(tctx, runID, sink); err != nil {
			msg := fmt.Sprintf("teardown failed, environment %s may still be up: %v", runID, err)
			if sink != nil {
				sink.Step(msg)
				return
			}
			slog.Warn(msg)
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
