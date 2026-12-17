// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package host

import (
	"context"
	"errors"
	"io"
	"testing"

	"google.golang.org/grpc"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// mortalProvider is a fakeProvider that is a process: die ends it.
type mortalProvider struct {
	gone chan struct{}
	fakeProvider
}

func newMortalProvider() *mortalProvider { return &mortalProvider{gone: make(chan struct{})} }

func (p *mortalProvider) exited() <-chan struct{} { return p.gone }
func (p *mortalProvider) exitStatus() string      { return "exit status 3" }
func (p *mortalProvider) die()                    { close(p.gone) }

// runFunc is a scenario whose stream is whatever run returns for the call's
// context; a nil event ends it.
type runFunc struct {
	run func(ctx context.Context) (*chaos.RunEvent, error)
	fakeScenarioClient
}

func (f *runFunc) Run(
	ctx context.Context, _ *chaos.RunRequest, _ ...grpc.CallOption,
) (grpc.ServerStreamingClient[chaos.RunEvent], error) {
	return &funcStream{ctx: ctx, run: f.run}, nil
}

type funcStream struct {
	grpc.ClientStream
	ctx  context.Context //nolint:containedctx // a stream carries its call's context
	run  func(ctx context.Context) (*chaos.RunEvent, error)
	done bool
}

func (s *funcStream) Recv() (*chaos.RunEvent, error) {
	if s.done {
		return nil, io.EOF
	}
	s.done = true
	return s.run(s.ctx)
}

// A provider that dies during a run ends it as an environment error, whatever
// the scenario made of it, except that a PASS it had already given stands. The
// dead provider is not asked to tear down.
func TestRunWhoseProviderDies(t *testing.T) {
	const died = `environment error: provider "fake" died during the run (exit status 3)`
	cases := map[string]struct {
		run    func(ctx context.Context) (*chaos.RunEvent, error)
		status string
	}{
		"while the scenario waits": {func(ctx context.Context) (*chaos.RunEvent, error) {
			<-ctx.Done() // a run nobody cancels hangs here
			return nil, ctx.Err()
		}, StatusError},
		"and the scenario fails for it": {func(context.Context) (*chaos.RunEvent, error) {
			return verdict(chaos.Status_STATUS_FAIL, ""), nil
		}, StatusError},
		"and the scenario skips for it": {func(context.Context) (*chaos.RunEvent, error) {
			return verdict(chaos.Status_STATUS_SKIP, ""), nil
		}, StatusError},
		"after the scenario passed": {func(context.Context) (*chaos.RunEvent, error) {
			return verdict(chaos.Status_STATUS_PASS, ""), nil
		}, "PASS"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			p := newMortalProvider()
			res, err := Run(context.Background(), loadedWith(&runFunc{run: func(ctx context.Context) (*chaos.RunEvent, error) {
				p.die()
				return tc.run(ctx)
			}}), "S", optsFor(p), nil)
			if res == nil {
				t.Fatalf("no result to record, err %v", err)
			}
			if res.StatusName() != tc.status {
				t.Errorf("status = %s %q, want %s", res.StatusName(), res.Summary, tc.status)
			}
			var de *ProviderDiedError
			if tc.status == StatusError && (!errors.As(err, &de) || res.Summary != died) {
				t.Errorf("summary %q, err %v; want %q in both", res.Summary, err, died)
			}
			if tc.status == "PASS" && err != nil {
				t.Errorf("err = %v after a PASS", err)
			}
			if p.teardowns != 0 {
				t.Errorf("asked a dead provider to tear down %d times", p.teardowns)
			}
		})
	}
}

// An interrupted run whose provider goes down with it was interrupted: the
// provider did not cause it.
func TestInterruptedRunDoesNotBlameTheProvider(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := newMortalProvider()
	res, err := Run(ctx, loadedWith(&runFunc{run: func(ctx context.Context) (*chaos.RunEvent, error) {
		cancel()
		<-ctx.Done()
		p.die()
		return nil, ctx.Err()
	}}), "S", optsFor(p), nil)
	if !errors.Is(err, context.Canceled) || res == nil || res.EnvironmentError {
		t.Fatalf("res = %+v, err = %v; want the interrupt", res, err)
	}
}

// A provider that dies in its own teardown does not change the run's verdict.
func TestProviderThatDiesInTeardownKeepsTheVerdict(t *testing.T) {
	p := &diesInTeardown{newMortalProvider()}
	res, err := Run(context.Background(), loadedWith(&runFunc{run: func(context.Context) (*chaos.RunEvent, error) {
		return verdict(chaos.Status_STATUS_FAIL, ""), nil
	}}), "S", optsFor(p), nil)
	if err != nil || res.StatusName() != "FAIL" || p.teardowns != 1 {
		t.Fatalf("res = %+v, err = %v, teardowns = %d; want the scenario's FAIL and one teardown", res, err, p.teardowns)
	}
}

type diesInTeardown struct{ *mortalProvider }

func (p *diesInTeardown) Teardown(ctx context.Context, req *chaos.TeardownRequest, sink Sink) error {
	p.die()
	return p.mortalProvider.Teardown(ctx, req, sink)
}
