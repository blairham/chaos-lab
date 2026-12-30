// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package dockertarget implements the chaos-lab Target service against a
// Docker daemon, from an EnvironmentDescriptor whose docker_host is set.
//
// A component is the containers carrying every label of its selector (the
// engine's labels for one service). The Target talks to the Engine API
// directly (internal/dockerapi), never through the docker CLI and never
// through the active Docker context. What Docker cannot do from its API
// (kill a container so its restart policy brings it back, tc, a stressor in a
// container's cgroup) it does with short-lived privileged helper containers,
// which a descriptor can turn off.
package dockertarget

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/blairham/stack-spec/engine"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/blairham/chaos-lab/internal/dockerapi"
	"github.com/blairham/chaos-lab/pkg/chaos"
)

// Name is the Target's name in TargetInfo.
const Name = "docker"

// BuiltinCaps is what this Target implements on any daemon.
var BuiltinCaps = []string{chaos.CapInfraFault, chaos.CapPodScoped, chaos.CapExec, chaos.CapPause}

// DetectedCaps are what New looks for: offered only when they work here.
var DetectedCaps = []string{
	chaos.CapContainerUsage, chaos.CapKillInPlace, chaos.CapNetworkPartition, chaos.CapNetworkDelay,
	chaos.CapCPUStress, chaos.CapMemoryStress,
}

// HelperCaps are the detected capabilities that need a privileged helper.
var HelperCaps = []string{
	chaos.CapKillInPlace, chaos.CapNetworkPartition, chaos.CapNetworkDelay, chaos.CapCPUStress, chaos.CapMemoryStress,
}

// notOnDocker are capabilities this Target never offers, with the reason.
var notOnDocker = map[string]string{
	chaos.CapChaosMesh: "Chaos Mesh runs on Kubernetes; this is a docker environment (the generic faults " +
		"network-partition, network-delay, cpu-stress, memory-stress and pause are the docker equivalents)",
	chaos.CapMetricsScrape: "PodMetric is not implemented on the docker Target yet",
	chaos.CapKafkaAdmin:    "the Kafka primitives are not implemented on the docker Target yet",
	chaos.CapRedis:         "the Redis primitives are not implemented on the docker Target yet",
}

// HelpersDisabled is why the helper-based capabilities are not offered when
// the descriptor turns privileged helpers off.
const HelpersDisabled = "privileged helpers disabled"

// RoleLabel is the label the Target requires on a component's own
// containers when the selector does not already say: compose-rigging marks
// init steps and sidecars with other roles.
const (
	RoleLabel = "io.github.blairham.compose-rigging.role"
	roleMain  = "main"
)

// HelperImage is the image every helper runs: busybox's kill, nsenter and
// sh, pinned by digest.
const HelperImage = "alpine@sha256:469c9ea410b9215eaee7976ba6c0639039b444be8e5d638f7abbada189971eb2"

// HelperLabel marks a helper container this Target started, with the
// environment's label as its value.
const HelperLabel = "io.github.blairham.chaos-lab.helper"

// Services is what the engine that runs the environment does for the
// Target: bring a service to a replica count, and restart it. Nil when the
// environment was described by hand: Scale and replacing a removed
// container are then refused.
type Services interface {
	Scale(ctx context.Context, service string, replicas int) error
	Restart(ctx context.Context, service string) error
}

// api is the part of the Engine API the Target uses; dockerapi.Client is
// it, and the tests fake it.
type api interface { //nolint:interfacebloat // the Engine API the Target uses, faked whole in tests
	Ping(ctx context.Context) error
	Containers(ctx context.Context, labels map[string]string) ([]dockerapi.Container, error)
	Inspect(ctx context.Context, id string) (*dockerapi.Inspect, error)
	Remove(ctx context.Context, id string, force bool) error
	Stop(ctx context.Context, id string, grace time.Duration) error
	Restart(ctx context.Context, id string, grace time.Duration) error
	Pause(ctx context.Context, id string) error
	Unpause(ctx context.Context, id string) error
	Stats(ctx context.Context, id string) (*dockerapi.Stats, error)
	Logs(ctx context.Context, id string, since time.Time) ([]string, error)
	Exec(ctx context.Context, id string, argv []string, stdin []byte) (*dockerapi.ExecResult, error)
	Run(ctx context.Context, h dockerapi.HelperSpec) (string, error)
	Wait(ctx context.Context, id string) (int, error)
	HasImage(ctx context.Context, ref string) (bool, error)
	Pull(ctx context.Context, ref string) error
	Close()
}

// Options tune New.
type Options struct {
	// Services is the environment's engine; nil for a descriptor made by hand.
	Services Services
}

// Target is the docker-backed chaos.TargetServer.
type Target struct {
	chaos.UnimplementedTargetServer
	api      api
	services Services
	env      *chaos.EnvironmentDescriptor
	why      map[string]string
	faults   map[string]*fault
	helpers  map[string]bool
	host     string
	offered  []string
	poll     time.Duration
	timeout  time.Duration
	mu       sync.Mutex
}

// poll and timeout bound every wait for a state.
const (
	defaultPoll    = 250 * time.Millisecond
	defaultTimeout = 2 * time.Minute
)

// New builds a Target for env: it connects to env.docker_host, and detects
// what it can offer there.
func New(ctx context.Context, env *chaos.EnvironmentDescriptor, opts Options) (*Target, error) {
	if env.GetDockerHost() == "" {
		return nil, errors.New("dockertarget: the environment names no docker host")
	}
	ep, err := Endpoint(env)
	if err != nil {
		return nil, err
	}
	c, err := dockerapi.New(ep)
	if err != nil {
		return nil, err
	}
	t := newWithAPI(env, c, opts.Services)
	if perr := c.Ping(ctx); perr != nil {
		c.Close()
		return nil, fmt.Errorf("dockertarget: the daemon at %s: %w", env.GetDockerHost(), perr)
	}
	t.detect(ctx)
	return t, nil
}

// Endpoint is the descriptor's docker endpoint, with the TLS material read
// from docker_cert_dir.
func Endpoint(env *chaos.EnvironmentDescriptor) (engine.DockerEndpoint, error) {
	ep := engine.DockerEndpoint{Host: env.GetDockerHost()}
	dir := env.GetDockerCertDir()
	if dir == "" {
		return ep, nil
	}
	read := func(name string) ([]byte, error) {
		b, err := os.ReadFile(filepath.Join(dir, name)) //nolint:gosec // the descriptor's own cert dir
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return b, err
	}
	tls := &engine.DockerTLS{}
	var err error
	if tls.CA, err = read("ca.pem"); err != nil {
		return ep, err
	}
	if tls.Cert, err = read("cert.pem"); err != nil {
		return ep, err
	}
	if tls.Key, err = read("key.pem"); err != nil {
		return ep, err
	}
	ep.TLS = tls
	return ep, nil
}

func newWithAPI(env *chaos.EnvironmentDescriptor, a api, svcs Services) *Target {
	return &Target{
		api: a, services: svcs, env: env, why: map[string]string{},
		faults: map[string]*fault{}, helpers: map[string]bool{},
		host: publishedHost(env.GetDockerHost()), poll: defaultPoll, timeout: defaultTimeout,
	}
}

// publishedHost is where a port the daemon publishes is reached from here:
// loopback for a local socket, the daemon's own address for tcp.
func publishedHost(dockerHost string) string {
	u, err := url.Parse(dockerHost)
	if err != nil || u.Scheme != "tcp" {
		return "127.0.0.1"
	}
	if h, _, serr := net.SplitHostPort(u.Host); serr == nil {
		return h
	}
	return u.Host
}

// detect decides the detected capabilities: container-usage by reading one
// of the environment's containers, the helper-based ones by running the
// probe helper.
func (t *Target) detect(ctx context.Context) {
	if err := t.usageWorks(ctx); err != nil {
		t.why[chaos.CapContainerUsage] = err.Error()
	} else {
		t.offered = append(t.offered, chaos.CapContainerUsage)
	}
	helperCaps := HelperCaps
	if t.env.GetDockerNoPrivilegedHelpers() {
		for _, c := range helperCaps {
			t.why[c] = HelpersDisabled
		}
		return
	}
	p, err := t.probe(ctx)
	if err != nil {
		slog.InfoContext(ctx, "the docker Target's privileged helpers are unavailable", "reason", err)
		for _, c := range helperCaps {
			t.why[c] = "the privileged helper could not run: " + err.Error()
		}
		return
	}
	t.offered = append(t.offered, chaos.CapKillInPlace)
	for _, c := range []string{chaos.CapNetworkPartition, chaos.CapNetworkDelay} {
		if p.tc {
			t.offered = append(t.offered, c)
		} else {
			t.why[c] = "the docker host has no tc and ip (iproute2) for the helper to use"
		}
	}
	for _, c := range []string{chaos.CapCPUStress, chaos.CapMemoryStress} {
		if p.cgroup2 {
			t.offered = append(t.offered, c)
		} else {
			t.why[c] = "the docker host does not run cgroup v2, which the stress helper joins"
		}
	}
}

// usageWorks reads the stats of one running container of the environment.
func (t *Target) usageWorks(ctx context.Context) error {
	for name := range t.env.GetComponents() {
		cs, err := t.containers(ctx, name)
		if err != nil {
			continue
		}
		for _, c := range cs {
			if !c.State.Running {
				continue
			}
			if _, serr := t.api.Stats(ctx, c.ID); serr != nil {
				return fmt.Errorf("the daemon's stats did not answer: %w", serr)
			}
			return nil
		}
	}
	return errors.New("no running container of the environment to read stats from")
}

// Close removes every helper this Target started and still has, reverting
// the faults they hold.
func (t *Target) Close() {
	ctx := context.Background()
	t.mu.Lock()
	faults := slices.Collect(maps.Values(t.faults))
	t.mu.Unlock()
	for _, f := range faults {
		if err := f.revert(ctx); err != nil {
			slog.Warn("a fault was not reverted at close", "kind", f.kind, "error", err)
		}
	}
	t.mu.Lock()
	ids := slices.Collect(maps.Keys(t.helpers))
	t.mu.Unlock()
	for _, id := range ids {
		t.removeHelper(ctx, id)
	}
	t.api.Close()
}

// Info reports the built-in capabilities, the detected ones that work here,
// and the environment's own, with the reason for every one not offered.
func (t *Target) Info(context.Context, *chaos.Empty) (*chaos.TargetInfo, error) {
	extra := append(append([]string(nil), BuiltinCaps...), t.offered...)
	for _, c := range t.env.GetCapabilityNames() {
		if slices.Contains(DetectedCaps, c) || notOnDocker[c] != "" || slices.Contains(extra, c) {
			continue // only what this Target found, whatever the environment says
		}
		extra = append(extra, c)
	}
	ti := chaos.NewTargetInfo(Name, t.env.GetLabel(), nil, extra)
	ti.Unavailable = maps.Clone(notOnDocker)
	maps.Copy(ti.Unavailable, t.why)
	return ti, nil
}

// container is one instance of a component.
type container struct {
	*dockerapi.Inspect
	name string
}

// number is compose's container number, 0 when it has none.
func (c container) number() int {
	n, err := strconv.Atoi(c.Config.Labels["com.docker.compose.container-number"])
	if err != nil {
		return 0
	}
	return n
}

func (c container) ready() bool {
	s := c.State
	if !s.Running || s.Paused || s.Restarting {
		return false
	}
	return s.Health == nil || s.Health.Status == "healthy"
}

func (c container) reason() string {
	s := c.State
	switch {
	case s.Paused:
		return "paused"
	case s.Restarting:
		return fmt.Sprintf("restarting (last exit code %d)", s.ExitCode)
	case s.OOMKilled:
		return "OOMKilled"
	case !s.Running && s.Status != "":
		return fmt.Sprintf("%s (exit code %d)", s.Status, s.ExitCode)
	case s.Health != nil && s.Health.Status != "healthy":
		if n := len(s.Health.Log); n > 0 {
			return "healthcheck " + s.Health.Status + ": " + strings.TrimSpace(s.Health.Log[n-1].Output)
		}
		return "healthcheck " + s.Health.Status
	}
	return ""
}

// component is a component's descriptor entry. An unknown name is
// InvalidArgument listing the known ones.
func (t *Target) component(name string) (*chaos.ComponentRef, error) {
	ref, ok := t.env.GetComponents()[name]
	if !ok || ref == nil {
		known := slices.Sorted(maps.Keys(t.env.GetComponents()))
		return nil, status.Errorf(codes.InvalidArgument,
			"unknown component %q; the environment describes: %s", name, strings.Join(known, ", "))
	}
	if len(ref.GetSelector()) == 0 {
		return nil, status.Errorf(codes.FailedPrecondition, "component %q has no label selector", name)
	}
	return ref, nil
}

// containers lists a component's own containers, inspected, in a stable
// order (compose's container number, then name).
func (t *Target) containers(ctx context.Context, comp string) ([]container, error) {
	ref, err := t.component(comp)
	if err != nil {
		return nil, err
	}
	sel := maps.Clone(ref.GetSelector())
	if _, ok := sel[RoleLabel]; !ok {
		sel[RoleLabel] = roleMain
	}
	list, err := t.api.Containers(ctx, sel)
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "list %s's containers: %v", comp, err)
	}
	out := make([]container, 0, len(list))
	for _, c := range list {
		in, ierr := t.api.Inspect(ctx, c.ID)
		if errors.Is(ierr, dockerapi.ErrNotFound) {
			continue // removed between the list and the inspect
		}
		if ierr != nil {
			return nil, status.Errorf(codes.Unavailable, "inspect %s: %v", c.Name(), ierr)
		}
		out = append(out, container{Inspect: in, name: strings.TrimPrefix(in.Name, "/")})
	}
	sort.Slice(out, func(i, j int) bool {
		ni, nj := out[i].number(), out[j].number()
		if ni != nj {
			return ni < nj
		}
		return out[i].name < out[j].name
	})
	return out, nil
}

// member is one named container of a component.
func (t *Target) member(ctx context.Context, comp, name string) (container, error) {
	cs, err := t.containers(ctx, comp)
	if err != nil {
		return container{}, err
	}
	for _, c := range cs {
		if c.name == name || c.ID == name {
			return c, nil
		}
	}
	return container{}, status.Errorf(codes.NotFound, "%s has no container %q", comp, name)
}

// running is a component's first running container, preferring a ready one.
func (t *Target) running(ctx context.Context, comp string) (container, error) {
	cs, err := t.containers(ctx, comp)
	if err != nil {
		return container{}, err
	}
	for _, want := range []func(container) bool{container.ready, func(c container) bool { return c.State.Running }} {
		for _, c := range cs {
			if want(c) {
				return c, nil
			}
		}
	}
	return container{}, status.Errorf(codes.Unavailable, "%s has no running container", comp)
}

// ListPods names each of a component's containers.
func (t *Target) ListPods(ctx context.Context, req *chaos.Component) (*chaos.PodList, error) {
	cs, err := t.containers(ctx, req.GetComponent())
	if err != nil {
		return nil, err
	}
	out := &chaos.PodList{}
	for _, c := range cs {
		out.Pods = append(out.Pods, c.name)
		out.Statuses = append(out.Statuses, &chaos.PodStatus{
			Name: c.name, Uid: c.ID, Restarts: int32(min(c.RestartCount, 1<<30)), //nolint:gosec // bounded
			Ready: c.ready(), Reason: c.reason(),
		})
	}
	return out, nil
}

// PodReady is whether one container is running and, when its image has a
// healthcheck, healthy.
func (t *Target) PodReady(ctx context.Context, req *chaos.PodRef) (*chaos.BoolReply, error) {
	c, err := t.member(ctx, req.GetComponent(), req.GetPod())
	if err != nil {
		return nil, err
	}
	return &chaos.BoolReply{Value: c.ready()}, nil
}

// Exec runs argv in one of the component's running containers.
func (t *Target) Exec(ctx context.Context, req *chaos.ExecReq) (*chaos.ExecReply, error) {
	if len(req.GetArgv()) == 0 {
		return nil, status.Error(codes.InvalidArgument, "Exec needs argv")
	}
	c, err := t.running(ctx, req.GetComponent())
	if err != nil {
		return nil, err
	}
	var stdin []byte
	if req.GetStdin() != nil {
		stdin = req.GetStdin()
	}
	r, err := t.api.Exec(ctx, c.ID, req.GetArgv(), stdin)
	if errors.Is(err, dockerapi.ErrConflict) {
		return nil, status.Errorf(codes.FailedPrecondition, "exec in %s: %v", c.name, err)
	}
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "exec in %s: %v", c.name, err)
	}
	return &chaos.ExecReply{
		ExitCode: int32(r.ExitCode),
		Stdout:   r.Stdout,
		Stderr:   r.Stderr,
	}, nil //nolint:gosec // an exit code
}

// WipePaths removes paths in every running container of the component.
func (t *Target) WipePaths(ctx context.Context, req *chaos.WipeReq) (*chaos.Empty, error) {
	if len(req.GetPaths()) == 0 {
		return &chaos.Empty{}, nil
	}
	for _, p := range req.GetPaths() {
		if !strings.HasPrefix(p, "/") || p == "/" {
			return nil, status.Errorf(codes.InvalidArgument, "WipePaths: %q is not an absolute path below /", p)
		}
	}
	cs, err := t.containers(ctx, req.GetComponent())
	if err != nil {
		return nil, err
	}
	for _, c := range cs {
		if !c.State.Running {
			continue
		}
		r, xerr := t.api.Exec(ctx, c.ID, append([]string{"rm", "-rf", "--"}, req.GetPaths()...), nil)
		if xerr != nil {
			return nil, status.Errorf(codes.Unavailable, "wipe in %s: %v", c.name, xerr)
		}
		if r.ExitCode != 0 {
			return nil, status.Errorf(codes.FailedPrecondition, "wipe in %s: rm exited %d: %s",
				c.name, r.ExitCode, strings.TrimSpace(string(r.Stderr)))
		}
	}
	return &chaos.Empty{}, nil
}

// LogLinesSince returns the component's log lines (one container's with
// pod set) written since the time.
func (t *Target) LogLinesSince(ctx context.Context, req *chaos.LogReq) (*chaos.LogLines, error) {
	var cs []container
	if pod := req.GetPod(); pod != "" {
		c, err := t.member(ctx, req.GetComponent(), pod)
		if err != nil {
			return nil, err
		}
		cs = []container{c}
	} else {
		var err error
		if cs, err = t.containers(ctx, req.GetComponent()); err != nil {
			return nil, err
		}
	}
	since := time.Time{}
	if n := req.GetSinceUnixNanos(); n > 0 {
		since = time.Unix(0, n)
	}
	out := &chaos.LogLines{}
	for _, c := range cs {
		lines, err := t.api.Logs(ctx, c.ID, since)
		if err != nil {
			return nil, status.Errorf(codes.Unavailable, "logs of %s: %v", c.name, err)
		}
		out.Lines = append(out.Lines, lines...)
	}
	return out, nil
}

// WaitForCrashLoop reports whether a container of the component crash-loops
// within the timeout: the daemon restarting it, or its restart count rising
// after a non-zero exit.
func (t *Target) WaitForCrashLoop(ctx context.Context, req *chaos.CrashReq) (*chaos.BoolReply, error) {
	timeout := time.Duration(req.GetTimeoutMs()) * time.Millisecond
	if timeout <= 0 {
		timeout = t.timeout
	}
	start, err := t.containers(ctx, req.GetComponent())
	if err != nil {
		return nil, err
	}
	base := map[string]int{}
	for _, c := range start {
		base[c.ID] = c.RestartCount
	}
	ok, err := t.waitFor(ctx, timeout, func(ctx context.Context) (bool, error) {
		cs, cerr := t.containers(ctx, req.GetComponent())
		if cerr != nil {
			return false, cerr
		}
		for _, c := range cs {
			if c.State.Restarting || (c.RestartCount > base[c.ID] && c.State.ExitCode != 0) {
				return true, nil
			}
		}
		return false, nil
	})
	if err != nil {
		return nil, err
	}
	return &chaos.BoolReply{Value: ok}, nil
}

// waitFor polls cond until it holds (true), the timeout passes (false), or
// it or ctx fails.
func (t *Target) waitFor(
	ctx context.Context,
	timeout time.Duration,
	cond func(context.Context) (bool, error),
) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		ok, err := cond(ctx)
		if ok || (err != nil && ctx.Err() == nil) {
			return ok, err
		}
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return false, nil
			}
			return false, ctx.Err()
		case <-time.After(t.poll):
		}
	}
}

// service is the engine's service name of a component: its workload name,
// else the component's own name.
func service(comp string, ref *chaos.ComponentRef) string {
	if n := ref.GetWorkloadName(); n != "" {
		return n
	}
	return comp
}

// needServices refuses an operation only the engine can do.
func (t *Target) needServices(op, comp string) error {
	if t.services == nil {
		return status.Errorf(codes.FailedPrecondition,
			"%s of %s needs the engine that runs the environment, and this one was described by hand", op, comp)
	}
	return nil
}

// Scale brings the component to n containers through the engine.
func (t *Target) Scale(ctx context.Context, req *chaos.ScaleReq) (*chaos.Empty, error) {
	ref, err := t.component(req.GetComponent())
	if err != nil {
		return nil, err
	}
	if req.GetReplicas() < 0 {
		return nil, status.Errorf(codes.InvalidArgument, "cannot scale to %d", req.GetReplicas())
	}
	if err := t.needServices("Scale", req.GetComponent()); err != nil {
		return nil, err
	}
	if err := t.services.Scale(ctx, service(req.GetComponent(), ref), int(req.GetReplicas())); err != nil {
		return nil, status.Errorf(codes.Unavailable, "scale %s: %v", req.GetComponent(), err)
	}
	return &chaos.Empty{}, nil
}

// GracefulStop restarts every container of the component gracefully: through
// the engine, else through the daemon.
func (t *Target) GracefulStop(ctx context.Context, req *chaos.Component) (*chaos.Empty, error) {
	ref, err := t.component(req.GetComponent())
	if err != nil {
		return nil, err
	}
	if t.services != nil {
		if rerr := t.services.Restart(ctx, service(req.GetComponent(), ref)); rerr != nil {
			return nil, status.Errorf(codes.Unavailable, "restart %s: %v", req.GetComponent(), rerr)
		}
		return &chaos.Empty{}, nil
	}
	cs, err := t.containers(ctx, req.GetComponent())
	if err != nil {
		return nil, err
	}
	for _, c := range cs {
		if rerr := t.api.Restart(ctx, c.ID, 10*time.Second); rerr != nil {
			return nil, status.Errorf(codes.Unavailable, "restart %s: %v", c.name, rerr)
		}
	}
	return &chaos.Empty{}, nil
}

// DeletePod removes one container (stopped gracefully first when asked),
// and has the engine bring the component back to its count.
func (t *Target) DeletePod(ctx context.Context, req *chaos.DeletePodReq) (*chaos.Empty, error) {
	ref, err := t.component(req.GetComponent())
	if err != nil {
		return nil, err
	}
	if serr := t.needServices("DeletePod", req.GetComponent()); serr != nil {
		return nil, serr
	}
	c, err := t.member(ctx, req.GetComponent(), req.GetPod())
	if err != nil {
		return nil, err
	}
	cs, err := t.containers(ctx, req.GetComponent())
	if err != nil {
		return nil, err
	}
	if err := t.replace(ctx, req.GetComponent(), ref, []container{c}, len(cs), req.GetGraceful()); err != nil {
		return nil, err
	}
	return &chaos.Empty{}, nil
}

// replace removes containers and has the engine bring the component back to
// n of them.
func (t *Target) replace(
	ctx context.Context,
	comp string,
	ref *chaos.ComponentRef,
	cs []container,
	n int,
	graceful bool,
) error {
	for _, c := range cs {
		if graceful {
			if err := t.api.Stop(ctx, c.ID, 10*time.Second); err != nil && !errors.Is(err, dockerapi.ErrNotFound) {
				return status.Errorf(codes.Unavailable, "stop %s: %v", c.name, err)
			}
		}
		if err := t.api.Remove(ctx, c.ID, true); err != nil && !errors.Is(err, dockerapi.ErrNotFound) {
			return status.Errorf(codes.Unavailable, "remove %s: %v", c.name, err)
		}
	}
	if err := t.services.Scale(ctx, service(comp, ref), n); err != nil {
		return status.Errorf(codes.Unavailable, "bring %s back to %d: %v", comp, n, err)
	}
	return nil
}

// HardKill kills the component's containers as a crash would. With
// kill-in-place, a helper SIGKILLs each container's process from the host,
// so the daemon sees a crash and its restart policy brings the container
// back: HardKill returns once each has restarted. A container with no
// restart policy is refused before any is touched, as it would stay dead.
// Without kill-in-place, the containers are removed and the engine replaces
// them.
func (t *Target) HardKill(ctx context.Context, req *chaos.Component) (*chaos.Empty, error) {
	comp := req.GetComponent()
	ref, err := t.component(comp)
	if err != nil {
		return nil, err
	}
	cs, err := t.containers(ctx, comp)
	if err != nil || len(cs) == 0 {
		return &chaos.Empty{}, err
	}
	if !slices.Contains(t.offered, chaos.CapKillInPlace) {
		if serr := t.needServices("HardKill without kill-in-place ("+t.why[chaos.CapKillInPlace]+")", comp); serr != nil {
			return nil, serr
		}
		return &chaos.Empty{}, t.replace(ctx, comp, ref, cs, len(cs), false)
	}
	if err := t.killInPlace(ctx, comp, cs); err != nil {
		return nil, err
	}
	return &chaos.Empty{}, nil
}

// restarted is whether every container in before (by ID, with its restart
// count then) has restarted since, or is gone.
func (t *Target) restarted(ctx context.Context, before map[string]int) (bool, error) {
	for id, n := range before {
		in, err := t.api.Inspect(ctx, id)
		if errors.Is(err, dockerapi.ErrNotFound) {
			continue
		}
		if err != nil {
			return false, err
		}
		if in.RestartCount <= n {
			return false, nil
		}
	}
	return true, nil
}

// killInPlace SIGKILLs the containers' processes from a helper and waits
// for the daemon to restart each.
func (t *Target) killInPlace(ctx context.Context, comp string, cs []container) error {
	var pids []string
	for _, c := range cs {
		if p := c.HostConfig.RestartPolicy.Name; p == "" || p == "no" {
			return status.Errorf(codes.FailedPrecondition,
				"container %s of %q has no restart policy: a hard kill would leave it dead", c.name, comp)
		}
		if c.State.Running && c.State.Pid > 0 {
			pids = append(pids, strconv.Itoa(c.State.Pid))
		}
	}
	if len(pids) == 0 {
		return nil
	}
	if _, err := t.helper(ctx, "kill", append([]string{"kill", "-KILL"}, pids...)); err != nil {
		return err
	}
	before := map[string]int{}
	for _, c := range cs {
		before[c.ID] = c.RestartCount
	}
	ok, err := t.waitFor(ctx, t.timeout, func(ctx context.Context) (bool, error) { return t.restarted(ctx, before) })
	if err != nil {
		return status.Errorf(codes.Unavailable, "after the kill: %v", err)
	}
	if !ok {
		return status.Errorf(codes.DeadlineExceeded,
			"%s's containers were killed but did not restart within %s", comp, t.timeout)
	}
	return nil
}

// ContainerUsage reports each container's CPU seconds and working-set
// memory from the daemon's stats.
func (t *Target) ContainerUsage(ctx context.Context, req *chaos.ContainerUsageReq) (*chaos.ContainerUsageReply, error) {
	if !slices.Contains(t.offered, chaos.CapContainerUsage) {
		return nil, status.Errorf(codes.FailedPrecondition, "container-usage: %s", t.why[chaos.CapContainerUsage])
	}
	cs, err := t.containers(ctx, req.GetComponent())
	if err != nil {
		return nil, err
	}
	out := &chaos.ContainerUsageReply{}
	for _, c := range cs {
		if req.GetPod() != "" && c.name != req.GetPod() {
			continue
		}
		if !c.State.Running {
			continue
		}
		s, serr := t.api.Stats(ctx, c.ID)
		if serr != nil {
			return nil, status.Errorf(codes.Unavailable, "stats of %s: %v", c.name, serr)
		}
		out.Containers = append(out.Containers, &chaos.ContainerUsage{
			Pod: c.name, Container: c.name,
			CpuSeconds:  float64(s.CPUStats.CPUUsage.TotalUsage) / 1e9,
			MemoryBytes: float64(s.WorkingSet()),
			SampledAtMs: s.Read.UnixMilli(),
		})
	}
	if len(out.Containers) == 0 {
		return nil, status.Errorf(codes.Unavailable, "%s has no running container to sample", req.GetComponent())
	}
	return out, nil
}

// randomID is a short random hex string for names and handles.
func randomID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b) //nolint:errcheck // crypto/rand.Read never fails
	return hex.EncodeToString(b)
}
