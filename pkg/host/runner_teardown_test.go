// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package host

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"google.golang.org/grpc"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// fakeProvider is a provisioning provider that records how it was called.
type fakeProvider struct {
	provisionErr   error
	attachErr      error
	teardownErr    error
	teardownCtxErr error
	info           *ProviderInfo
	env            *chaos.EnvironmentDescriptor
	onProvision    func()
	teardownRunID  string
	provisions     []*ProvisionRequest
	attaches       int
	teardowns      int
}

func (p *fakeProvider) Info(context.Context) (*ProviderInfo, error) {
	if p.info != nil {
		return p.info, nil
	}
	return &ProviderInfo{Name: "fake", CanProvision: true, CanAttach: true}, nil
}

func (p *fakeProvider) Provision(
	_ context.Context,
	req *ProvisionRequest,
	_ Sink,
) (*chaos.EnvironmentDescriptor, error) {
	p.provisions = append(p.provisions, req)
	if p.onProvision != nil {
		p.onProvision()
	}
	if p.provisionErr != nil {
		return nil, p.provisionErr
	}
	return p.descriptor(), nil
}

func (p *fakeProvider) Attach(context.Context) (*chaos.EnvironmentDescriptor, error) {
	p.attaches++
	if p.attachErr != nil {
		return nil, p.attachErr
	}
	return p.descriptor(), nil
}

func (p *fakeProvider) Teardown(ctx context.Context, runID string, _ Sink) error {
	p.teardowns++
	p.teardownRunID = runID
	p.teardownCtxErr = ctx.Err()
	return p.teardownErr
}

func (p *fakeProvider) descriptor() *chaos.EnvironmentDescriptor {
	if p.env != nil {
		return p.env
	}
	return &chaos.EnvironmentDescriptor{KubeContext: "kind-test", Namespace: "ns"}
}

// targetFrom builds a capTarget that advertises the environment's capabilities
// on top of builtin.
func targetFrom(builtin ...string) TargetFactory {
	return func(_ context.Context, env *chaos.EnvironmentDescriptor) (chaos.TargetServer, func(), error) {
		return &capTarget{names: append(append([]string(nil), builtin...), env.GetCapabilityNames()...)}, func() {}, nil
	}
}

func optsFor(p Provider) RunOptions {
	return RunOptions{Provider: p, NewTarget: targetFrom()}
}

// fakeScenarioClient serves one scenario; its Run stream calls onRecv before every
// Recv, then ends with a PASS verdict unless onRecv returned an error.
type fakeScenarioClient struct {
	onRecv func() error
}

func (f *fakeScenarioClient) List(context.Context, *chaos.Empty, ...grpc.CallOption) (*chaos.ScenarioList, error) {
	return &chaos.ScenarioList{Scenarios: []*chaos.ScenarioInfo{{Name: "S"}}}, nil
}

func (f *fakeScenarioClient) Describe(
	context.Context, *chaos.DescribeRequest, ...grpc.CallOption,
) (*chaos.ScenarioInfo, error) {
	return &chaos.ScenarioInfo{Name: "S"}, nil
}

func (f *fakeScenarioClient) Run(
	context.Context, *chaos.RunRequest, ...grpc.CallOption,
) (grpc.ServerStreamingClient[chaos.RunEvent], error) {
	return &verdictStream{onRecv: f.onRecv}, nil
}

// verdictStream ends with a PASS verdict (StatusSet, so collect does not fail it
// closed as a legacy zero verdict) unless onRecv errors first.
type verdictStream struct {
	grpc.ClientStream
	onRecv func() error
	sent   bool
}

func (s *verdictStream) Recv() (*chaos.RunEvent, error) {
	if s.onRecv != nil {
		if err := s.onRecv(); err != nil {
			return nil, err
		}
	}
	if s.sent {
		return nil, io.EOF
	}
	s.sent = true
	return &chaos.RunEvent{
		Kind: &chaos.RunEvent_Verdict{Verdict: &chaos.Verdict{Status: chaos.Status_STATUS_PASS, StatusSet: true}},
	}, nil
}

// stepSink records every step the run narrates.
type stepSink struct{ steps []string }

func (r *stepSink) Step(text string)   { r.steps = append(r.steps, text) }
func (r *stepSink) Log(string, string) {}

func loadedWith(c chaos.ScenarioClient) []*Loaded {
	return []*Loaded{{BinName: "fake-scenario", Client: c}}
}

// A Provision that fails part way (a readiness timeout, say) has already stood up some
// of the environment, so it must be torn down. Before the fix Teardown was registered only after
// a successful Provision, and the failed environment was left standing.
func TestRunTearsDownAFailedProvision(t *testing.T) {
	tgt := &fakeProvider{provisionErr: errors.New("component did not become ready")}

	_, err := Run(context.Background(), loadedWith(&fakeScenarioClient{}), "S", optsFor(tgt), nil)
	if err == nil || !strings.Contains(err.Error(), "did not become ready") {
		t.Fatalf("Run err = %v, want the Provision error", err)
	}
	if tgt.teardowns != 1 {
		t.Fatalf("Teardown called %d times after a failed Provision, want 1", tgt.teardowns)
	}
}

// Canceling the run (SIGINT on `chaos-lab run`) is exactly when the environment
// most needs tearing down, so Teardown must get a context that is NOT the canceled
// one: on it, the provider's deletes would fail instantly.
func TestRunTearsDownOnALiveContextAfterCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tgt := &fakeProvider{}
	client := &fakeScenarioClient{onRecv: func() error {
		cancel() // the operator interrupts mid-run
		return ctx.Err()
	}}

	_, err := Run(ctx, loadedWith(client), "S", optsFor(tgt), nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run err = %v, want context.Canceled", err)
	}
	if tgt.teardowns != 1 {
		t.Fatalf("Teardown called %d times, want 1", tgt.teardowns)
	}
	if tgt.teardownCtxErr != nil {
		t.Fatalf("Teardown ran on a dead context (ctx.Err() = %v), so it could not tear anything down", tgt.teardownCtxErr)
	}
}

// The same holds when the cancel lands while the environment is still being provisioned.
func TestRunTearsDownOnALiveContextWhenCancelledDuringProvision(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tgt := &fakeProvider{}
	tgt.onProvision = func() {
		cancel()
		tgt.provisionErr = ctx.Err()
	}

	_, err := Run(ctx, loadedWith(&fakeScenarioClient{}), "S", optsFor(tgt), nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run err = %v, want context.Canceled", err)
	}
	if tgt.teardowns != 1 || tgt.teardownCtxErr != nil {
		t.Fatalf("Teardown calls = %d, ctx.Err() inside = %v; want 1 call on a live context",
			tgt.teardowns, tgt.teardownCtxErr)
	}
}

// A Teardown error means a environment may still be standing; it must reach the operator,
// not be discarded.
func TestRunSurfacesATeardownError(t *testing.T) {
	tgt := &fakeProvider{teardownErr: errors.New("delete namespace chaos-x: forbidden")}
	sink := &stepSink{}

	res, err := Run(context.Background(), loadedWith(&fakeScenarioClient{}), "S", optsFor(tgt), sink)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Status != chaos.Status_STATUS_PASS {
		t.Fatalf("status = %v, want PASS (the scenario itself passed)", res.Status)
	}
	var found bool
	for _, s := range sink.steps {
		if strings.Contains(s, "teardown failed") && strings.Contains(s, "forbidden") {
			found = true
		}
	}
	if !found {
		t.Fatalf("teardown error not reported to the sink; steps = %q", sink.steps)
	}
}
