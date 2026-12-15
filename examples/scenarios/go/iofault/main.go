// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Command iofault-scenario makes every file operation on a store's data
// volume fail (Chaos Mesh IOChaos, EIO) and asserts writes through the
// component in front of it fail while reads go on, then succeed again once
// reverted. Needs the chaos-mesh capability.
//
//	chaos-lab run -s DiskFaultRecovery --set component=api --set store=redis \
//	  --set volume=/data --set write-path=/write ...
package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/blairham/chaos-lab/sdk/go/scenario"
)

type ioFault struct{}

func (ioFault) Name() string { return "DiskFaultRecovery" }

func (ioFault) Description() string {
	return "Fail a store's disk I/O; assert writes through a component fail, then recover once reverted."
}

func (ioFault) Required() []scenario.Capability {
	return []scenario.Capability{scenario.ChaosMesh}
}

const eio = 5

func (ioFault) Run(ctx context.Context, t *scenario.Target) scenario.Verdict {
	comp, store, volume := t.Param("component"), t.Param("store"), t.Param("volume")
	writePath := t.ParamOr("write-path", "/write")
	if comp == "" || store == "" || volume == "" {
		return t.Fail("--set component=, store= and volume= are required")
	}
	var lastWrite string
	write := func() int {
		r, err := t.HTTPRequest(ctx, comp, "POST", writePath, nil, nil)
		if err != nil {
			lastWrite = err.Error()
			return 0
		}
		lastWrite = strings.TrimSpace(string(r.Body))
		return r.Code
	}
	if c := write(); c != 200 {
		return t.Fail("a write before the fault answered %d", c)
	}
	h, err := t.IOFault(ctx, store, volume, "", eio, 100, "5m")
	if status.Code(err) == codes.FailedPrecondition {
		return t.Skip("%s", status.Convert(err).Message())
	}
	if err != nil {
		return t.Fail("io fault: %v", err)
	}
	//nolint:errcheck // a safety net; the run reverts explicitly
	defer func() { _ = h.Revert(context.WithoutCancel(ctx)) }()
	if ok, err := h.WaitInjected(ctx); err != nil || !ok {
		return t.Fail("the io fault was not injected: %v", err)
	}
	t.Step("failing every file operation on %s:%s", store, volume)
	if !poll(ctx, 30*time.Second, func() bool { return write() != 200 }) {
		return t.Fail("writes still succeeded with %s's disk failing: the fault had no effect", store)
	}
	t.Step("writes refused while the disk fails: %s", lastWrite)
	if why := notReady(ctx, t, comp); why != "" {
		return t.Fail("readiness during a disk fault on writes only: %s", why)
	}
	t.Step("reads unaffected: ready 200")
	if err := h.Revert(ctx); err != nil {
		return t.Fail("revert: %v", err)
	}
	t.Step("io fault reverted")
	if !poll(ctx, time.Minute, func() bool { return write() == 200 }) {
		return t.Fail("writes did not recover after the fault was reverted")
	}
	t.Step("writes accepted again")
	return t.Pass("writes failed while %s's disk failed, and recovered", store)
}

// notReady is why comp is not ready, with its ready path's reply; empty when
// it is.
func notReady(ctx context.Context, t *scenario.Target, comp string) string {
	c, err := t.HTTPReady(ctx, comp)
	if err == nil && c == 200 {
		return ""
	}
	why := fmt.Sprintf("answered %d", c)
	if err != nil {
		why = err.Error()
	}
	if r, rerr := t.HTTPRequest(ctx, comp, "GET", t.ParamOr("ready-path", "/ready"), nil, nil); rerr == nil {
		why += ": " + strings.TrimSpace(string(r.Body))
	}
	return why
}

func poll(ctx context.Context, timeout time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(500 * time.Millisecond):
		}
	}
	return false
}

func main() { scenario.Serve(ioFault{}) }
