// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package hostwatch

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// reset puts the package's state back as a fresh process has it.
func reset(t *testing.T) {
	t.Helper()
	mu.Lock()
	defer mu.Unlock()
	hooks, ending, inflight = nil, false, &sync.WaitGroup{}
	ctx, cnc = context.WithCancel(context.Background())
}

func fakeWatcher(ppid, hostPID int) (w *watcher, parent *atomic.Int64, hostAlive *atomic.Bool) {
	parent, hostAlive = &atomic.Int64{}, &atomic.Bool{}
	parent.Store(int64(ppid))
	hostAlive.Store(true)
	w = &watcher{
		getppid: func() int { return int(parent.Load()) },
		alive:   func(int) bool { return hostAlive.Load() },
		hostPID: hostPID,
	}
	w.ppid = w.getppid()
	return w, parent, hostAlive
}

func TestWaitSeesTheParentChange(t *testing.T) {
	w, parent, _ := fakeWatcher(4242, 0)
	got := make(chan bool, 1)
	go func() { got <- w.wait(t.Context(), time.Millisecond) }()
	parent.Store(1) // reparented to init
	if !<-got {
		t.Fatal("wait returned false after the parent changed")
	}
}

func TestWaitSeesTheHostPIDGo(t *testing.T) {
	w, _, hostAlive := fakeWatcher(4242, 777)
	got := make(chan bool, 1)
	go func() { got <- w.wait(t.Context(), time.Millisecond) }()
	hostAlive.Store(false)
	if !<-got {
		t.Fatal("wait returned false after the host pid went")
	}
}

func TestWaitIsNotFooledWhileTheHostLives(t *testing.T) {
	w, _, _ := fakeWatcher(4242, 777)
	if w.gone() {
		t.Fatal("gone with the same parent and the host alive")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if w.wait(ctx, time.Millisecond) {
		t.Fatal("wait reported the host gone when only its context ended")
	}
}

func TestWaitHasNothingToWatchForAnOrphan(t *testing.T) {
	w, _, _ := fakeWatcher(1, 0)
	// No cancel: an orphan returns at once or this test hangs.
	if w.wait(t.Context(), time.Millisecond) {
		t.Fatal("an orphan with no host pid reported its host gone")
	}
}

// Calls in flight are canceled, and the hooks run once they have returned.
func TestShutdownCancelsCallsThenRunsHooks(t *testing.T) {
	reset(t)
	var returned atomic.Bool
	callCtx, done := Call(t.Context())
	go func() {
		<-callCtx.Done()
		returned.Store(true)
		done()
	}()
	var order []string
	OnGone(func(context.Context) {
		if !returned.Load() {
			t.Error("a hook ran before the call in flight returned")
		}
		order = append(order, "first")
	})
	OnGone(func(context.Context) { order = append(order, "second") })
	shutdown(time.Minute)
	if len(order) != 2 || order[0] != "first" || order[1] != "second" {
		t.Fatalf("hooks ran as %v, want [first second]", order)
	}
	if Context().Err() == nil {
		t.Error("Context was not canceled")
	}
}

// A call that never returns holds the hooks back; shutdown still ends at its
// timeout. Without the wait for calls in flight, the hook runs at once.
func TestShutdownHooksWaitForCallsInFlight(t *testing.T) {
	reset(t)
	_, done := Call(t.Context()) // never returns before shutdown
	t.Cleanup(done)
	var ran atomic.Bool
	OnGone(func(context.Context) { ran.Store(true) })
	shutdown(50 * time.Millisecond)
	if ran.Load() {
		t.Fatal("a hook ran while a call was still in flight")
	}
}

func TestCallAfterShutdownIsCanceled(t *testing.T) {
	reset(t)
	shutdown(time.Minute)
	c, done := Call(t.Context())
	defer done()
	if c.Err() == nil {
		t.Fatal("a call started after the host went was not canceled")
	}
}
