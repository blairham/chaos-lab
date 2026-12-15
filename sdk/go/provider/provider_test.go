// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"errors"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

type fake struct {
	env *Environment
	err error
}

func (f *fake) Info(context.Context) (*Info, error) { return &Info{Name: "fake"}, nil }

func (f *fake) Provision(_ context.Context, _ *ProvisionRequest, p Progress) (*Environment, error) {
	p.Step("building")
	return f.env, f.err
}

func (f *fake) Attach(context.Context, map[string]string) (*Environment, error) {
	return nil, ErrNotSupported
}

func (f *fake) Teardown(context.Context, *TeardownRequest, Progress) error { return f.err }

type sendStream struct {
	grpc.ServerStream
	sent []*chaos.ProvisionEvent
}

func (s *sendStream) Context() context.Context { return context.Background() }

func (s *sendStream) Send(ev *chaos.ProvisionEvent) error {
	s.sent = append(s.sent, ev)
	return nil
}

// Progress streams first, and the environment is the stream's last event: the
// host takes the last ready event as the environment.
func TestProvisionStreamsStepsThenReady(t *testing.T) {
	env := &Environment{KubeContext: "kind-x", Namespace: "chaos-1"}
	st := &sendStream{}
	if err := NewServer(&fake{env: env}).Provision(&chaos.ProvisionRequest{RunId: "chaos-1"}, st); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if len(st.sent) != 2 || st.sent[0].GetStep().GetText() != "building" ||
		st.sent[1].GetReady().GetNamespace() != "chaos-1" {
		t.Fatalf("sent = %v", st.sent)
	}
}

// A provider that returns no environment and no error must not read to the
// host as success.
func TestProvisionWithNoEnvironmentIsAnError(t *testing.T) {
	err := NewServer(&fake{}).Provision(&chaos.ProvisionRequest{}, &sendStream{})
	if status.Code(err) != codes.Internal {
		t.Fatalf("err = %v, want Internal", err)
	}
}

func TestNotSupportedIsUnimplemented(t *testing.T) {
	_, err := NewServer(&fake{}).Attach(context.Background(), &chaos.AttachRequest{})
	if status.Code(err) != codes.Unimplemented {
		t.Fatalf("err = %v, want Unimplemented", err)
	}
}

func TestTeardownErrorReachesTheHost(t *testing.T) {
	err := NewServer(&fake{err: errors.New("namespace stuck")}).Teardown(&chaos.TeardownRequest{}, &sendStream{})
	if err == nil || status.Convert(err).Message() != "namespace stuck" {
		t.Fatalf("err = %v", err)
	}
}
