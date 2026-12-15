// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package host_test

import (
	"context"
	"net"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	"github.com/blairham/chaos-lab/internal/host"
	"github.com/blairham/chaos-lab/pkg/chaos"
	"github.com/blairham/chaos-lab/sdk/go/provider"
)

type sdkProvider struct{ tornDown []string }

func (p *sdkProvider) Info(context.Context) (*provider.Info, error) {
	return &provider.Info{Name: "sdk", CanProvision: true}, nil
}

func (p *sdkProvider) Provision(
	_ context.Context,
	req *provider.ProvisionRequest,
	pr provider.Progress,
) (*provider.Environment, error) {
	pr.Step("creating namespace " + req.GetRunId())
	return &provider.Environment{
		KubeContext: "kind-x",
		Namespace:   req.GetRunId(),
		Components:  map[string]*provider.Component{"api": {Selector: map[string]string{"app": "api"}}},
	}, nil
}

func (p *sdkProvider) Attach(context.Context, map[string]string) (*provider.Environment, error) {
	return nil, provider.ErrNotSupported
}

func (p *sdkProvider) Teardown(_ context.Context, req *provider.TeardownRequest, pr provider.Progress) error {
	pr.Step("deleting namespace " + req.GetRunId())
	p.tornDown = append(p.tornDown, req.GetRunId())
	return nil
}

type steps struct{ got []string }

func (s *steps) Step(t string)      { s.got = append(s.got, t) }
func (s *steps) Log(string, string) {}

// The host's client and the SDK's server, over a real gRPC connection: what a
// provider sends is what the host reads.
func TestHostAndProviderSDKAgreeOverGRPC(t *testing.T) {
	impl := &sdkProvider{}
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer()
	chaos.RegisterEnvironmentServer(srv, provider.NewServer(impl))
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	p := host.NewGRPCProvider(chaos.NewEnvironmentClient(conn))
	ctx := context.Background()

	sink := &steps{}
	env, err := p.Provision(ctx, &chaos.ProvisionRequest{RunId: "chaos-abc"}, sink)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if env.GetNamespace() != "chaos-abc" || env.GetComponents()["api"].GetSelector()["app"] != "api" {
		t.Fatalf("env = %v", env)
	}
	if err := p.Teardown(ctx, &chaos.TeardownRequest{RunId: "chaos-abc"}, sink); err != nil {
		t.Fatalf("Teardown: %v", err)
	}
	if len(impl.tornDown) != 1 || impl.tornDown[0] != "chaos-abc" {
		t.Fatalf("tore down %v", impl.tornDown)
	}
	want := []string{"creating namespace chaos-abc", "deleting namespace chaos-abc"}
	if len(sink.got) != 2 || sink.got[0] != want[0] || sink.got[1] != want[1] {
		t.Fatalf("steps = %q, want %q", sink.got, want)
	}
	if _, err := p.Attach(ctx, nil); err == nil {
		t.Fatal("Attach on a provision-only provider: no error")
	}
}
