// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package host

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// A provider that cannot serve a scenario says so with a SkipError, and the run
// is a SKIP with its reason, not an error. What Provision began is still torn
// down.
func TestAProvisionSkipIsASkip(t *testing.T) {
	for name, perr := range map[string]error{
		"SkipError":       &SkipError{Reason: "dry run: rendered only"},
		"wrapped ErrSkip": fmt.Errorf("dry run: rendered only: %w", ErrSkip),
		"wrapped SkipErr": fmt.Errorf("provision: %w", &SkipError{Reason: "dry run: rendered only"}),
	} {
		t.Run(name, func(t *testing.T) {
			p := &fakeProvider{provisionErr: perr}
			res, err := Run(context.Background(), loadedWith(&fakeScenarioClient{}), "S", optsFor(p), nil)
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			want := "dry run: rendered only"
			if name == "wrapped ErrSkip" {
				want += ": skip"
			}
			if res.Status != chaos.Status_STATUS_SKIP || res.Summary != want {
				t.Fatalf("result = %s %q, want SKIP %q", res.StatusName(), res.Summary, want)
			}
			if p.teardowns != 1 {
				t.Fatalf("teardowns = %d, want 1", p.teardowns)
			}
		})
	}
}

func TestAnAttachSkipIsASkip(t *testing.T) {
	p := &fakeProvider{attachErr: &SkipError{Reason: "no environment to attach to"}}
	opts := optsFor(p)
	opts.Attach = true
	res, err := Run(context.Background(), loadedWith(&fakeScenarioClient{}), "S", opts, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Status != chaos.Status_STATUS_SKIP || res.Summary != "no environment to attach to" {
		t.Fatalf("result = %s %q, want SKIP", res.StatusName(), res.Summary)
	}
}

// Any other provider error is still an error.
func TestAProvisionErrorIsStillAnError(t *testing.T) {
	p := &fakeProvider{provisionErr: fmt.Errorf("cluster unreachable")}
	if _, err := Run(context.Background(), loadedWith(&fakeScenarioClient{}), "S", optsFor(p), nil); err == nil {
		t.Fatal("Run returned no error for a failed provision")
	}
}

// The provider learns what the scenario requires before it provisions.
func TestProvisionIsToldTheRequiredCapabilities(t *testing.T) {
	p := &fakeProvider{info: &ProviderInfo{Name: "fake", CanProvision: true, Capabilities: []string{"kafka-admin"}}}
	_, _ = Run(context.Background(), loadedWith(&needyClient{caps: []string{"kafka-admin"}}), "S", optsFor(p), nil)
	if len(p.provisions) != 1 || !slices.Equal(p.provisions[0].Required, []string{"kafka-admin"}) {
		t.Fatalf("provisions = %d, Required = %v; want one with [kafka-admin]", len(p.provisions), p.provisions)
	}
}

// The runner narrates no teardown of its own (the provider does, through its
// sink), and prints the caller's keep note only.
func TestTheRunnerLeavesTeardownAndKeepWordingToItsCaller(t *testing.T) {
	sink := &stepSink{}
	p := &fakeProvider{}
	if _, err := Run(context.Background(), loadedWith(&fakeScenarioClient{}), "S", optsFor(p), sink); err != nil {
		t.Fatal(err)
	}
	if p.teardowns != 1 || len(sink.steps) != 0 {
		t.Fatalf("teardowns = %d, runner steps = %q; want 1 and none", p.teardowns, sink.steps)
	}

	sink = &stepSink{}
	opts := optsFor(&fakeProvider{})
	opts.Keep = true
	if _, err := Run(context.Background(), loadedWith(&fakeScenarioClient{}), "S", opts, sink); err != nil {
		t.Fatal(err)
	}
	if len(sink.steps) != 0 {
		t.Fatalf("keep with no KeepNote printed %q", sink.steps)
	}
	opts.KeepNote = func(id string) string { return "kept " + id }
	if _, err := Run(context.Background(), loadedWith(&fakeScenarioClient{}), "S", opts, sink); err != nil {
		t.Fatal(err)
	}
	if len(sink.steps) != 1 || sink.steps[0][:5] != "kept " {
		t.Fatalf("keep note steps = %q, want one from KeepNote", sink.steps)
	}
}

// An extension whose own requirements this run cannot offer does not count at
// the first gate, so its capability SKIPs the scenario before anything is
// provisioned rather than after.
func TestAnExtensionThatCannotRunDoesNotPassTheFirstGate(t *testing.T) {
	p := &fakeProvider{}
	opts := optsFor(p)
	opts.Extensions = []*LoadedExtension{ext("probe", []string{"probe"}, []string{"kv-probe"}, []string{"redis"}, nil)}
	res, err := Run(context.Background(), loadedWith(&needyClient{caps: []string{"kv-probe"}}), "S", opts, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != chaos.Status_STATUS_SKIP || len(p.provisions) != 0 {
		t.Fatalf("result = %s, provisions = %d; want SKIP and none", res.StatusName(), len(p.provisions))
	}

	// With its requirement offered, the same extension does count.
	p = &fakeProvider{}
	opts = optsFor(p)
	opts.BuiltinCaps = []string{"redis"}
	opts.Extensions = []*LoadedExtension{ext("probe", []string{"probe"}, []string{"kv-probe"}, []string{"redis"}, nil)}
	_, _ = Run(context.Background(), loadedWith(&needyClient{caps: []string{"kv-probe"}}), "S", opts, nil)
	if len(p.provisions) != 1 {
		t.Fatalf("provisions = %d, want 1 once the extension's requirement is offered", len(p.provisions))
	}
}
