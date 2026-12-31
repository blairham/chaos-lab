// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package host

// Environment providers: where a run's environment comes from. The CLI gives
// the runner one: the cluster-providers runtime over a backends.yaml backend
// (internal/environment), or StaticProvider for an environment described on
// the command line. Both run in this process; nothing here launches a
// provider plugin any more.

import (
	"context"
	"errors"
	"slices"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// ProviderInfo says what a provider can do.
type ProviderInfo struct {
	Name    string
	Version string
	// Capabilities its environments can add, beyond what the Target
	// implements on any cluster. The runner gates on them BEFORE
	// provisioning, so a scenario no environment of this provider could
	// satisfy stands nothing up.
	Capabilities []string
	CanProvision bool
	CanAttach    bool
}

// ProvisionRequest is what Provision stands up.
type ProvisionRequest struct {
	// Stack is the environment the scenario declared, or nil.
	Stack *chaos.Stack
	// RunID is unique per run: a provider names what it creates after it.
	RunID string
	// WorkDir is the run's working directory, absolute.
	WorkDir string
	// EnvironmentFiles are the scenario's stack files, absolute. When set,
	// they say what to stand up and Stack only overlays them.
	EnvironmentFiles []string
	// Required are the capability names the scenario requires, so a provider
	// can prepare for them before it provisions (install an operator a fault
	// needs, say). Ignoring it is fine.
	Required []string
}

// ErrSkip makes the run a SKIP rather than an error when it is wrapped in an
// error Provision or Attach returns: the environment cannot serve this scenario, and
// nothing about the scenario failed. A *SkipError carries the reason the SKIP
// reports; a bare ErrSkip reports the error's own text.
var ErrSkip = errors.New("skip")

// SkipError is a provider's SKIP with its reason.
type SkipError struct{ Reason string }

func (e *SkipError) Error() string { return e.Reason }

// Is makes errors.Is(err, ErrSkip) true for a *SkipError too.
func (e *SkipError) Is(target error) bool { return target == ErrSkip }

// skipReason is the SKIP reason a provider's error carries, if it is one.
func skipReason(err error) (string, bool) {
	if err == nil || !errors.Is(err, ErrSkip) {
		return "", false
	}
	var se *SkipError
	if errors.As(err, &se) {
		return se.Reason, true
	}
	return err.Error(), true
}

// Provider is the runner's view of where an environment comes from.
type Provider interface {
	Info(ctx context.Context) (*ProviderInfo, error)
	// Provision stands the environment up, streaming progress to sink, and
	// describes it.
	Provision(ctx context.Context, req *ProvisionRequest, sink Sink) (*chaos.EnvironmentDescriptor, error)
	// Attach describes an environment that already exists. Nothing is
	// created, and Teardown is never called after it.
	Attach(ctx context.Context) (*chaos.EnvironmentDescriptor, error)
	// Teardown removes what Provision created for runID. The runner calls
	// it after every Provision, failed and interrupted ones included, so it
	// must be safe after a partial or zero provision, and must never remove
	// what the run did not create.
	Teardown(ctx context.Context, runID string, sink Sink) error
}

// StaticProvider describes an environment someone else stood up, from a
// descriptor the caller built (command-line flags). It cannot provision.
type StaticProvider struct {
	Env *chaos.EnvironmentDescriptor
	// Detected are the capabilities the Target looks for itself. Nobody
	// promised them here, and attaching stands nothing up, so they pass the
	// first gate and the Target's answer decides at the second.
	Detected []string
}

// Info names the attach provider, with the descriptor's capabilities and those
// the Target will look for.
func (s StaticProvider) Info(context.Context) (*ProviderInfo, error) {
	return &ProviderInfo{
		Name: "attach", CanAttach: true, Capabilities: slices.Concat(s.Env.GetCapabilityNames(), s.Detected),
	}, nil
}

// Provision refuses: attach only connects to what is already running.
func (s StaticProvider) Provision(context.Context, *ProvisionRequest, Sink) (*chaos.EnvironmentDescriptor, error) {
	return nil, errors.New("the attach provider cannot provision")
}

// Attach returns the descriptor it was built with.
func (s StaticProvider) Attach(context.Context) (*chaos.EnvironmentDescriptor, error) {
	return s.Env, nil
}

// Teardown does nothing: attach never owns the environment.
func (s StaticProvider) Teardown(context.Context, string, Sink) error { return nil }
