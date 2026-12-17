// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package hostwatch makes a plugin process exit when the chaos-lab host that
// started it is gone.
//
// go-plugin stops a plugin only when its host asks (client.Kill). A host that
// dies without asking (SIGKILL, the OOM killer, a closed terminal) leaves every
// plugin it started running, reparented to init. So each plugin watches: every
// Interval it checks whether its parent process has changed, and once it has,
// it cancels the calls in flight (Call), waits for them to return, runs the
// hooks registered with OnGone, and exits.
//
// The SDKs' serve helpers (scenario.Serve, provider.Serve, extension.Serve)
// call Start for you. A plugin that calls go-plugin's Serve itself calls Start
// first.
package hostwatch

import (
	"context"
	"os"
	"slices"
	"strconv"
	"sync"
	"time"
)

// Interval is how often a plugin checks that its host is still there.
const Interval = 250 * time.Millisecond

// CleanupTimeout bounds the hooks, all of them together, once the host is
// gone: the process exits when it passes whether or not they returned.
const CleanupTimeout = 30 * time.Second

// HostPIDEnv names an extra process to watch, by pid: when it is gone, the host
// is. The chaos-lab-exec-scenario bridge sets it for the child it launches, so
// a child started through a wrapper (`go run`, `dotnet run`), whose parent is
// the wrapper and not the bridge, still sees the bridge go.
const HostPIDEnv = "CHAOSLAB_HOST_PID"

var (
	mu       sync.Mutex
	hooks    []func(context.Context)
	started  bool
	ending   bool
	inflight = &sync.WaitGroup{}
	ctx, cnc = context.WithCancel(context.Background())
)

// Context is canceled the moment the host is found gone, before any hook
// runs.
func Context() context.Context { return ctx }

// Call is how a serve helper starts handling a call: the returned context
// ends with parent or when the host is gone, whichever is first, and done
// must be called when the call returns. Once the host is gone, the hooks run
// only after every call in flight has returned (within CleanupTimeout), so a
// Provision cut short has finished unwinding before a provider tears down.
func Call(parent context.Context) (context.Context, func()) {
	c, cancel := context.WithCancel(parent)
	mu.Lock()
	defer mu.Unlock()
	if ending {
		// Shutdown is already waiting for the calls it knew of.
		cancel()
		return c, func() {}
	}
	wg := inflight
	wg.Add(1)
	stop := context.AfterFunc(ctx, cancel)
	return c, func() {
		stop()
		cancel()
		wg.Done()
	}
}

// OnGone registers f to run once the host is gone, after Context is canceled
// and before the process exits. Hooks run one at a time in the order they were
// registered, all within CleanupTimeout; f gets a context that ends with it.
// A provider tears down what it holds here.
func OnGone(f func(ctx context.Context)) {
	mu.Lock()
	defer mu.Unlock()
	hooks = append(hooks, f)
}

// Start watches the host in the background and, once it is gone, cancels
// Context, runs the hooks and exits the process with status 0. It also watches
// the pid in $CHAOSLAB_HOST_PID when that is set. It does nothing for a
// process that was already an orphan when it started (its parent is init):
// there is no host to watch. Calling it again does nothing.
func Start() {
	mu.Lock()
	defer mu.Unlock()
	if started {
		return
	}
	started = true
	w := newWatcher()
	go func() {
		if w.wait(context.Background(), Interval) {
			shutdown(CleanupTimeout)
			os.Exit(0)
		}
	}()
}

// shutdown cancels Context, waits for the calls in flight and runs the hooks,
// all within timeout.
func shutdown(timeout time.Duration) {
	mu.Lock()
	ending = true
	cnc()
	fs := slices.Clone(hooks)
	wg := inflight
	mu.Unlock()
	hctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		wg.Wait()
		for _, f := range fs {
			f(hctx)
		}
	}()
	select {
	case <-done:
	case <-hctx.Done():
	}
}

// watcher decides whether the host is gone. Its funcs are the OS's; tests
// replace them.
type watcher struct {
	getppid func() int
	alive   func(pid int) bool
	ppid    int // the parent when watching started
	hostPID int // $CHAOSLAB_HOST_PID, or 0
}

func newWatcher() *watcher {
	w := &watcher{getppid: os.Getppid, alive: alive}
	w.ppid = w.getppid()
	if pid, err := strconv.Atoi(os.Getenv(HostPIDEnv)); err == nil && pid > 1 {
		w.hostPID = pid
	}
	return w
}

// gone reports whether the host has gone: the parent changed (this process was
// reparented) or the named host process no longer exists.
func (w *watcher) gone() bool {
	if w.getppid() != w.ppid {
		return true
	}
	return w.hostPID != 0 && !w.alive(w.hostPID)
}

// wait blocks until the host is gone (true) or ctx ends (false). It returns
// false at once when there is nothing to watch: started as an orphan, with no
// host pid named.
func (w *watcher) wait(ctx context.Context, interval time.Duration) bool {
	if w.ppid <= 1 && w.hostPID == 0 {
		return false
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if w.gone() {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-t.C:
		}
	}
}
