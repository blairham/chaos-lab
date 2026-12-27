// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package host

import (
	"context"
	"errors"
	"fmt"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// A provider is launched by plugin-registry's shared host (launch.go), which
// says when its process exits and how, before go-plugin notices: a child the
// provider left behind can hold its output open for as long as it lives.

// processProvider is a Provider that is a process, which can die under a run.
type processProvider interface {
	// exited is closed once the process has exited.
	exited() <-chan struct{}
	// exitStatus says how it exited ("signal: killed"), once exited is closed.
	exitStatus() string
}

// ProviderDiedError is a run lost because its provider's process exited during
// it: what it stood up can no longer be relied on, whatever the scenario saw.
type ProviderDiedError struct {
	Provider string
	Status   string // how it exited: "exit status 3", "signal: killed"
}

func (e *ProviderDiedError) Error() string {
	return fmt.Sprintf("environment error: provider %q died during the run (%s)", e.Provider, e.Status)
}

// providerWatch cancels a run as soon as its provider's process exits.
type providerWatch struct {
	p    processProvider // nil when the provider is not a process
	name string
}

func newProviderWatch(p Provider, name string) providerWatch {
	pp, _ := p.(processProvider) //nolint:errcheck // not a process: nothing to watch
	return providerWatch{p: pp, name: name}
}

// watch returns a context canceled, with a ProviderDiedError as its cause, when
// the provider exits. stop ends the watch.
func (w providerWatch) watch(ctx context.Context) (wctx context.Context, stop func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	if w.p != nil {
		go func() {
			select {
			case <-w.p.exited():
				cancel(w.died())
			case <-ctx.Done():
			}
		}()
	}
	return ctx, func() { cancel(nil) }
}

// died is the ProviderDiedError when the provider has exited, else nil.
func (w providerWatch) died() error {
	if w.p == nil {
		return nil
	}
	select {
	case <-w.p.exited():
		return &ProviderDiedError{Provider: w.name, Status: w.p.exitStatus()}
	default:
		return nil
	}
}

// blame replaces the outcome of a run whose provider died during it with an
// environment error. A PASS stands: the scenario had its answer. Any other
// verdict does not, a SKIP included: an environment that is going away fails
// scenarios and looks as if it lacked capabilities. Nor is a run that was
// canceled first (an interrupt) the provider's doing. ctx is watch's.
func (w providerWatch) blame(ctx context.Context, scenario string, res *RunResult, err error) (*RunResult, error) {
	died := w.died()
	if died == nil || (err == nil && res != nil && res.Status == chaos.Status_STATUS_PASS) {
		return res, err
	}
	var cause *ProviderDiedError
	if ctx.Err() != nil && !errors.As(context.Cause(ctx), &cause) {
		return res, err
	}
	out := &RunResult{
		Scenario: scenario, Status: chaos.Status_STATUS_FAIL, EnvironmentError: true, Summary: died.Error(),
	}
	if res != nil {
		out.Steps = res.Steps
	}
	return out, died
}
