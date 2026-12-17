// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Command dependencyoutage-scenario cuts a component off from a dependency it
// can live without, and asserts it stays ready, reports the gap as a null
// field of one of its JSON answers, never restarts, and fills the field again
// once the partition is reverted. Each answer is timed, and so is the optional
// `page` (say /), since a component that waits out its own connection timeout
// on every request is ready but slow. Needs the chaos-mesh capability.
//
//	chaos-lab run -s DependencyOutageDegrades --set component=web --set dependency=mysql \
//	  --set path=/api/status --set field=players [--set page=/] ...
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/blairham/chaos-lab/sdk/go/scenario"
)

const (
	checks   = 5
	interval = 3 * time.Second
	recovery = time.Minute
)

type dependencyOutage struct{}

func (dependencyOutage) Name() string { return "DependencyOutageDegrades" }

func (dependencyOutage) Description() string {
	return "Cut a component off from a dependency; assert it stays ready with one field null, then recovers."
}

func (dependencyOutage) Required() []scenario.Capability {
	return []scenario.Capability{scenario.ChaosMesh}
}

// get times one GET of the component's path, which must answer 200.
func get(ctx context.Context, t *scenario.Target, comp, path string) (string, time.Duration, error) {
	start := time.Now()
	r, err := t.HTTPRequest(ctx, comp, "GET", path, nil, nil)
	took := time.Since(start).Round(time.Millisecond)
	if err != nil {
		return "", took, err
	}
	if r.Code != 200 {
		return "", took, fmt.Errorf("%s answered %d", path, r.Code)
	}
	return string(r.Body), took, nil
}

// field reads one top-level field of the component's JSON answer at path.
func field(ctx context.Context, t *scenario.Target, comp, path, name string) (any, time.Duration, error) {
	body, took, err := get(ctx, t, comp, path)
	if err != nil {
		return nil, took, err
	}
	var m map[string]any
	if err = json.Unmarshal([]byte(body), &m); err != nil {
		return nil, took, fmt.Errorf("%s: %w", path, err)
	}
	v, ok := m[name]
	if !ok {
		return nil, took, fmt.Errorf("%s has no %q: %s", path, name, body)
	}
	return v, took, nil
}

// pageTime times the optional page; "" when there is none.
func pageTime(ctx context.Context, t *scenario.Target, comp, page string) (string, error) {
	if page == "" {
		return "", nil
	}
	_, took, err := get(ctx, t, comp, page)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(", %s in %s", page, took), nil
}

func sleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// probe is what the scenario reads from the component.
type probe struct {
	t                      *scenario.Target
	comp, path, name, page string
}

// during checks the component while it is cut off from dep.
func (p probe) during(ctx context.Context, dep string) error {
	for i := range checks {
		v, took, err := field(ctx, p.t, p.comp, p.path, p.name)
		if err != nil {
			return fmt.Errorf("during the outage: %w", err)
		}
		if v != nil {
			return fmt.Errorf("%s is still %v while cut off from %s: the partition had no effect", p.name, v, dep)
		}
		code, err := p.t.HTTPReady(ctx, p.comp)
		if err != nil || code != 200 {
			return fmt.Errorf("%s went not ready while cut off from %s: %d %w", p.comp, dep, code, err)
		}
		extra, err := pageTime(ctx, p.t, p.comp, p.page)
		if err != nil {
			return fmt.Errorf("during the outage: %w", err)
		}
		p.t.Step("outage check %d: ready 200, %s=null in %s%s", i+1, p.name, took, extra)
		if !sleep(ctx, interval) {
			return ctx.Err()
		}
	}
	return nil
}

// back waits for the field to return after the revert.
func (p probe) back(ctx context.Context) error {
	start := time.Now()
	for {
		v, _, err := field(ctx, p.t, p.comp, p.path, p.name)
		if v != nil {
			p.t.Step("after: %s=%v, %s after the revert", p.name, v, time.Since(start).Round(time.Millisecond))
			return nil
		}
		if time.Since(start) > recovery || !sleep(ctx, 200*time.Millisecond) {
			return fmt.Errorf("%s was not back %s after the revert: %w", p.name, recovery, err)
		}
	}
}

// baseline checks the component before the outage and returns its pods.
func (p probe) baseline(ctx context.Context) ([]scenario.PodStatus, error) {
	if !p.t.WaitForReady(ctx, p.comp, 200, time.Minute) {
		return nil, fmt.Errorf("%s was not ready before the outage", p.comp)
	}
	v, took, err := field(ctx, p.t, p.comp, p.path, p.name)
	if err != nil || v == nil {
		return nil, fmt.Errorf("%s before the outage: %v (%w)", p.name, v, err)
	}
	extra, err := pageTime(ctx, p.t, p.comp, p.page)
	if err != nil {
		return nil, fmt.Errorf("before the outage: %w", err)
	}
	p.t.Step("before: %s=%v in %s%s", p.name, v, took, extra)
	pods, err := p.t.PodStatuses(ctx, p.comp)
	if err != nil {
		return nil, fmt.Errorf("list %s pods: %w", p.comp, err)
	}
	return pods, nil
}

// recovered waits for the field to return, then checks no pod restarted.
func (p probe) recovered(ctx context.Context, before []scenario.PodStatus) error {
	if err := p.back(ctx); err != nil {
		return err
	}
	after, err := p.t.PodStatuses(ctx, p.comp)
	if err != nil {
		return fmt.Errorf("list %s pods after the outage: %w", p.comp, err)
	}
	return unrestarted(before, after)
}

// unrestarted fails when any pod of before restarted or went away.
func unrestarted(before, after []scenario.PodStatus) error {
	restarts := map[string]int32{}
	for _, p := range after {
		restarts[p.UID] = p.Restarts
	}
	for _, b := range before {
		if n, ok := restarts[b.UID]; !ok || n != b.Restarts {
			return fmt.Errorf("pod %s was restarted or replaced during the outage", b.Name)
		}
	}
	return nil
}

func (dependencyOutage) Run(ctx context.Context, t *scenario.Target) scenario.Verdict {
	p := probe{t: t, comp: t.Param("component"), path: t.Param("path"), name: t.Param("field"), page: t.Param("page")}
	dep := t.Param("dependency")
	if p.comp == "" || dep == "" || p.path == "" || p.name == "" {
		return t.Fail("--set component, dependency, path and field are required")
	}
	before, err := p.baseline(ctx)
	if err != nil {
		return t.Fail("%v", err)
	}

	h, err := t.NetworkPartitionFrom(ctx, p.comp, dep, "to", "5m")
	if err != nil {
		return t.Fail("partition: %v", err)
	}
	//nolint:errcheck // a safety net; the run reverts explicitly
	defer func() { _ = h.Revert(context.WithoutCancel(ctx)) }()
	if ok, werr := h.WaitInjected(ctx); werr != nil || !ok {
		return t.Fail("the partition was not injected: %v", werr)
	}
	t.Step("cut %s off from %s", p.comp, dep)
	if err = p.during(ctx, dep); err != nil {
		return t.Fail("%v", err)
	}
	if err = h.Revert(ctx); err != nil {
		return t.Fail("revert: %v", err)
	}
	if err = p.recovered(ctx, before); err != nil {
		return t.Fail("%v", err)
	}
	return t.Pass("%s stayed ready without %s, said so, and recovered", p.comp, dep)
}

func main() { scenario.Serve(dependencyOutage{}) }
