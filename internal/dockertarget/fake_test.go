// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package dockertarget

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/blairham/chaos-lab/internal/dockerapi"
	"github.com/blairham/chaos-lab/pkg/chaos"
)

// fakeAPI is a daemon in memory: containers by ID, and the helpers the
// Target ran, each answered by script.
type fakeAPI struct {
	containers map[string]*dockerapi.Inspect
	// helper decides how a helper ends: its exit code and output. Nil runs
	// defaultHelper.
	helper  func(f *fakeAPI, spec dockerapi.HelperSpec) (int, string)
	runErr  error
	helpers map[string]*fakeHelper
	ran     []dockerapi.HelperSpec
	calls   []string
	mu      sync.Mutex
	next    int
}

type fakeHelper struct {
	out  string
	spec dockerapi.HelperSpec
	code int
}

func newFake() *fakeAPI {
	return &fakeAPI{containers: map[string]*dockerapi.Inspect{}, helpers: map[string]*fakeHelper{}}
}

// add puts a running container of service svc, with role main unless the
// labels say otherwise, at pid and ip.
func (f *fakeAPI) add(id, svc string, pid int, ip string, labels map[string]string) *dockerapi.Inspect {
	in := &dockerapi.Inspect{ID: id, Name: "/" + id}
	in.Config.Labels = map[string]string{selectorLabel: svc, RoleLabel: roleMain}
	maps.Copy(in.Config.Labels, labels)
	in.State.Running, in.State.Pid, in.State.Status = true, pid, "running"
	in.HostConfig.RestartPolicy.Name = "unless-stopped"
	in.NetworkSettings.Networks = map[string]struct {
		IPAddress string `json:"IPAddress"`
	}{"net": {IPAddress: ip}}
	f.containers[id] = in
	return in
}

const selectorLabel = "test.service"

func (f *fakeAPI) record(format string, args ...any) {
	f.calls = append(f.calls, fmt.Sprintf(format, args...))
}

// called is the calls whose text starts with prefix.
func (f *fakeAPI) called(prefix string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			out = append(out, c)
		}
	}
	return out
}

// defaultHelper is a host with tc and cgroup v2, where a kill makes the
// daemon restart the containers whose pids it names.
func defaultHelper(f *fakeAPI, spec dockerapi.HelperSpec) (int, string) {
	cmd := strings.Join(spec.Cmd, " ")
	switch {
	case strings.Contains(cmd, "tc=ok"):
		return 0, "tc=ok\ncgroup2=ok"
	case len(spec.Cmd) > 2 && spec.Cmd[0] == "kill":
		for _, p := range spec.Cmd[2:] {
			for _, c := range f.containers {
				if strconv.Itoa(c.State.Pid) == p {
					c.RestartCount++
				}
			}
		}
	}
	return 0, ""
}

func (f *fakeAPI) Ping(context.Context) error { return nil }

func (f *fakeAPI) Containers(_ context.Context, labels map[string]string) ([]dockerapi.Container, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []dockerapi.Container
	for id, c := range f.containers {
		match := true
		for k, v := range labels {
			if c.Config.Labels[k] != v {
				match = false
			}
		}
		if match {
			out = append(out, dockerapi.Container{ID: id, Names: []string{c.Name}, Labels: c.Config.Labels})
		}
	}
	return out, nil
}

func (f *fakeAPI) Inspect(_ context.Context, id string) (*dockerapi.Inspect, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c, ok := f.containers[id]; ok {
		cp := *c
		return &cp, nil
	}
	if h, ok := f.helpers[id]; ok {
		in := &dockerapi.Inspect{ID: id}
		in.State.Running = h.code == 0
		in.State.ExitCode = h.code
		return in, nil
	}
	return nil, dockerapi.ErrNotFound
}

func (f *fakeAPI) Remove(_ context.Context, id string, _ bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("remove %s", id)
	if _, ok := f.containers[id]; ok {
		delete(f.containers, id)
		return nil
	}
	if _, ok := f.helpers[id]; ok {
		delete(f.helpers, id)
		return nil
	}
	return dockerapi.ErrNotFound
}

func (f *fakeAPI) Stop(_ context.Context, id string, _ time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("stop %s", id)
	return nil
}

func (f *fakeAPI) Restart(_ context.Context, id string, _ time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("restart %s", id)
	return nil
}

func (f *fakeAPI) Pause(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("pause %s", id)
	f.containers[id].State.Paused = true
	return nil
}

func (f *fakeAPI) Unpause(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("unpause %s", id)
	f.containers[id].State.Paused = false
	return nil
}

func (f *fakeAPI) Stats(_ context.Context, id string) (*dockerapi.Stats, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.containers[id]; !ok {
		return nil, dockerapi.ErrNotFound
	}
	s := &dockerapi.Stats{Read: time.Unix(1000, 0)}
	s.CPUStats.CPUUsage.TotalUsage = 2_500_000_000
	s.MemoryStats.Usage = 100 << 20
	s.MemoryStats.Stats = map[string]uint64{"inactive_file": 30 << 20}
	return s, nil
}

func (f *fakeAPI) Logs(_ context.Context, id string, _ time.Time) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if h, ok := f.helpers[id]; ok {
		if h.out == "" {
			return nil, nil
		}
		return strings.Split(h.out, "\n"), nil
	}
	return []string{id + " log"}, nil
}

func (f *fakeAPI) Exec(_ context.Context, id string, argv []string, _ []byte) (*dockerapi.ExecResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("exec %s %s", id, strings.Join(argv, " "))
	if f.containers[id].State.Paused {
		return nil, fmt.Errorf("paused: %w", dockerapi.ErrConflict)
	}
	return &dockerapi.ExecResult{Stdout: []byte("ok")}, nil
}

func (f *fakeAPI) Run(_ context.Context, spec dockerapi.HelperSpec) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.runErr != nil {
		return "", f.runErr
	}
	f.next++
	id := "helper-" + strconv.Itoa(f.next)
	run := f.helper
	if run == nil {
		run = defaultHelper
	}
	code, out := run(f, spec)
	if strings.Contains(strings.Join(spec.Cmd, " "), "echo ready") && code == 0 {
		out = "ready"
	}
	f.helpers[id] = &fakeHelper{spec: spec, code: code, out: out}
	f.ran = append(f.ran, spec)
	f.record("run %s", strings.Join(spec.Cmd, " "))
	return id, nil
}

func (f *fakeAPI) Wait(_ context.Context, id string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	h, ok := f.helpers[id]
	if !ok {
		return 0, dockerapi.ErrNotFound
	}
	return h.code, nil
}

func (f *fakeAPI) HasImage(context.Context, string) (bool, error) { return true, nil }
func (f *fakeAPI) Pull(context.Context, string) error             { return nil }
func (f *fakeAPI) Close()                                         {}

// specs are the helpers run so far, removed or not, whose command contains s.
func (f *fakeAPI) specs(s string) []dockerapi.HelperSpec {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []dockerapi.HelperSpec
	for _, spec := range f.ran {
		if strings.Contains(strings.Join(spec.Cmd, " "), s) {
			out = append(out, spec)
		}
	}
	return out
}

// fakeServices records the engine's operations.
type fakeServices struct {
	f     *fakeAPI
	calls []string
}

func (s *fakeServices) Scale(_ context.Context, svc string, n int) error {
	s.calls = append(s.calls, fmt.Sprintf("scale %s %d", svc, n))
	return nil
}

func (s *fakeServices) Restart(_ context.Context, svc string) error {
	s.calls = append(s.calls, "restart "+svc)
	return nil
}

// descriptor names components web and db, by selectorLabel.
func descriptor(helpersOff bool) *chaos.EnvironmentDescriptor {
	ref := func(svc string) *chaos.ComponentRef {
		return &chaos.ComponentRef{Selector: map[string]string{selectorLabel: svc}, WorkloadName: svc, HttpPort: 8080}
	}
	return &chaos.EnvironmentDescriptor{
		DockerHost: "unix:///fake.sock", DockerNoPrivilegedHelpers: helpersOff, Label: "test",
		Components: map[string]*chaos.ComponentRef{"web": ref("web"), "db": ref("db")},
	}
}

// target is a Target over f, detected as New would.
func target(t *testing.T, f *fakeAPI, env *chaos.EnvironmentDescriptor, svcs Services) *Target {
	t.Helper()
	tg := newWithAPI(env, f, svcs)
	tg.poll = time.Millisecond
	tg.timeout = 5 * time.Second
	tg.detect(context.Background())
	return tg
}

// web is the usual environment: two web containers and a db.
func web(t *testing.T) *fakeAPI {
	t.Helper()
	f := newFake()
	f.add("web-1", "web", 101, "172.18.0.2", map[string]string{"com.docker.compose.container-number": "1"})
	f.add("web-2", "web", 102, "172.18.0.3", map[string]string{"com.docker.compose.container-number": "2"})
	f.add("web-init", "web", 0, "", map[string]string{RoleLabel: "init"}).State.Running = false
	f.add("db-1", "db", 201, "172.18.0.9", nil)
	return f
}

var errBoom = errors.New("boom")
