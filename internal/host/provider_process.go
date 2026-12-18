// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"time"

	hclog "github.com/hashicorp/go-hclog"
	"github.com/hashicorp/go-plugin/runner"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// providerPipeGrace is how long a dead provider's stdout and stderr stay open
// for what it last wrote. A process the provider started can hold them open
// long after it, and go-plugin waits for their end before it lets go.
const providerPipeGrace = 2 * time.Second

// providerProcess runs a provider for go-plugin as its own runner does, and
// says when the process has exited and how. go-plugin's client cannot: it
// reports the exit only once stdout and stderr have ended too, which a child
// the provider left behind puts off for as long as it lives, and it never
// gives the status.
type providerProcess struct {
	cmd            *exec.Cmd
	stdout, stderr io.ReadCloser
	done           chan struct{} // closed when the process has exited
	err            error         // Wait's answer; read it only after done
	status         string        // likewise
}

func newProviderProcess(cmd *exec.Cmd) (*providerProcess, error) {
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	return &providerProcess{cmd: cmd, stdout: stdout, stderr: stderr, done: make(chan struct{})}, nil
}

// Start starts the provider and the goroutine that waits for it.
func (p *providerProcess) Start(context.Context) error {
	if err := p.cmd.Start(); err != nil {
		return err
	}
	go func() {
		// Process.Wait, not Cmd.Wait: that closes the pipes under go-plugin.
		st, err := p.cmd.Process.Wait()
		switch {
		case err != nil:
			p.err, p.status = err, "exit status unknown: "+err.Error()
		default:
			p.status = st.String()
			if !st.Success() {
				p.err = errors.New(p.status)
			}
		}
		close(p.done)
		time.AfterFunc(providerPipeGrace, func() {
			_ = p.stdout.Close() //nolint:errcheck // the process is gone
			_ = p.stderr.Close() //nolint:errcheck // the process is gone
		})
	}()
	return nil
}

// Wait blocks until the process has exited.
func (p *providerProcess) Wait(context.Context) error {
	<-p.done
	return p.err
}

// Kill kills the process; killing one that has exited is not an error.
func (p *providerProcess) Kill(context.Context) error {
	if p.cmd.Process == nil {
		return nil
	}
	if err := p.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return err
	}
	return nil
}

// Stdout is the process's stdout, which carries go-plugin's handshake.
func (p *providerProcess) Stdout() io.ReadCloser { return p.stdout }

// Stderr is the process's stderr.
func (p *providerProcess) Stderr() io.ReadCloser { return p.stderr }

// Name is the provider's binary.
func (p *providerProcess) Name() string { return p.cmd.Path }

// ID is the process's pid.
func (p *providerProcess) ID() string {
	if p.cmd.Process == nil {
		return ""
	}
	return strconv.Itoa(p.cmd.Process.Pid)
}

// Diagnose says what to check when the provider did not handshake.
func (p *providerProcess) Diagnose(context.Context) string {
	return fmt.Sprintf("is %s a chaos-lab provider, built for this machine? Run it to see what it prints.", p.cmd.Path)
}

// PluginToHost is the identity: the provider runs on this host.
func (p *providerProcess) PluginToHost(network, addr string) (hostNet, hostAddr string, err error) {
	return network, addr, nil
}

// HostToPlugin is the identity: the provider runs on this host.
func (p *providerProcess) HostToPlugin(network, addr string) (pluginNet, pluginAddr string, err error) {
	return network, addr, nil
}

// providerRunner is go-plugin's RunnerFunc for the provider at path; started is
// called with the process go-plugin is about to start.
func providerRunner(
	path string, env []string, started func(*providerProcess),
) func(hclog.Logger, *exec.Cmd, string) (runner.Runner, error) {
	return func(_ hclog.Logger, spec *exec.Cmd, _ string) (runner.Runner, error) {
		cmd := exec.Command(path) //nolint:noctx // go-plugin owns the plugin process's lifetime
		cmd.Env, cmd.Stdin = slices.Concat(spec.Env, env), spec.Stdin
		p, err := newProviderProcess(cmd)
		if err != nil {
			return nil, err
		}
		started(p)
		return p, nil
	}
}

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
