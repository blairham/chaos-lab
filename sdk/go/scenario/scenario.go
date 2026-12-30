// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package scenario is the Go SDK for authoring chaos-lab scenarios.
//
// A scenario author implements Scenario (Name/Description/Required/Run) and calls
// Serve(...) from package main. The binary is a hashicorp/go-plugin plugin the
// chaos-lab host discovers (by the "-scenario" suffix), spawns, and drives. The
// host passes a Target endpoint per run; the SDK dials it and hands the scenario
// a *Target whose methods are the generic, domain-free chaos primitives.
//
// This SDK is intentionally generic — any Go service's scenarios use it.
// Domain-specific helpers (e.g. "is this feature flag on?") are composed by the
// scenario from primitives like Target.RedisScan, not baked in here.
package scenario

import (
	"context"
	"log/slog"
	"math"
	"net"
	"os"

	hclog "github.com/hashicorp/go-hclog"
	goplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/blairham/chaos-lab/pkg/chaos"
	"github.com/blairham/chaos-lab/sdk/go/hostwatch"
)

// Capability is a capability a scenario requires from a target. Capabilities
// are free-form strings: the host SKIPs a scenario whose required set the
// target's advertised set doesn't cover. It compares, never interprets. Core
// reserves the constants below; extensions and environments mint their own,
// and a scenario simply names what it needs.
type Capability = string

// Core capability constants re-exported so scenario authors need not import
// pkg/chaos. Authors using these constants compile unchanged across the
// enum→string transition.
const (
	InfraFault    = chaos.CapInfraFault
	StateDump     = chaos.CapStateDump
	ConfigFault   = chaos.CapConfigFault
	KafkaAdmin    = chaos.CapKafkaAdmin
	MetricsScrape = chaos.CapMetricsScrape
	ChaosMesh     = chaos.CapChaosMesh
	PodScoped     = chaos.CapPodScoped
	Exec          = chaos.CapExec
	// ContainerUsage: Target.ContainerUsage.
	ContainerUsage = chaos.CapContainerUsage
	// Redis: Target.RedisSet, RedisSAdd and RedisScan. Kafka's primitives
	// go by KafkaAdmin.
	Redis = chaos.CapRedis
	// KillInPlace: HardKill restarts the component's containers in place
	// (same instance, restarts up) rather than replacing them.
	KillInPlace = chaos.CapKillInPlace
	// The generic faults (Target.Partition, Delay, StressCPUFault,
	// StressMemoryFault, Pause), on any Target that offers them.
	NetworkPartition = chaos.CapNetworkPartition
	NetworkDelay     = chaos.CapNetworkDelay
	CPUStress        = chaos.CapCPUStress
	MemoryStress     = chaos.CapMemoryStress
	Pause            = chaos.CapPause
)

// Scenario is the contract a chaos scenario implements.
type Scenario interface {
	// Name is the stable identifier used by `chaos-lab run -s <name>`.
	Name() string
	// Description is a one-line summary shown in `list`.
	Description() string
	// Required is the set of target capabilities this scenario needs.
	Required() []Capability
	// Run drives the target and returns a verdict. Use t.Step(...) to stream
	// progress and t.Pass/t.Fail/t.Skip to build the verdict.
	Run(ctx context.Context, t *Target) Verdict
}

// Stack is the environment a scenario declares it needs: component names,
// knobs and env overrides, which the host renders into a stack.
type Stack = chaos.Stack

// RigSpec is the name Stack had until v0.14.0.
//
// Deprecated: use Stack.
type RigSpec = Stack

// Rig builds a Stack from component names: sugar for a scenario's Rig().
// Stack is a type alias for the generated chaos.Stack, which lives in another
// package, so the builder helpers below are functions (Go forbids methods on an
// alias to a non-local type) that mutate-and-return for fluent composition:
//
//	scenario.WithEnv(scenario.Rig("api", "redis"), "api", map[string]string{
//		"FEATURE_CACHE": "on",
//	})
func Rig(components ...string) *Stack { return &Stack{Components: components} }

// WithEnv sets environment-variable overrides applied to one component when
// the stack is brought up: how a scenario "sets the stage" (e.g. flipping a
// feature flag for an on/off A/B). Returns r.
func WithEnv(r *Stack, component string, env map[string]string) *Stack {
	if r == nil {
		r = &Stack{}
	}
	if r.EnvOverrides == nil {
		r.EnvOverrides = make(map[string]*chaos.EnvOverride, 1)
	}
	r.EnvOverrides[component] = &chaos.EnvOverride{Env: env}
	return r
}

// WithKnob sets a single tuning knob on the stack (e.g. a replica count). Returns r.
func WithKnob(r *Stack, key, value string) *Stack {
	if r == nil {
		r = &Stack{}
	}
	if r.Knobs == nil {
		r.Knobs = make(map[string]string, 1)
	}
	r.Knobs[key] = value
	return r
}

// Rigged is an optional interface: a scenario implements it to declare the
// Stack it needs, so only that is brought up. (The method keeps its name:
// Stacked.Stack below already names a scenario's stack files.)
type Rigged interface{ Rig() *Stack }

// Stacked is the declarative alternative to Rigged: the scenario names
// environment files (a stack file, a compose file, ...) that the host passes,
// unread, to the environment provider. Relative paths resolve against the
// run's working directory. When both Stacked and Rigged are implemented, the
// files win.
type Stacked interface{ Stack() []string }

// Verdict is the outcome of a scenario run. Build it with t.Pass / t.Fail /
// t.Skip. A zero Verdict (`return scenario.Verdict{}`) has no status, and is sent
// as a FAIL rather than as the proto default PASS; so is a literal whose Status
// is Pass with an empty Summary, which cannot be told apart from it.
type Verdict struct {
	Summary string
	Steps   []string
	Status  chaos.Status
	set     bool
}

// toProto converts v for the wire. It always sets status_set, after turning a
// verdict with no chosen status into an explicit FAIL, so the run fails closed
// on every host, including ones that predate status_set.
func (v Verdict) toProto() *chaos.Verdict {
	pv := &chaos.Verdict{Status: v.Status, Summary: v.Summary, Steps: v.Steps, StatusSet: true}
	if !v.set && v.Status == chaos.Status_STATUS_PASS && v.Summary == "" {
		pv.Status = chaos.Status_STATUS_FAIL
		pv.Summary = "scenario returned a verdict with no status set (use t.Pass/t.Fail/t.Skip)"
	}
	return pv
}

// Serve runs the given scenarios as a go-plugin plugin. Call it from main().
//
// Child mode: when CHAOSLAB_SCENARIO_SOCKET is set — the chaos-lab-exec-scenario bridge
// launched this process from a manifest's command — the
// Scenario service is served as plain gRPC on that unix socket instead (the same
// child contract the Node/Python/.NET SDKs implement). This lets a repo declare a
// Go scenario as `command: ["go", "run", …]` (always built fresh from source,
// with no pre-placed *-scenario binary.
//
// Either way the plugin exits on its own when the host that started it is gone
// (killed without shutting it down): a run in flight has its context canceled,
// then hooks registered with hostwatch.OnGone run, then the process exits. See
// package hostwatch.
func Serve(scenarios ...Scenario) {
	// Before anything that can block: a host killed while this process starts
	// must not leave it behind.
	hostwatch.Start()
	// Plugins must keep stdout clean for the go-plugin handshake; log to stderr.
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	srv := newServer(scenarios, log)

	if sock := os.Getenv("CHAOSLAB_SCENARIO_SOCKET"); sock != "" {
		serveChild(sock, srv, log)
		return
	}

	goplugin.Serve(&goplugin.ServeConfig{
		HandshakeConfig: chaos.Handshake,
		Plugins: map[string]goplugin.Plugin{
			chaos.DispenseKey: &chaos.ScenarioPlugin{Impl: srv},
		},
		GRPCServer: hostwatch.GRPCServer,
		Logger:     hclog.New(&hclog.LoggerOptions{Name: "scenario", Output: os.Stderr, Level: hclog.Warn}),
	})
}

// serveChild serves the Scenario service on the bridge-provided unix socket and
// blocks until the bridge kills the process (the bridge owns the lifecycle).
func serveChild(sock string, srv chaos.ScenarioServer, log *slog.Logger) {
	// A stale socket file from a crashed predecessor blocks the bind.
	//nolint:errcheck,gosec // a stale socket from an earlier run, if any; the host names the path
	_ = os.Remove(sock)
	lis, err := (&net.ListenConfig{}).Listen(context.Background(), "unix", sock)
	if err != nil {
		log.Error("child mode: listen on bridge socket", "socket", sock, "err", err)
		os.Exit(1)
	}
	gs := hostwatch.GRPCServer(nil)
	chaos.RegisterScenarioServer(gs, srv)
	log.Info("child mode: serving Scenario on bridge socket", "socket", sock)
	if err := gs.Serve(lis); err != nil {
		log.Error("child mode: serve", "err", err)
		os.Exit(1)
	}
}

// server implements the generated chaos.ScenarioServer over the author's scenarios.
type server struct {
	chaos.UnimplementedScenarioServer
	byName map[string]Scenario
	log    *slog.Logger
	order  []Scenario
}

func newServer(scenarios []Scenario, log *slog.Logger) *server {
	s := &server{byName: make(map[string]Scenario, len(scenarios)), order: scenarios, log: log}
	for _, sc := range scenarios {
		s.byName[sc.Name()] = sc
	}
	return s
}

func (s *server) List(_ context.Context, _ *chaos.Empty) (*chaos.ScenarioList, error) {
	out := &chaos.ScenarioList{Scenarios: make([]*chaos.ScenarioInfo, 0, len(s.order))}
	for _, sc := range s.order {
		out.Scenarios = append(out.Scenarios, infoOf(sc))
	}
	return out, nil
}

func (s *server) Describe(_ context.Context, req *chaos.DescribeRequest) (*chaos.ScenarioInfo, error) {
	sc, ok := s.byName[req.GetName()]
	if !ok {
		return nil, status.Errorf(codes.NotFound, "no scenario named %q", req.GetName())
	}
	return infoOf(sc), nil
}

// dialTarget dials the host's Target socket with gRPC's 4MB default receive cap
// lifted. It is a local, trusted unix socket to the chaos-lab host, and one LogLinesSince
// reply from a busy component legitimately exceeds 4MB; at the default it surfaced
// as ResourceExhausted mid-scenario, failing drills on harness plumbing rather than
// on their assertions (the .NET SDK lifted it first).
func dialTarget(endpoint string) (*grpc.ClientConn, error) {
	return grpc.NewClient(endpoint,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(math.MaxInt32)),
	)
}

func (s *server) Run(req *chaos.RunRequest, stream grpc.ServerStreamingServer[chaos.RunEvent]) error {
	sc, ok := s.byName[req.GetScenario()]
	if !ok {
		return status.Errorf(codes.NotFound, "no scenario named %q", req.GetScenario())
	}

	// Dial the host-owned Target socket the host advertised for this run.
	conn, err := dialTarget(req.GetTargetEndpoint())
	if err != nil {
		return status.Errorf(codes.Unavailable, "dial target endpoint %q: %v", req.GetTargetEndpoint(), err)
	}
	defer func() { _ = conn.Close() }() //nolint:errcheck // the run is over

	t := &Target{
		cli: chaos.NewTargetClient(conn),
		// Steps are best effort; the verdict's Send below is checked.
		emit:   func(ev *chaos.RunEvent) { _ = stream.Send(ev) }, //nolint:errcheck // see above
		params: req.GetParams(),
	}

	v := sc.Run(stream.Context(), t)
	if v.Steps == nil {
		v.Steps = t.steps
	}
	return stream.Send(&chaos.RunEvent{Kind: &chaos.RunEvent_Verdict{Verdict: v.toProto()}})
}

func infoOf(sc Scenario) *chaos.ScenarioInfo {
	var declared *chaos.Stack
	if r, ok := sc.(Rigged); ok {
		declared = r.Rig()
	}
	var files []string
	if st, ok := sc.(Stacked); ok {
		files = st.Stack()
	}
	return &chaos.ScenarioInfo{
		Name:         sc.Name(),
		Description:  sc.Description(),
		RequiredCaps: sc.Required(),
		Stack:        declared,
		StackFiles:   files,
	}
}
