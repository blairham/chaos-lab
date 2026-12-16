// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package host

import (
	"context"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"google.golang.org/grpc"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// needyClient serves one scenario that requires caps and declares files.
type needyClient struct {
	fakeScenarioClient
	caps  []string
	files []string
}

func (n *needyClient) List(context.Context, *chaos.Empty, ...grpc.CallOption) (*chaos.ScenarioList, error) {
	return &chaos.ScenarioList{Scenarios: []*chaos.ScenarioInfo{{
		Name: "S", RequiredCaps: n.caps, StackFiles: n.files,
	}}}, nil
}

// A capability nothing in this run could ever offer is a SKIP before anything
// is provisioned: standing up an environment only to skip on it wastes minutes.
func TestRunSkipsBeforeProvisioningWhenNothingCanOfferACapability(t *testing.T) {
	p := &fakeProvider{}
	res, err := Run(context.Background(), loadedWith(&needyClient{caps: []string{"kafka-admin"}}), "S", optsFor(p), nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Status != chaos.Status_STATUS_SKIP {
		t.Fatalf("status = %v, want SKIP", res.Status)
	}
	if len(p.provisions) != 0 || p.teardowns != 0 {
		t.Fatalf("provisioned %d times, tore down %d times; want neither", len(p.provisions), p.teardowns)
	}
	// No Target was built, so the backend is the provider alone.
	if res.Backend != (Backend{Provider: "fake"}) || !slices.Equal(res.Missing, []string{"kafka-admin"}) {
		t.Fatalf("backend %+v, missing %v; want the provider and kafka-admin", res.Backend, res.Missing)
	}
}

// A provider that promises a capability passes the first gate, but the
// environment it actually built decides: a promise it did not keep is a SKIP,
// and what it stood up is still torn down.
func TestRunSkipsAfterProvisioningWhenTheEnvironmentLacksACapability(t *testing.T) {
	p := &fakeProvider{info: &chaos.ProviderInfo{
		Name: "fake", CanProvision: true, CapabilityNames: []string{"kafka-admin"},
	}}
	res, err := Run(context.Background(), loadedWith(&needyClient{caps: []string{"kafka-admin"}}), "S", optsFor(p), nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Status != chaos.Status_STATUS_SKIP || !strings.Contains(res.Summary, "kafka-admin") {
		t.Fatalf("result = %v %q, want a SKIP naming kafka-admin", res.Status, res.Summary)
	}
	if len(p.provisions) != 1 || p.teardowns != 1 {
		t.Fatalf("provisions = %d, teardowns = %d; want 1 and 1", len(p.provisions), p.teardowns)
	}
	if res.Backend.String() != "fake/fake" || !slices.Equal(res.Missing, []string{"kafka-admin"}) {
		t.Fatalf("backend %+v, missing %v; want fake/fake and kafka-admin", res.Backend, res.Missing)
	}
}

// The environment's own capabilities reach the Target, so a scenario that needs
// one runs when the environment has it.
func TestRunPassesWhenTheEnvironmentAddsTheCapability(t *testing.T) {
	p := &fakeProvider{
		info: &chaos.ProviderInfo{Name: "fake", CanProvision: true, CapabilityNames: []string{"kafka-admin"}},
		env:  &chaos.EnvironmentDescriptor{KubeContext: "kind-test", CapabilityNames: []string{"kafka-admin"}},
	}
	res, err := Run(context.Background(), loadedWith(&needyClient{caps: []string{"kafka-admin"}}), "S", optsFor(p), nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Status != chaos.Status_STATUS_PASS {
		t.Fatalf("status = %v %q, want PASS", res.Status, res.Summary)
	}
	if res.Backend.String() != "fake/fake" || res.Missing != nil {
		t.Fatalf("backend %+v, missing %v; want fake/fake and nothing missing", res.Backend, res.Missing)
	}
}

// Teardown names the same run id Provision was given, or the provider cannot
// tell its own environment from another run's.
func TestRunTearsDownTheRunItProvisioned(t *testing.T) {
	p := &fakeProvider{}
	if _, err := Run(context.Background(), loadedWith(&fakeScenarioClient{}), "S", optsFor(p), nil); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(p.provisions) != 1 {
		t.Fatalf("provisions = %d, want 1", len(p.provisions))
	}
	id := p.provisions[0].GetRunId()
	if id == "" || p.teardownRunID != id {
		t.Fatalf("provisioned %q, tore down %q", id, p.teardownRunID)
	}
}

// Attaching stands nothing up, so nothing is torn down.
func TestRunAttachNeverTearsDown(t *testing.T) {
	p := &fakeProvider{}
	opts := optsFor(p)
	opts.Attach = true
	if _, err := Run(context.Background(), loadedWith(&fakeScenarioClient{}), "S", opts, nil); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if p.attaches != 1 || len(p.provisions) != 0 || p.teardowns != 0 {
		t.Fatalf("attaches = %d, provisions = %d, teardowns = %d; want 1, 0, 0",
			p.attaches, len(p.provisions), p.teardowns)
	}
}

// A provider that can only attach is attached to, even without --attach.
func TestRunAttachesWhenTheProviderCannotProvision(t *testing.T) {
	p := &fakeProvider{info: &chaos.ProviderInfo{Name: "fake", CanAttach: true}}
	if _, err := Run(context.Background(), loadedWith(&fakeScenarioClient{}), "S", optsFor(p), nil); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if p.attaches != 1 || len(p.provisions) != 0 {
		t.Fatalf("attaches = %d, provisions = %d; want 1, 0", p.attaches, len(p.provisions))
	}
}

// --keep leaves the environment standing.
func TestRunKeepSkipsTeardown(t *testing.T) {
	p := &fakeProvider{}
	opts := optsFor(p)
	opts.Keep = true
	if _, err := Run(context.Background(), loadedWith(&fakeScenarioClient{}), "S", opts, nil); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(p.provisions) != 1 || p.teardowns != 0 {
		t.Fatalf("provisions = %d, teardowns = %d; want 1, 0", len(p.provisions), p.teardowns)
	}
}

// Environment files reach the provider as absolute paths: the provider runs in
// its own process, from its own working directory.
func TestRunResolvesEnvironmentFilesAgainstTheWorkDir(t *testing.T) {
	p := &fakeProvider{}
	opts := optsFor(p)
	opts.WorkDir = "/repo"
	client := &needyClient{files: []string{"stacks/a.yaml", "/abs/b.yaml"}}
	if _, err := Run(context.Background(), loadedWith(client), "S", opts, nil); err != nil {
		t.Fatalf("Run: %v", err)
	}
	got := p.provisions[0].GetEnvironmentFiles()
	want := []string{filepath.Join("/repo", "stacks/a.yaml"), "/abs/b.yaml"}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("environment files = %v, want %v", got, want)
	}
}

// fakeProvisionStream replays events, then EOF.
type fakeProvisionStream struct{ evs []*chaos.ProvisionEvent }

func (f *fakeProvisionStream) Recv() (*chaos.ProvisionEvent, error) {
	if len(f.evs) == 0 {
		return nil, io.EOF
	}
	ev := f.evs[0]
	f.evs = f.evs[1:]
	return ev, nil
}

// A provider's progress reaches the sink, and the last ready event is the
// environment.
func TestDrainProvisionForwardsStepsAndKeepsTheLastReady(t *testing.T) {
	sink := &stepSink{}
	first := &chaos.EnvironmentDescriptor{Namespace: "first"}
	last := &chaos.EnvironmentDescriptor{Namespace: "last"}
	env, err := drainProvision(&fakeProvisionStream{evs: []*chaos.ProvisionEvent{
		{Kind: &chaos.ProvisionEvent_Step{Step: &chaos.Step{Text: "building"}}},
		{Kind: &chaos.ProvisionEvent_Ready{Ready: first}},
		{Kind: &chaos.ProvisionEvent_Ready{Ready: last}},
	}}, sink)
	if err != nil {
		t.Fatalf("drainProvision: %v", err)
	}
	if env.GetNamespace() != "last" || len(sink.steps) != 1 || sink.steps[0] != "building" {
		t.Fatalf("env = %q, steps = %q", env.GetNamespace(), sink.steps)
	}
}

// A provision stream that ends with no ready event is a failure, not an empty
// environment.
func TestProvisionWithoutReadyFails(t *testing.T) {
	p := &grpcProvider{c: &streamEnvClient{evs: []*chaos.ProvisionEvent{
		{Kind: &chaos.ProvisionEvent_Step{Step: &chaos.Step{Text: "building"}}},
	}}}
	if _, err := p.Provision(context.Background(), &chaos.ProvisionRequest{}, nil); err == nil ||
		!strings.Contains(err.Error(), "without describing") {
		t.Fatalf("err = %v, want a missing-descriptor error", err)
	}
}

type streamEnvClient struct {
	chaos.EnvironmentClient
	evs []*chaos.ProvisionEvent
}

func (c *streamEnvClient) Provision(
	context.Context, *chaos.ProvisionRequest, ...grpc.CallOption,
) (grpc.ServerStreamingClient[chaos.ProvisionEvent], error) {
	return &provisionClientStream{fakeProvisionStream: fakeProvisionStream{evs: c.evs}}, nil
}

type provisionClientStream struct {
	grpc.ClientStream
	fakeProvisionStream
}

func (s *provisionClientStream) Recv() (*chaos.ProvisionEvent, error) {
	return s.fakeProvisionStream.Recv()
}

// A capability the Target detects passes the first gate of an attached run, so
// the Target's own answer decides.
func TestStaticProviderOffersWhatTheTargetDetects(t *testing.T) {
	p := StaticProvider{
		Env:      &chaos.EnvironmentDescriptor{CapabilityNames: []string{"kafka-admin"}},
		Detected: []string{chaos.CapChaosMesh},
	}
	info, err := p.Info(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if missing := chaos.MissingCaps(
		[]string{"kafka-admin", chaos.CapChaosMesh},
		info.GetCapabilityNames(),
	); len(
		missing,
	) > 0 {
		t.Errorf("the attach provider does not offer %v", missing)
	}
	if missing := chaos.MissingCaps([]string{"state-dump"}, info.GetCapabilityNames()); len(missing) == 0 {
		t.Error("it offers what nobody claimed")
	}
}
