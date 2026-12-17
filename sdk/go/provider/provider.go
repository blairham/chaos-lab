// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package provider is the Go SDK for writing a chaos-lab environment provider:
// the plugin that stands up (or describes) the environment a scenario runs
// against. A tool that already deploys workloads, such as kind-compose,
// becomes a provider by implementing Provider and calling Serve from a binary
// named "<name>-provider".
//
// A provider never sees a scenario. It answers with an EnvironmentDescriptor:
// a kube context, a namespace, and a map from component name to the pods that
// implement it. chaos-lab does everything else.
package provider

import (
	"context"
	"errors"
	"time"

	goplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/blairham/chaos-lab/pkg/chaos"
	"github.com/blairham/chaos-lab/sdk/go/hostwatch"
)

// These types are re-exported so a provider need not import pkg/chaos.
type (
	// Info is chaos.ProviderInfo.
	Info = chaos.ProviderInfo
	// ProvisionRequest is chaos.ProvisionRequest.
	ProvisionRequest = chaos.ProvisionRequest
	// TeardownRequest is chaos.TeardownRequest.
	TeardownRequest = chaos.TeardownRequest
	// Environment is chaos.EnvironmentDescriptor.
	Environment = chaos.EnvironmentDescriptor
	// Component is chaos.ComponentRef.
	Component = chaos.ComponentRef
)

// Progress narrates a slow provision or teardown to the person running it.
type Progress interface {
	Step(text string)
	Log(component, line string)
}

// Provider is what a provider implements. Provision and Teardown are optional
// in practice: one that only attaches returns ErrNotSupported from them, and
// says so in Info.
type Provider interface {
	Info(ctx context.Context) (*Info, error)
	// Provision stands up what req declares (its Rig, or its EnvironmentFiles,
	// which take precedence) and describes it. Name everything after
	// req.RunId: Teardown gets only the run id.
	Provision(ctx context.Context, req *ProvisionRequest, p Progress) (*Environment, error)
	// Attach describes an environment that already exists.
	Attach(ctx context.Context, options map[string]string) (*Environment, error)
	// Teardown removes what Provision stood up for req.RunId. It is called
	// after every Provision, failed ones included, so it must be safe after a
	// partial or zero provision, and idempotent.
	Teardown(ctx context.Context, req *TeardownRequest, p Progress) error
}

// Abandoner is implemented by a Provider that has cleanup to do when the host
// dies without shutting it down (SIGKILL, the OOM killer): chaos-lab never
// calls Teardown then, so a provider that holds environments tears them down
// here, as chaos-lab would have. It is optional; a Provider without it simply
// exits.
//
// Serve calls Abandon once, after every call in flight has had its context
// canceled and returned, and exits when it returns or when ctx ends
// (hostwatch.CleanupTimeout).
type Abandoner interface {
	Abandon(ctx context.Context)
}

// ErrNotSupported is returned by an operation a provider does not offer.
var ErrNotSupported = errors.New("not supported by this provider")

// Serve runs p as a go-plugin provider plugin. Call it from main().
//
// The plugin exits on its own when the host that started it is gone: calls in
// flight have their contexts canceled, then p's Abandon runs if p is an
// Abandoner, then the process exits. See package hostwatch.
func Serve(p Provider) {
	if a, ok := p.(Abandoner); ok {
		hostwatch.OnGone(a.Abandon)
	}
	hostwatch.Start()
	goplugin.Serve(&goplugin.ServeConfig{
		HandshakeConfig: chaos.ProviderHandshake,
		Plugins: map[string]goplugin.Plugin{
			chaos.ProviderDispenseKey: &chaos.EnvironmentPlugin{Impl: NewServer(p)},
		},
		GRPCServer: hostwatch.GRPCServer,
	})
}

// NewServer adapts p to the generated EnvironmentServer. Serve uses it; tests
// and in-process hosts can too.
func NewServer(p Provider) chaos.EnvironmentServer { return &server{p: p} }

type server struct {
	chaos.UnimplementedEnvironmentServer
	p Provider
}

func (s *server) DescribeProvider(ctx context.Context, _ *chaos.Empty) (*chaos.ProviderInfo, error) {
	return s.p.Info(ctx)
}

func (s *server) Provision(req *chaos.ProvisionRequest, stream chaos.Environment_ProvisionServer) error {
	env, err := s.p.Provision(stream.Context(), req, &streamProgress{send: stream.Send})
	if err != nil {
		return grpcErr(err)
	}
	if env == nil {
		return status.Error(codes.Internal, "provider returned no environment")
	}
	return stream.Send(&chaos.ProvisionEvent{Kind: &chaos.ProvisionEvent_Ready{Ready: env}})
}

func (s *server) Attach(ctx context.Context, req *chaos.AttachRequest) (*chaos.EnvironmentDescriptor, error) {
	env, err := s.p.Attach(ctx, req.GetOptions())
	if err != nil {
		return nil, grpcErr(err)
	}
	return env, nil
}

func (s *server) Teardown(req *chaos.TeardownRequest, stream chaos.Environment_TeardownServer) error {
	return grpcErr(s.p.Teardown(stream.Context(), req, &streamProgress{send: stream.Send}))
}

func grpcErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrNotSupported):
		return status.Error(codes.Unimplemented, err.Error())
	case errors.Is(err, context.Canceled):
		return status.Error(codes.Canceled, err.Error())
	case errors.Is(err, context.DeadlineExceeded):
		return status.Error(codes.DeadlineExceeded, err.Error())
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	return status.Error(codes.Unknown, err.Error())
}

type streamProgress struct {
	send func(*chaos.ProvisionEvent) error
}

func (p *streamProgress) Step(text string) {
	//nolint:errcheck // progress is best effort; the call's own result carries failure
	_ = p.send(&chaos.ProvisionEvent{Kind: &chaos.ProvisionEvent_Step{
		Step: &chaos.Step{Text: text, TsUnixNanos: time.Now().UnixNano()},
	}})
}

func (p *streamProgress) Log(component, line string) {
	//nolint:errcheck // progress is best effort; the call's own result carries failure
	_ = p.send(&chaos.ProvisionEvent{Kind: &chaos.ProvisionEvent_Log{
		Log: &chaos.LogLine{Component: component, Line: line, TsUnixNanos: time.Now().UnixNano()},
	}})
}
