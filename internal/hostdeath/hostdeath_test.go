// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

//go:build unix

// Package hostdeath_test SIGKILLs a chaos-lab host in the middle of its runs
// and checks that every plugin process it started exits on its own: the
// provider, the Go scenario plugins (the one running and the ones only
// loaded), and, with CHAOSLAB_TEST_DOTNET=1, the bridge and the .NET scenario
// behind it. The host (testdata/host) starts its plugins through
// internal/host exactly as chaos-lab does; it only swaps the kube Target for a
// stub, so no cluster is needed.
package hostdeath_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/blairham/chaos-lab/internal/runstore"
)

// exitDeadline is how long the plugins get to notice the host is gone and
// exit. The SDKs check every 250ms; the rest is cleanup and scheduling slack
// on a loaded CI runner.
const exitDeadline = 3 * time.Second

// providerDeathDeadline is how long chaos-lab gets to give up a run whose
// provider was killed: the cancel is immediate, and stopping the other plugins
// takes a few seconds at most.
const providerDeathDeadline = 10 * time.Second

func TestKilledHostLeavesNoPlugins(t *testing.T) {
	dotnet := os.Getenv("CHAOSLAB_TEST_DOTNET") == "1"
	if !dotnet {
		t.Log("CHAOSLAB_TEST_DOTNET is not 1: Go plugins only (dotnet.yml runs the .NET ones too)")
	}
	h := startHost(t, dotnet)
	// The provider, both Go scenarios, and the bridge and its .NET child.
	want := 3
	if dotnet {
		want += 2
	}
	if len(h.tree) < want {
		t.Fatalf("host has %d descendant processes %v, want at least %d", len(h.tree), h.tree, want)
	}

	if err := h.cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	//nolint:errcheck // killed: the error is the signal
	_ = h.cmd.Wait()
	waitGone(t, slices.Collect(maps.Keys(h.tree)))

	// The provider's Abandon hook ran before it exited: it held the runs.
	if !hasMarker(t, h.markers, "abandoned.") {
		t.Error("the provider exited without running its Abandon hook")
	}
}

// TestKilledBridgeLeavesNoChild kills the bridge, not the host: the bridge
// cannot kill its child then, so the .NET SDK's own watch must see it go.
func TestKilledBridgeLeavesNoChild(t *testing.T) {
	if os.Getenv("CHAOSLAB_TEST_DOTNET") != "1" {
		t.Skip("CHAOSLAB_TEST_DOTNET is not 1 (dotnet.yml runs it)")
	}
	h := startHost(t, true)
	var bridge, child int
	for pid, ppid := range h.tree {
		if ppid == h.cmd.Process.Pid && strings.HasSuffix(command(pid), "dotnet-scenario") {
			bridge = pid
		}
	}
	for pid, ppid := range h.tree {
		if bridge != 0 && ppid == bridge {
			child = pid
		}
	}
	if bridge == 0 || child == 0 {
		t.Fatalf("no bridge with a child under the host: %v", h.tree)
	}
	if err := syscall.Kill(bridge, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitGone(t, []int{child})
}

// TestSignaledHostStopsItsPlugins sends chaos-lab itself SIGTERM or SIGINT
// while it is still loading plugins (a plugin that never handshakes holds
// discovery open), before run has a handler of its own. chaos-lab must stop
// the plugins it started and exit as the signal would have. The provider's
// Abandon marker tells the two exits apart: a provider the host shut down
// never runs it; one that found its host gone does.
func TestSignaledHostStopsItsPlugins(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT} {
		t.Run(sig.String(), func(t *testing.T) {
			tmp := t.TempDir()
			plugins := filepath.Join(tmp, "plugins")
			markers := filepath.Join(tmp, "markers")
			for _, d := range []string{plugins, markers} {
				if err := os.Mkdir(d, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			bin := filepath.Join(tmp, "chaos-lab")
			goBuild(t, bin, "../../cmd/chaos-lab")
			goBuild(t, filepath.Join(plugins, "block-provider"), "./testdata/provider")
			goBuild(t, filepath.Join(plugins, "idle-scenario"), "./testdata/scenario")
			// Discovery goes in name order, so this holds it open after the others.
			//nolint:gosec // an executable plugin stand-in
			if err := os.WriteFile(
				filepath.Join(plugins, "zzz-scenario"),
				[]byte("#!/bin/sh\nexec sleep 120\n"),
				0o700,
			); err != nil {
				t.Fatal(err)
			}

			cmd := exec.CommandContext(t.Context(), bin, "run", "-s", "idle", "-provider", "block",
				"-plugin-dir", plugins, "-no-history")
			cmd.Env = append(os.Environ(), "CHAOSLAB_TEST_MARKERS="+markers,
				"HOME="+tmp, "XDG_CONFIG_HOME="+filepath.Join(tmp, "config"), "XDG_STATE_HOME="+tmp)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			var tree map[int]int
			t.Cleanup(func() {
				for pid := range tree {
					//nolint:errcheck // most are gone already
					_ = syscall.Kill(pid, syscall.SIGKILL)
				}
				//nolint:errcheck // gone already, unless the test failed early
				_ = cmd.Process.Kill()
				//nolint:errcheck // reaps it
				_ = cmd.Wait()
				if t.Failed() {
					t.Logf("chaos-lab stderr:\n%s", stderr.String())
				}
			})

			holder := 0
			waitFor(t, time.Now().Add(time.Minute), "discovery to reach the plugin that never handshakes", func() bool {
				tree = descendants(t, cmd.Process.Pid)
				for pid := range tree {
					if strings.HasPrefix(command(pid), "sleep") {
						holder = pid
						return true
					}
				}
				return false
			})
			var started []int
			for pid := range tree {
				if pid != holder {
					started = append(started, pid)
				}
			}
			if len(started) < 2 {
				t.Fatalf("chaos-lab started %v, want the provider and idle-scenario", tree)
			}

			if err := cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			err := cmd.Wait()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 128+int(sig) {
				t.Errorf("chaos-lab exited %v, want status %d", err, 128+int(sig))
			}
			waitGone(t, started)
			if hasMarker(t, markers, "abandoned.") {
				t.Error("the provider ran Abandon: chaos-lab left it to find its host gone instead of stopping it")
			}
		})
	}
}

// TestKilledProviderFailsTheRun SIGKILLs the provider under a scenario that
// would wait forever. chaos-lab must give the run up at once, as an
// environment error that says how the provider died, though a child of the
// provider still holds its stdout and stderr open.
func TestKilledProviderFailsTheRun(t *testing.T) {
	tmp := t.TempDir()
	plugins := filepath.Join(tmp, "plugins")
	markers := filepath.Join(tmp, "markers")
	for _, d := range []string{plugins, markers} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	bin := filepath.Join(tmp, "chaos-lab")
	goBuild(t, bin, "../../cmd/chaos-lab")
	goBuild(t, filepath.Join(plugins, "block-provider"), "./testdata/provider")
	goBuild(t, filepath.Join(plugins, "running-scenario"), "./testdata/scenario")

	// An API server with nothing in it: enough for the Target to start.
	api := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(api.Close)
	kubeconfig := filepath.Join(tmp, "kubeconfig")
	if err := os.WriteFile(kubeconfig, fmt.Appendf(nil, `apiVersion: v1
kind: Config
clusters: [{name: fake, cluster: {server: %q}}]
contexts: [{name: fake, context: {cluster: fake}}]
`, api.URL), 0o600); err != nil {
		t.Fatal(err)
	}

	cmd := exec.CommandContext(t.Context(), bin, "run", "-s", "running", "-provider", "block", "-plugin-dir", plugins)
	cmd.Env = append(os.Environ(), "CHAOSLAB_TEST_MARKERS="+markers, "CHAOSLAB_TEST_KUBECONFIG="+kubeconfig,
		"CHAOSLAB_TEST_PROVIDER_CHILD=1", "HOME="+tmp, "XDG_CONFIG_HOME="+filepath.Join(tmp, "config"), "XDG_STATE_HOME="+tmp)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	tree := map[int]int{}
	t.Cleanup(func() {
		for pid := range tree {
			//nolint:errcheck // most are gone already
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		//nolint:errcheck // gone already, unless the test failed early
		_ = cmd.Process.Kill()
	})

	waitFor(
		t,
		time.Now().Add(time.Minute),
		"the scenario to run",
		func() bool { return hasMarker(t, markers, "running-running.") },
	)
	tree = descendants(t, cmd.Process.Pid)
	provider, child := 0, 0
	for pid := range tree {
		switch c := command(pid); {
		case strings.HasSuffix(c, "block-provider"):
			provider = pid
		case strings.HasPrefix(c, "sleep"):
			child = pid
		}
	}
	if provider == 0 || child == 0 {
		t.Fatalf("no provider with a child under chaos-lab: %v", tree)
	}

	killed := time.Now()
	if err := syscall.Kill(provider, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-exited:
		t.Logf("chaos-lab exited %s after its provider was killed", time.Since(killed).Round(time.Millisecond))
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			t.Errorf("chaos-lab exited %v, want status 1", err)
		}
	case <-time.After(providerDeathDeadline):
		t.Fatalf("chaos-lab was still running %s after its provider was killed", providerDeathDeadline)
	}
	if !running(child) {
		t.Error("the provider's child is gone, so nothing held its pipes open")
	}
	const want = `environment error: provider "block" died during the run (signal: killed)`
	if !strings.Contains(out.String(), "ERROR  running  "+want) {
		t.Errorf("output does not report %q:\n%s", want, out.String())
	}
	recs, err := runstore.New(filepath.Join(tmp, ".chaos-lab")).Recent(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 || recs[0].Status != "ERROR" || recs[0].Summary != want {
		t.Errorf("recorded %+v, want one ERROR saying %q", recs, want)
	}
	// The environment was torn down anyway (#65): by a new process of the
	// provider, for the run the dead one provisioned.
	var provisioned, torn []string
	entries, err := os.ReadDir(markers)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		switch name := e.Name(); {
		case strings.HasPrefix(name, "provisioned-"):
			provisioned = append(provisioned, strings.TrimPrefix(name, "provisioned-"))
		case strings.HasPrefix(name, "teardown-"):
			torn = append(torn, strings.TrimPrefix(name, "teardown-"))
		}
	}
	if len(provisioned) != 1 || len(torn) != 1 {
		t.Fatalf("provisioned %v, torn down %v; want one each", provisioned, torn)
	}
	runID, _, _ := strings.Cut(provisioned[0], ".")
	tornID, tornPID, _ := strings.Cut(torn[0], ".")
	if tornID != runID || tornPID == strconv.Itoa(provider) {
		t.Errorf("torn down %s in pid %s; want run %s in a pid other than the dead provider's %d",
			tornID, tornPID, runID, provider)
	}
	if !strings.Contains(out.String(), "torn down by a new provider process") {
		t.Errorf("output does not say a new provider process tore down:\n%s", out.String())
	}
}

// host is a running testdata/host, every scenario it was given inside Run.
type host struct {
	cmd     *exec.Cmd
	tree    map[int]int // its descendants, pid to parent pid
	markers string
}

func startHost(t *testing.T, dotnet bool) *host {
	t.Helper()
	tmp := t.TempDir()
	plugins := filepath.Join(tmp, "plugins")
	markers := filepath.Join(tmp, "markers")
	for _, d := range []string{plugins, markers} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	hostBin := filepath.Join(tmp, "host")
	goBuild(t, hostBin, "./testdata/host")
	goBuild(t, filepath.Join(plugins, "block-provider"), "./testdata/provider")
	goBuild(t, filepath.Join(plugins, "running-scenario"), "./testdata/scenario")
	// Loaded at discovery and never run, like most of a real plugin dir.
	goBuild(t, filepath.Join(plugins, "idle-scenario"), "./testdata/scenario")
	runs := []string{"running"}
	if dotnet {
		installDotnet(t, tmp, plugins)
		runs = append(runs, "BlockDotnet")
	}

	cmd := exec.CommandContext(t.Context(), hostBin, append([]string{plugins}, runs...)...)
	cmd.Env = append(os.Environ(), "CHAOSLAB_TEST_MARKERS="+markers)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	h := &host{cmd: cmd, markers: markers}
	t.Cleanup(func() {
		// Whatever outlived the deadline (a mutant without the watch) is
		// killed here, so a failing run leaves nothing behind either.
		for pid := range h.tree {
			//nolint:errcheck // most are gone already
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		//nolint:errcheck // gone already, unless the test failed early
		_ = cmd.Process.Kill()
		//nolint:errcheck // reaps it
		_ = cmd.Wait()
		if t.Failed() {
			t.Logf("host stderr:\n%s", stderr.String())
		}
	})

	// Every scenario is inside Run (so its provision returned too) before the
	// kill: the host dies mid-run, not mid-start.
	deadline := time.Now().Add(2 * time.Minute) // a .NET cold start on a busy runner
	for _, r := range runs {
		waitFor(t, deadline, "scenario "+r+" to run", func() bool { return hasMarker(t, markers, "running-"+r+".") })
	}
	h.tree = descendants(t, cmd.Process.Pid)
	t.Logf("host %d has %d plugin processes: %v", cmd.Process.Pid, len(h.tree), h.tree)
	return h
}

// waitGone fails unless every pid exits within exitDeadline, and logs when
// each did.
func waitGone(t *testing.T, pids []int) {
	t.Helper()
	killed := time.Now()
	alive := map[int]bool{}
	for _, pid := range pids {
		alive[pid] = true
	}
	for len(alive) > 0 && time.Since(killed) < exitDeadline {
		for pid := range alive {
			if !running(pid) {
				t.Logf("pid %d exited %s after the kill", pid, time.Since(killed).Round(time.Millisecond))
				delete(alive, pid)
			}
		}
		if len(alive) > 0 {
			time.Sleep(10 * time.Millisecond) // a poll interval, not a wait for a state
		}
	}
	if len(alive) > 0 {
		left := make([]string, 0, len(alive))
		for pid := range alive {
			left = append(left, fmt.Sprintf("%d (%s)", pid, command(pid)))
		}
		t.Fatalf("%d of %d processes outlived the kill by %s: %s",
			len(alive), len(pids), exitDeadline, strings.Join(left, ", "))
	}
}

func goBuild(t *testing.T, out, pkg string) {
	t.Helper()
	//nolint:gosec // fixed package paths of this test
	b, err := exec.CommandContext(t.Context(), "go", "build", "-o", out, pkg).CombinedOutput()
	if err != nil {
		t.Fatalf("go build %s: %v\n%s", pkg, err, b)
	}
}

// installDotnet builds testdata/dotnet and installs it as the bridge does
// for any .NET scenario: the bridge binary as <name>-scenario, and a manifest
// naming the program it fronts.
func installDotnet(t *testing.T, tmp, plugins string) {
	t.Helper()
	out := filepath.Join(tmp, "dotnet")
	//nolint:gosec // fixed paths of this test
	b, err := exec.CommandContext(t.Context(), "dotnet", "build", "-c", "Release", "-o", out, "./testdata/dotnet").
		CombinedOutput()
	if err != nil {
		t.Fatalf("dotnet build: %v\n%s", err, b)
	}
	bridge := filepath.Join(plugins, "dotnet-scenario")
	goBuild(t, bridge, "../../cmd/chaos-lab-exec-scenario")
	manifest := fmt.Sprintf(`{"name":"dotnet","command":["dotnet",%q]}`, filepath.Join(out, "block-dotnet-scenario.dll"))
	if err := os.WriteFile(bridge+".json", []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
}

func waitFor(t *testing.T, deadline time.Time, what string, ok func() bool) {
	t.Helper()
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond) // a poll interval, not a wait for a state
	}
}

func hasMarker(t *testing.T, dir, prefix string) bool {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), prefix) {
			return true
		}
	}
	return false
}

// descendants is every process under pid, to its parent, from one ps
// snapshot.
func descendants(t *testing.T, pid int) map[int]int {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "ps", "-A", "-o", "pid=,ppid=").Output()
	if err != nil {
		t.Fatal(err)
	}
	children := map[int][]int{}
	for line := range strings.Lines(string(out)) {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		p, err1 := strconv.Atoi(f[0])
		pp, err2 := strconv.Atoi(f[1])
		if err1 != nil || err2 != nil {
			continue
		}
		children[pp] = append(children[pp], p)
	}
	all := map[int]int{}
	queue := []int{pid}
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		for _, c := range children[p] {
			all[c] = p
			queue = append(queue, c)
		}
	}
	return all
}

// running reports whether pid still exists. An orphan is reaped by init (or
// launchd) as soon as it exits, so a zombie does not linger here.
func running(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func command(pid int) string {
	out, err := exec.CommandContext(context.Background(), "ps", "-o", "command=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return "?"
	}
	return strings.TrimSpace(string(out))
}
