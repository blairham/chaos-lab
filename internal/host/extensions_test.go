// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package host

import (
	"context"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// capTarget is a minimal target advertising a fixed capability set.
type capTarget struct {
	chaos.UnimplementedTargetServer
	caps  []chaos.Capability
	names []string
}

func (t *capTarget) Info(context.Context, *chaos.Empty) (*chaos.TargetInfo, error) {
	return &chaos.TargetInfo{Name: "fake", Capabilities: t.caps, CapabilityNames: t.names}, nil
}

// fakeExtClient records Call requests and returns a fixed payload.
type fakeExtClient struct {
	lastCall *chaos.ExtCallReq
	reply    []byte
}

func (f *fakeExtClient) DescribeExtension(
	context.Context, *chaos.Empty, ...grpc.CallOption,
) (*chaos.ExtensionInfo, error) {
	return &chaos.ExtensionInfo{}, nil
}

func (f *fakeExtClient) Call(
	_ context.Context, req *chaos.ExtCallReq, _ ...grpc.CallOption,
) (*chaos.ExtResp, error) {
	f.lastCall = req
	return &chaos.ExtResp{Payload: f.reply}, nil
}

func ext(name string, ops, provides, requires []string, client chaos.ExtensionClient) *LoadedExtension {
	return &LoadedExtension{
		BinName: name + "-extension",
		Info:    &chaos.ExtensionInfo{Name: name, Ops: ops, Provides: provides, Requires: requires},
		Client:  client,
	}
}

// An extension's provided capabilities are advertised only on targets covering
// its requirements.
func TestWrapTargetMergesApplicableExtensionCaps(t *testing.T) {
	base := &capTarget{caps: []chaos.Capability{chaos.Capability_CAP_INFRA_FAULT}}
	applicable := ext("kv", []string{"kv.op"}, []string{"kv-probe"}, []string{chaos.CapInfraFault}, &fakeExtClient{})
	inapplicable := ext(
		"mesh",
		[]string{"mesh.op"},
		[]string{"mesh-extra"},
		[]string{chaos.CapChaosMesh},
		&fakeExtClient{},
	)

	ts := WrapTarget(base, []*LoadedExtension{applicable, inapplicable})
	ti, err := ts.Info(context.Background(), &chaos.Empty{})
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	have := chaos.TargetCapabilityNames(ti)
	set := strings.Join(have, ",")
	if !strings.Contains(set, "kv-probe") {
		t.Fatalf("applicable extension's capability not merged: %v", have)
	}
	if strings.Contains(set, "mesh-extra") {
		t.Fatalf("inapplicable extension's capability leaked in: %v", have)
	}
	if !strings.Contains(set, chaos.CapInfraFault) {
		t.Fatalf("target's own capability lost: %v", have)
	}
}

// Ext routes to the extension declaring the op, carrying the run's endpoint;
// an unknown op is a clear Unimplemented.
func TestExtRouting(t *testing.T) {
	fc := &fakeExtClient{reply: []byte("pong")}
	ts := WrapTarget(&capTarget{}, []*LoadedExtension{
		ext("kv", []string{"kv.op"}, nil, nil, fc),
	})
	w, ok := ts.(*extTarget)
	if !ok {
		t.Fatalf("WrapTarget returned %T, want *extTarget", ts)
	}
	w.setEndpoint("unix:///tmp/run.sock")

	resp, err := ts.Ext(context.Background(), &chaos.ExtReq{Op: "kv.op", Payload: []byte("ping")})
	if err != nil {
		t.Fatalf("Ext: %v", err)
	}
	if string(resp.GetPayload()) != "pong" {
		t.Fatalf("payload = %q, want pong", resp.GetPayload())
	}
	if fc.lastCall.GetTargetEndpoint() != "unix:///tmp/run.sock" {
		t.Fatalf("extension not handed the run endpoint: %q", fc.lastCall.GetTargetEndpoint())
	}
	if string(fc.lastCall.GetPayload()) != "ping" {
		t.Fatalf("payload not forwarded: %q", fc.lastCall.GetPayload())
	}

	_, err = ts.Ext(context.Background(), &chaos.ExtReq{Op: "nope"})
	if status.Code(err) != codes.Unimplemented {
		t.Fatalf("unknown op should be Unimplemented, got %v", err)
	}
}

// WrapTarget with no extensions is the identity — no wrapper in the way of the
// runner's optional-interface assertions.
func TestWrapTargetNoExtensionsIsIdentity(t *testing.T) {
	base := &capTarget{}
	if ts := WrapTarget(base, nil); ts != chaos.TargetServer(base) {
		t.Fatal("empty extension set should return the target unchanged")
	}
}
