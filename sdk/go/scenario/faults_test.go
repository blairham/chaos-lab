// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package scenario

import (
	"context"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// faultClient records the fault calls; any other call panics on the nil
// embedded client.
type faultClient struct {
	chaos.TargetClient
	injected []*chaos.FaultReq
	reverted []*chaos.FaultHandle
}

func (c *faultClient) InjectFault(
	_ context.Context,
	r *chaos.FaultReq,
	_ ...grpc.CallOption,
) (*chaos.FaultHandle, error) {
	c.injected = append(c.injected, r)
	return &chaos.FaultHandle{Id: "h1", Kind: r.GetKind(), Component: r.GetComponent()}, nil
}

func (c *faultClient) RevertFault(_ context.Context, h *chaos.FaultHandle, _ ...grpc.CallOption) (*chaos.Empty, error) {
	c.reverted = append(c.reverted, h)
	return &chaos.Empty{}, nil
}

func TestFaultHelpersSendTheirKind(t *testing.T) {
	ctx := context.Background()
	c := &faultClient{}
	tg := &Target{cli: c}
	want := []*chaos.FaultReq{
		{Kind: chaos.CapNetworkPartition, Component: "api", TargetComponent: "db", Direction: "to", Duration: "1m"},
		{Kind: chaos.CapNetworkDelay, Component: "api", Latency: "250ms"},
		{Kind: chaos.CapCPUStress, Component: "api", Workers: 2, Load: 80},
		{Kind: chaos.CapMemoryStress, Component: "api", Workers: 1, Size: "64MB"},
		{Kind: chaos.CapPause, Component: "api", Duration: "30s"},
	}
	calls := []func() (*Fault, error){
		func() (*Fault, error) { return tg.Partition(ctx, "api", "db", "to", "1m") },
		func() (*Fault, error) { return tg.Delay(ctx, "api", "250ms", "") },
		func() (*Fault, error) { return tg.StressCPUFault(ctx, "api", 2, 80, "") },
		func() (*Fault, error) { return tg.StressMemoryFault(ctx, "api", 1, "64MB", "") },
		func() (*Fault, error) { return tg.Pause(ctx, "api", "30s") },
	}
	for i, call := range calls {
		f, err := call()
		if err != nil {
			t.Fatal(err)
		}
		if !proto.Equal(c.injected[i], want[i]) {
			t.Errorf("sent %v, want %v", c.injected[i], want[i])
		}
		if f.Kind() != want[i].GetKind() {
			t.Errorf("Kind = %q, want %q", f.Kind(), want[i].GetKind())
		}
	}
}

func TestFaultRevertIsOnce(t *testing.T) {
	ctx := context.Background()
	c := &faultClient{}
	f, err := (&Target{cli: c}).Pause(ctx, "api", "")
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := f.Revert(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if len(c.reverted) != 1 || c.reverted[0].GetId() != "h1" {
		t.Errorf("reverted %v, want h1 once", c.reverted)
	}
}
