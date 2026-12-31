// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package dockertarget

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/blairham/chaos-lab/internal/dockerapi"
	"github.com/blairham/chaos-lab/pkg/chaos"
)

func info(t *testing.T, tg *Target) *chaos.TargetInfo {
	t.Helper()
	ti, err := tg.Info(context.Background(), &chaos.Empty{})
	if err != nil {
		t.Fatal(err)
	}
	return ti
}

func code(t *testing.T, err error, want codes.Code) {
	t.Helper()
	if status.Code(err) != want {
		t.Fatalf("err = %v, want %s", err, want)
	}
}

// With its helpers working, the Target offers every fault, and says why
// it offers none of what it never implements.
func TestInfoOffersWhatTheHelpersFound(t *testing.T) {
	ti := info(t, target(t, web(t), descriptor(false), nil))
	for _, c := range append(append([]string(nil), BuiltinCaps...), DetectedCaps...) {
		if !slices.Contains(ti.GetCapabilityNames(), c) {
			t.Errorf("%s not offered (unavailable: %q)", c, ti.GetUnavailable()[c])
		}
	}
	for c := range notOnDocker {
		if slices.Contains(ti.GetCapabilityNames(), c) || ti.GetUnavailable()[c] == "" {
			t.Errorf("%s: offered or unexplained", c)
		}
	}
}

// Privileged helpers turned off: none runs, the helper-based capabilities
// are explained with the reason, and pause is still offered.
func TestHelpersOff(t *testing.T) {
	f := web(t)
	tg := target(t, f, descriptor(true), nil)
	ti := info(t, tg)
	for _, c := range HelperCaps {
		if slices.Contains(ti.GetCapabilityNames(), c) || ti.GetUnavailable()[c] != HelpersDisabled {
			t.Errorf("%s: offered %v, reason %q", c, slices.Contains(ti.GetCapabilityNames(), c), ti.GetUnavailable()[c])
		}
	}
	if !slices.Contains(ti.GetCapabilityNames(), chaos.CapPause) {
		t.Error("pause not offered")
	}
	for _, kind := range []string{chaos.CapCPUStress, chaos.CapNetworkPartition} {
		_, err := tg.InjectFault(context.Background(), &chaos.FaultReq{Kind: kind, Component: "web", TargetComponent: "db"})
		code(t, err, codes.FailedPrecondition)
		if !strings.Contains(err.Error(), HelpersDisabled) {
			t.Errorf("%s refused without the reason: %v", kind, err)
		}
	}
	h, err := tg.InjectFault(context.Background(), &chaos.FaultReq{Kind: chaos.CapPause, Component: "web"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tg.RevertFault(context.Background(), h); err != nil {
		t.Fatal(err)
	}
	if got := f.called("run"); len(got) != 0 {
		t.Errorf("helpers ran with helpers off: %v", got)
	}
}

// Without helpers, HardKill replaces the containers through the engine,
// and refuses when there is no engine to.
func TestHardKillWithoutHelpersReplaces(t *testing.T) {
	f := web(t)
	svcs := &fakeServices{f: f}
	tg := target(t, f, descriptor(true), svcs)
	if _, err := tg.HardKill(context.Background(), &chaos.Component{Component: "web"}); err != nil {
		t.Fatal(err)
	}
	if got := f.called("remove web-"); len(got) != 2 {
		t.Errorf("removed %v, want both web containers", got)
	}
	if !slices.Equal(svcs.calls, []string{"scale web 2"}) {
		t.Errorf("engine calls %v, want scale web 2", svcs.calls)
	}
	_, err := target(t, web(t), descriptor(true), nil).HardKill(context.Background(), &chaos.Component{Component: "web"})
	code(t, err, codes.FailedPrecondition)
}

// HardKill in place SIGKILLs the containers' processes from a helper and
// returns once the daemon restarted them; a container no restart policy
// would bring back is refused before anything is killed.
func TestHardKillInPlace(t *testing.T) {
	f := web(t)
	tg := target(t, f, descriptor(false), nil)
	if _, err := tg.HardKill(context.Background(), &chaos.Component{Component: "web"}); err != nil {
		t.Fatal(err)
	}
	kills := f.specs("kill -KILL")
	if len(kills) != 1 || !slices.Equal(kills[0].Cmd, []string{"kill", "-KILL", "101", "102"}) {
		t.Fatalf("kill helpers %+v", kills)
	}
	if k := kills[0]; !k.Privileged || k.PidMode != "host" || k.Image != HelperImage {
		t.Errorf("the kill helper is not a privileged host-pid helper: %+v", k)
	}
	if f.containers["web-1"].RestartCount != 1 || f.containers["db-1"].RestartCount != 0 {
		t.Error("the wrong containers were killed")
	}
	if len(f.helpers) != 0 {
		t.Errorf("helpers left behind: %v", f.helpers)
	}

	f = web(t)
	f.containers["web-2"].HostConfig.RestartPolicy.Name = "no"
	_, err := target(t, f, descriptor(false), nil).HardKill(context.Background(), &chaos.Component{Component: "web"})
	code(t, err, codes.FailedPrecondition)
	if len(f.specs("kill")) != 0 {
		t.Error("a kill ran though one container would stay dead")
	}
}

// A host without tc loses the network faults with the reason; one where
// the helper cannot run loses every helper capability.
func TestProbeDecidesTheHelperCapabilities(t *testing.T) {
	f := web(t)
	f.helper = func(*fakeAPI, dockerapi.HelperSpec) (int, string) { return 0, "tc=missing\ncgroup2=ok" }
	ti := info(t, target(t, f, descriptor(false), nil))
	for _, c := range []string{chaos.CapNetworkPartition, chaos.CapNetworkDelay} {
		if !strings.Contains(ti.GetUnavailable()[c], "tc") {
			t.Errorf("%s: reason %q", c, ti.GetUnavailable()[c])
		}
	}
	if !slices.Contains(ti.GetCapabilityNames(), chaos.CapCPUStress) {
		t.Error("cpu-stress lost with tc")
	}

	f = web(t)
	f.runErr = errBoom
	ti = info(t, target(t, f, descriptor(false), nil))
	for _, c := range HelperCaps {
		if !strings.Contains(ti.GetUnavailable()[c], "boom") {
			t.Errorf("%s: reason %q", c, ti.GetUnavailable()[c])
		}
	}
}

// A partition between two components blocks the other's addresses in each
// side's network namespace, and its revert clears them.
func TestPartitionBothWays(t *testing.T) {
	f := web(t)
	tg := target(t, f, descriptor(false), nil)
	h, err := tg.InjectFault(context.Background(), &chaos.FaultReq{
		Kind: chaos.CapNetworkPartition, Component: "web", TargetComponent: "db",
	})
	if err != nil {
		t.Fatal(err)
	}
	blocks := f.specs("netem loss 100%")
	if len(blocks) != 3 {
		t.Fatalf("%d partition helpers, want one per container on both sides", len(blocks))
	}
	var webSide, dbSide int
	for _, b := range blocks {
		cmd := strings.Join(b.Cmd, " ")
		switch {
		case strings.Contains(cmd, "-t 201 -n") && strings.Contains(cmd, "172.18.0.2/32") && strings.Contains(cmd, "172.18.0.3/32"):
			dbSide++
		case strings.Contains(cmd, "172.18.0.9/32") && !strings.Contains(cmd, "-t 201 -n"):
			webSide++
		}
	}
	if webSide != 2 || dbSide != 1 {
		t.Errorf("web side %d, db side %d: %v", webSide, dbSide, blocks)
	}
	if _, err = tg.RevertFault(context.Background(), h); err != nil {
		t.Fatal(err)
	}
	if got := len(f.specs("qdisc del")); got != 3 {
		t.Errorf("%d clears, want 3", got)
	}
	_, err = tg.RevertFault(context.Background(), h)
	code(t, err, codes.InvalidArgument)
}

// A one-way partition touches only the side that sends.
func TestPartitionOneWay(t *testing.T) {
	f := web(t)
	if _, err := target(t, f, descriptor(false), nil).InjectFault(context.Background(), &chaos.FaultReq{
		Kind: chaos.CapNetworkPartition, Component: "web", TargetComponent: "db", Direction: "from",
	}); err != nil {
		t.Fatal(err)
	}
	blocks := f.specs("netem loss 100%")
	if len(blocks) != 1 || !strings.Contains(strings.Join(blocks[0].Cmd, " "), "-t 201 -n") {
		t.Errorf("from: %v, want only db's", blocks)
	}
}

func TestDelay(t *testing.T) {
	f := web(t)
	tg := target(t, f, descriptor(false), nil)
	if _, err := tg.InjectFault(context.Background(), &chaos.FaultReq{
		Kind: chaos.CapNetworkDelay, Component: "db", Latency: "400ms",
	}); err != nil {
		t.Fatal(err)
	}
	if got := f.specs("netem delay 400ms"); len(got) != 1 {
		t.Errorf("delay helpers %v", got)
	}
	_, err := tg.InjectFault(context.Background(), &chaos.FaultReq{Kind: chaos.CapNetworkDelay, Component: "db"})
	code(t, err, codes.InvalidArgument)
}

// A stressor joins the container's cgroup and stays until reverted.
func TestStress(t *testing.T) {
	f := web(t)
	tg := target(t, f, descriptor(false), nil)
	h, err := tg.InjectFault(context.Background(), &chaos.FaultReq{
		Kind: chaos.CapCPUStress, Component: "db", Workers: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	s := f.specs("kill -0 $I")
	if len(s) != 1 || !strings.Contains(strings.Join(s[0].Cmd, " "), "T=201;") ||
		!strings.Contains(strings.Join(s[0].Cmd, " "), "seq 2") || s[0].CgroupNS != "host" {
		t.Fatalf("stress helper %+v", s)
	}
	stressorDiesWithItsHelper(t, strings.Join(s[0].Cmd, " "))
	if _, err := tg.RevertFault(context.Background(), h); err != nil {
		t.Fatal(err)
	}
	if len(f.helpers) != 0 {
		t.Error("the stressor is still there after the revert")
	}

	if _, err := tg.InjectFault(context.Background(), &chaos.FaultReq{
		Kind: chaos.CapMemoryStress, Component: "db", Size: "64MB",
	}); err != nil {
		t.Fatal(err)
	}
	m := f.specs("dd if=/dev/zero")
	if len(m) != 1 || m[0].Tmpfs["/stress"] != "size=65m" || !strings.Contains(strings.Join(m[0].Cmd, " "), "count=64") {
		t.Errorf("memory helper %+v", m)
	}
	stressorDiesWithItsHelper(t, strings.Join(m[0].Cmd, " "))

	for _, req := range []*chaos.FaultReq{
		{Kind: chaos.CapCPUStress, Component: "db", Load: 50},
		{Kind: chaos.CapMemoryStress, Component: "db", Size: "lots"},
		{Kind: "melt", Component: "db"},
		{Kind: chaos.CapPause},
		{Kind: chaos.CapPause, Component: "db", Duration: "soon"},
	} {
		_, err := tg.InjectFault(context.Background(), req)
		code(t, err, codes.InvalidArgument)
	}
}

// stressorDiesWithItsHelper checks a stress script keeps the helper's own
// shell out of the target's cgroup, moving only its workers there, and is
// bounded by the target's life and a deadline. A shell that moves itself
// leaves its container's cgroup empty, so removing the helper cannot stop
// it, and the stressor outlives every revert.
func stressorDiesWithItsHelper(t *testing.T, script string) {
	t.Helper()
	if strings.Contains(script, `echo $$ >`) || !strings.Contains(script, `echo $! > "$procs"`) {
		t.Errorf("the helper's own shell joins the target's cgroup:\n%s", script)
	}
	for _, want := range []string{`while kill -0 $T`, `-lt "$END"`} {
		if !strings.Contains(script, want) {
			t.Errorf("the stressor is not bounded (%s missing):\n%s", want, script)
		}
	}
}

// A stressor that exits before it is ready fails the inject and is removed.
func TestStressThatExitsFails(t *testing.T) {
	f := web(t)
	tg := target(t, f, descriptor(false), nil)
	f.helper = func(*fakeAPI, dockerapi.HelperSpec) (int, string) { return 3, "no cgroup" }
	_, err := tg.InjectFault(context.Background(), &chaos.FaultReq{Kind: chaos.CapCPUStress, Component: "db"})
	if err == nil || !strings.Contains(err.Error(), "no cgroup") {
		t.Fatalf("err = %v, want the helper's output", err)
	}
	if len(f.helpers) != 0 {
		t.Error("the failed stressor was left behind")
	}
}

// Pause freezes through the Engine API: Exec then fails, and works again
// after the revert.
func TestPause(t *testing.T) {
	f := web(t)
	tg := target(t, f, descriptor(false), nil)
	h, err := tg.InjectFault(context.Background(), &chaos.FaultReq{Kind: chaos.CapPause, Component: "db"})
	if err != nil {
		t.Fatal(err)
	}
	if !f.containers["db-1"].State.Paused || f.containers["web-1"].State.Paused {
		t.Fatal("the wrong containers are paused")
	}
	if _, err := tg.RevertFault(context.Background(), h); err != nil {
		t.Fatal(err)
	}
	if f.containers["db-1"].State.Paused {
		t.Error("still paused after the revert")
	}
}

// ListPods names a component's own containers in compose's order, not its
// init steps, with their restarts and readiness.
func TestListPods(t *testing.T) {
	f := web(t)
	f.containers["web-2"].State.Health = &struct {
		Status string                `json:"Status"`
		Log    []dockerapi.HealthLog `json:"Log"`
	}{Status: "unhealthy", Log: []dockerapi.HealthLog{{Output: "connection refused\n"}}}
	got, err := target(t, f, descriptor(true), nil).ListPods(context.Background(), &chaos.Component{Component: "web"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.GetPods(), []string{"web-1", "web-2"}) {
		t.Fatalf("pods %v", got.GetPods())
	}
	if s := got.GetStatuses()[1]; s.GetReady() || !strings.Contains(s.GetReason(), "connection refused") {
		t.Errorf("web-2 %+v, want unready with the healthcheck's output", s)
	}
	if !got.GetStatuses()[0].GetReady() {
		t.Error("web-1 not ready")
	}
	_, err = target(t, f, descriptor(true), nil).ListPods(context.Background(), &chaos.Component{Component: "nope"})
	code(t, err, codes.InvalidArgument)
}

// HttpRequest reaches the container's port where the daemon publishes it;
// HttpReady is 0 when nothing runs to answer.
func TestHTTPThroughThePublishedPort(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ready" {
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	f := web(t)
	for _, id := range []string{"web-1", "web-2"} {
		f.containers[id].NetworkSettings.Ports = map[string][]dockerapi.PortBinding{
			"8080/tcp": {{HostIP: "0.0.0.0", HostPort: port}},
		}
	}
	tg := target(t, f, descriptor(true), nil)
	got, err := tg.HttpReady(context.Background(), &chaos.Component{Component: "web"})
	if err != nil || got.GetCode() != http.StatusNoContent {
		t.Fatalf("HttpReady = %v, %v; want 204", got, err)
	}
	for _, id := range []string{"web-1", "web-2"} {
		f.containers[id].State.Running = false
	}
	got, err = tg.HttpReady(context.Background(), &chaos.Component{Component: "web"})
	if err != nil || got.GetCode() != 0 {
		t.Errorf("HttpReady with nothing running = %v, %v; want 0", got, err)
	}
	// db runs but publishes no port: no wait fixes that, so it is an error.
	_, err = tg.HttpReady(context.Background(), &chaos.Component{Component: "db"})
	code(t, err, codes.FailedPrecondition)
}

func TestContainerUsage(t *testing.T) {
	got, err := target(t, web(t), descriptor(true), nil).ContainerUsage(context.Background(),
		&chaos.ContainerUsageReq{Component: "db"})
	if err != nil {
		t.Fatal(err)
	}
	c := got.GetContainers()
	if len(c) != 1 || c[0].GetCpuSeconds() != 2.5 || c[0].GetMemoryBytes() != 70<<20 {
		t.Errorf("usage %+v, want 2.5s and 70MiB", c)
	}
}

// Exec runs in a running container; WipePaths refuses a relative path.
func TestExecAndWipe(t *testing.T) {
	f := web(t)
	tg := target(t, f, descriptor(true), nil)
	r, err := tg.Exec(context.Background(), &chaos.ExecReq{Component: "db", Argv: []string{"true"}})
	if err != nil || string(r.GetStdout()) != "ok" {
		t.Fatalf("Exec = %v, %v", r, err)
	}
	if _, err = tg.WipePaths(
		context.Background(),
		&chaos.WipeReq{Component: "web", Paths: []string{"/data"}},
	); err != nil {
		t.Fatal(err)
	}
	if got := f.called("exec web-"); len(got) != 2 {
		t.Errorf("wipe ran in %v, want both web containers", got)
	}
	_, err = tg.WipePaths(context.Background(), &chaos.WipeReq{Component: "web", Paths: []string{"data"}})
	code(t, err, codes.InvalidArgument)
}

func TestPublishedHost(t *testing.T) {
	for in, want := range map[string]string{
		"unix:///var/run/docker.sock": "127.0.0.1",
		"tcp://10.0.0.5:2376":         "10.0.0.5",
		"tcp://dockerd:2375":          "dockerd",
	} {
		if got := publishedHost(in); got != want {
			t.Errorf("publishedHost(%q) = %q, want %q", in, got, want)
		}
	}
}
