// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package scenario

import (
	"context"
	"fmt"
	"maps"
	"math"
	"strings"
	"time"

	"google.golang.org/grpc"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// Target is the environment a scenario drives. Every method is a generic,
// domain-free primitive that forwards to the host's Target gRPC service. Compose
// these into domain assertions inside your scenario.
type Target struct {
	cli    chaos.TargetClient
	emit   func(*chaos.RunEvent)
	params map[string]string
	steps  []string
}

// ── run parameters ─────────────────────────────────────────────────────────────

// Param returns the value of a run parameter (from `chaos-lab run --set k=v`), or
// "" if unset. Parameters are the scenario's domain-typed inputs — the host forwards
// them opaquely, so reading and interpreting them is the scenario's job.
func (t *Target) Param(name string) string { return t.params[name] }

// ParamOr returns the run parameter named, or def if it is unset or empty.
func (t *Target) ParamOr(name, def string) string {
	if v := t.params[name]; v != "" {
		return v
	}
	return def
}

// Params returns a copy of all run parameters.
func (t *Target) Params() map[string]string {
	out := make(map[string]string, len(t.params))
	maps.Copy(out, t.params)
	return out
}

// ── progress + verdicts ───────────────────────────────────────────────────────

// Step records and streams a human-readable progress step. Steps are attached to
// the final verdict automatically.
func (t *Target) Step(format string, a ...any) {
	msg := fmt.Sprintf(format, a...)
	t.steps = append(t.steps, msg)
	if t.emit != nil {
		t.emit(&chaos.RunEvent{Kind: &chaos.RunEvent_Step{Step: &chaos.Step{
			Text:        msg,
			TsUnixNanos: time.Now().UnixNano(),
		}}})
	}
}

// Pass builds a passing verdict, snapshotting the steps recorded so far.
func (t *Target) Pass(format string, a ...any) Verdict {
	return t.verdict(chaos.Status_STATUS_PASS, format, a...)
}

// Fail builds a failing verdict, snapshotting the steps recorded so far.
func (t *Target) Fail(format string, a ...any) Verdict {
	return t.verdict(chaos.Status_STATUS_FAIL, format, a...)
}

// Skip builds a skipped verdict, snapshotting the steps recorded so far.
func (t *Target) Skip(format string, a ...any) Verdict {
	return t.verdict(chaos.Status_STATUS_SKIP, format, a...)
}

func (t *Target) verdict(st chaos.Status, format string, a ...any) Verdict {
	return Verdict{Status: st, Summary: fmt.Sprintf(format, a...), Steps: append([]string{}, t.steps...), set: true}
}

// ── observe ───────────────────────────────────────────────────────────────────

// HTTPReady returns the status code of a component's /ready endpoint (0 = unreachable).
func (t *Target) HTTPReady(ctx context.Context, component string) (int, error) {
	r, err := t.cli.HttpReady(ctx, &chaos.Component{Component: component})
	if err != nil {
		return 0, err
	}
	return int(r.GetCode()), nil
}

// LogLinesSince returns a component's log lines since the given time.
func (t *Target) LogLinesSince(ctx context.Context, component string, since time.Time) ([]string, error) {
	r, err := t.cli.LogLinesSince(ctx, &chaos.LogReq{Component: component, SinceUnixNanos: since.UnixNano()})
	if err != nil {
		return nil, err
	}
	return r.GetLines(), nil
}

// PodLogLinesSince returns ONE instance's log lines since the given time — the
// pod-scoped read for a replicated component, where the merged component read
// cannot attribute a line to an instance.
func (t *Target) PodLogLinesSince(ctx context.Context, component, pod string, since time.Time) ([]string, error) {
	r, err := t.cli.LogLinesSince(ctx, &chaos.LogReq{
		Component: component, Pod: pod, SinceUnixNanos: since.UnixNano(),
	})
	if err != nil {
		return nil, err
	}
	return r.GetLines(), nil
}

// Pods names a component's live instances (pods / scaled containers), so a scenario
// can address ONE instance of a replicated component.
func (t *Target) Pods(ctx context.Context, component string) ([]string, error) {
	r, err := t.cli.ListPods(ctx, &chaos.Component{Component: component})
	if err != nil {
		return nil, err
	}
	return r.GetPods(), nil
}

// PodStatus is one instance of a component: enough to tell a container that
// restarted in place (same UID, more restarts) from a pod its controller
// replaced (new UID).
type PodStatus struct {
	Name     string
	UID      string
	Restarts int32
	Ready    bool
	// Reason says why a pod that is not ready is stuck, when the platform
	// says: CrashLoopBackOff, FailedScheduling, a quota refusal. Empty from a
	// Target that does not report it.
	Reason string
}

// PodStatuses lists a component's pods with their UIDs and restart counts.
// A Target older than PodStatus returns none, which is an error here.
func (t *Target) PodStatuses(ctx context.Context, component string) ([]PodStatus, error) {
	r, err := t.cli.ListPods(ctx, &chaos.Component{Component: component})
	if err != nil {
		return nil, err
	}
	if len(r.GetStatuses()) != len(r.GetPods()) {
		return nil, fmt.Errorf("the Target reports no pod statuses for %s (an older Target?)", component)
	}
	out := make([]PodStatus, 0, len(r.GetStatuses()))
	for _, s := range r.GetStatuses() {
		out = append(out, PodStatus{
			Name: s.GetName(), UID: s.GetUid(), Restarts: s.GetRestarts(), Ready: s.GetReady(),
			Reason: s.GetReason(),
		})
	}
	return out, nil
}

// HTTPResponse is the outcome of Target.HTTPRequest.
type HTTPResponse struct {
	Headers map[string]string
	Body    []byte
	Code    int
}

// HTTPRequest issues a generic HTTP request to a component's surface (method ""
// defaults to GET host-side). Domain SDKs compose this into typed probes (e.g.
// read a metrics page, poll a REST resource) — the primitive stays domain-free.
func (t *Target) HTTPRequest(
	ctx context.Context, component, method, path string, headers map[string]string, body []byte,
) (HTTPResponse, error) {
	r, err := t.cli.HttpRequest(ctx, &chaos.HttpReq{
		Method: method, Component: component, Path: path, Headers: headers, Body: body,
	})
	if err != nil {
		return HTTPResponse{}, err
	}
	return HTTPResponse{Code: int(r.GetCode()), Headers: r.GetHeaders(), Body: r.GetBody()}, nil
}

// RedisScan returns the keys matching a glob pattern on the rig's Redis.
func (t *Target) RedisScan(ctx context.Context, pattern string) ([]string, error) {
	r, err := t.cli.RedisScan(ctx, &chaos.RedisPattern{Pattern: pattern})
	if err != nil {
		return nil, err
	}
	return r.GetKeys(), nil
}

// ── state seeding ───────────────────────────────────────────────────────────────

// RedisSet sets a string key on the rig's Redis. Domain SDKs compose this into
// typed seeders (e.g. write a settings entry) — the primitive stays domain-free.
func (t *Target) RedisSet(ctx context.Context, key, value string) error {
	_, err := t.cli.RedisSet(ctx, &chaos.RedisKV{Key: key, Value: value})
	return err
}

// RedisSAdd adds a member to a set (key = set, value = member) on the rig's Redis.
func (t *Target) RedisSAdd(ctx context.Context, set, member string) error {
	_, err := t.cli.RedisSAdd(ctx, &chaos.RedisKV{Key: set, Value: member})
	return err
}

// ProduceKafka produces one record to a topic on the rig's Kafka. Domain SDKs
// compose this into typed seeders (e.g. publish a trade or an order command) —
// the record's meaning lives in the scenario, never the host.
func (t *Target) ProduceKafka(ctx context.Context, topic, key string, value []byte, headers map[string]string) error {
	_, err := t.cli.ProduceKafka(ctx, &chaos.KafkaProduceReq{Topic: topic, Key: key, Value: value, Headers: headers})
	return err
}

// CreateTopics idempotently creates topics on the rig's Kafka (already-exists is
// not an error host-side).
//
// partitions and replicationFactor are range-checked rather than narrowed silently:
// the proto carries them as int32 and the host narrows the replication factor again
// to int16 for the Kafka admin call, so an out-of-range value would arrive as a
// wrapped — possibly negative — count instead of an error.
func (t *Target) CreateTopics(ctx context.Context, partitions, replicationFactor int, topics ...string) error {
	if partitions < 1 || partitions > math.MaxInt32 {
		return fmt.Errorf("partitions %d out of range (want 1-%d)", partitions, int32(math.MaxInt32))
	}
	if replicationFactor < 1 || replicationFactor > math.MaxInt16 {
		return fmt.Errorf("replicationFactor %d out of range (want 1-%d)", replicationFactor, math.MaxInt16)
	}
	_, err := t.cli.CreateTopics(ctx, &chaos.CreateTopicsReq{
		Topics: topics, Partitions: int32(partitions), ReplicationFactor: int32(replicationFactor),
	})
	return err
}

// DeleteTopics deletes topics on the rig's Kafka (unknown-topic is not an error
// host-side). The inverse of CreateTopics: it lets a scenario vanish one live
// topic under a component and assert the component detects the loss — the
// per-topic fault a network partition can't express, since a partition cuts
// every topic at once.
func (t *Target) DeleteTopics(ctx context.Context, topics ...string) error {
	_, err := t.cli.DeleteTopics(ctx, &chaos.DeleteTopicsReq{Topics: topics})
	return err
}

// ConsumeKafkaSince reports whether a record timestamped at or after since,
// whose value contains substr ("" matches any), arrives on topic within
// timeout. Records already on the topic count, so take since before the
// action whose record you expect. false after the timeout is an answer, not
// an error. timeout must be positive: the wire's zero means the host's
// default, which a scenario should not depend on.
func (t *Target) ConsumeKafkaSince(
	ctx context.Context, topic string, since time.Time, substr string, timeout time.Duration,
) (bool, error) {
	req, err := consumeRequest(topic, since, substr, timeout)
	if err != nil {
		return false, err
	}
	r, err := t.cli.ConsumeKafkaSince(ctx, req)
	if err != nil {
		return false, err
	}
	return r.GetValue(), nil
}

func consumeRequest(
	topic string,
	since time.Time,
	substr string,
	timeout time.Duration,
) (*chaos.KafkaConsumeReq, error) {
	if timeout < time.Millisecond {
		return nil, fmt.Errorf("timeout %s: want at least a millisecond", timeout)
	}
	return &chaos.KafkaConsumeReq{
		Topic: topic, SinceUnixNanos: since.UnixNano(), Substr: substr, TimeoutMs: timeout.Milliseconds(),
	}, nil
}

// KafkaBootstrap returns bootstrap servers this machine reaches, for a
// scenario that drives its own Kafka client. Against an in-cluster broker
// they are local port-forwards, and a client that then follows the metadata
// to the brokers' advertised names cannot reach them; the Target's own
// primitives can. TLS and SASL settings are not included.
func (t *Target) KafkaBootstrap(ctx context.Context) (string, error) {
	r, err := t.cli.KafkaBootstrap(ctx, &chaos.Empty{})
	if err != nil {
		return "", err
	}
	return r.GetValue(), nil
}

// ExecResult is the outcome of Target.Exec — the process exit code and captured
// output. A non-zero ExitCode is NOT an error; check it in the scenario.
type ExecResult struct {
	Stdout   []byte
	Stderr   []byte
	ExitCode int
}

// Exec runs argv inside a rig component (e.g. a CLI seed, or psql with SQL on
// stdin), returning its exit code + output. Generic: the command's meaning lives in
// the scenario, never the host. Only a spawn/transport failure returns err.
func (t *Target) Exec(ctx context.Context, component string, argv []string, stdin []byte) (ExecResult, error) {
	r, err := t.cli.Exec(ctx, &chaos.ExecReq{Component: component, Argv: argv, Stdin: stdin})
	if err != nil {
		return ExecResult{}, err
	}
	return ExecResult{ExitCode: int(r.GetExitCode()), Stdout: r.GetStdout(), Stderr: r.GetStderr()}, nil
}

// ── infra fault ───────────────────────────────────────────────────────────────

// HardKill ungracefully terminates a component (SIGKILL / force-delete pod).
func (t *Target) HardKill(ctx context.Context, component string) error {
	_, err := t.cli.HardKill(ctx, &chaos.Component{Component: component})
	return err
}

// GracefulStop drains a component (SIGTERM + grace period).
func (t *Target) GracefulStop(ctx context.Context, component string) error {
	_, err := t.cli.GracefulStop(ctx, &chaos.Component{Component: component})
	return err
}

// DeletePod faults ONE instance of a replicated component: graceful=false is a
// grace-0 SIGKILL (OOM/node-loss shape), graceful=true a default-grace delete
// (SIGTERM + drain). The Deployment recreates the pod, so this is also the
// per-instance restart primitive.
func (t *Target) DeletePod(ctx context.Context, component, pod string, graceful bool) error {
	_, err := t.cli.DeletePod(ctx, &chaos.DeletePodReq{Component: component, Pod: pod, Graceful: graceful})
	return err
}

// PodHTTPRequest is HTTPRequest addressed to ONE instance of a replicated
// component (the component address routes to whichever instance the service
// picks — useless for asking a SPECIFIC replica).
func (t *Target) PodHTTPRequest(
	ctx context.Context, component, pod, method, path string, headers map[string]string, body []byte,
) (HTTPResponse, error) {
	r, err := t.cli.HttpRequest(ctx, &chaos.HttpReq{
		Method: method, Component: component, Pod: pod, Path: path, Headers: headers, Body: body,
	})
	if err != nil {
		return HTTPResponse{}, err
	}
	return HTTPResponse{Code: int(r.GetCode()), Headers: r.GetHeaders(), Body: r.GetBody()}, nil
}

// Scale sets a component's replica count (0 = down, 1 = up). The count is
// range-checked because the proto narrows it to int32 — an out-of-range value would
// otherwise wrap into a different, possibly negative, replica count.
func (t *Target) Scale(ctx context.Context, component string, replicas int) error {
	if replicas < 0 || replicas > math.MaxInt32 {
		return fmt.Errorf("replicas %d out of range (want 0-%d)", replicas, int32(math.MaxInt32))
	}
	_, err := t.cli.Scale(ctx, &chaos.ScaleReq{Component: component, Replicas: int32(replicas)})
	return err
}

// ── composed waits (generic) ──────────────────────────────────────────────────

// WaitForReady polls a component's /ready until it returns code, or timeout.
func (t *Target) WaitForReady(ctx context.Context, component string, code int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if c, err := t.HTTPReady(ctx, component); err == nil && c == code {
			return true
		}
		if !sleep(ctx, 2*time.Second) {
			return false
		}
	}
	return false
}

// WaitForLog polls a component's logs (since the call) until a line contains
// needle, or timeout. Returns whether found and the last batch of lines read.
func (t *Target) WaitForLog(
	ctx context.Context, component, needle string, timeout time.Duration,
) (bool, []string) {
	since := time.Now()
	deadline := since.Add(timeout)
	var lines []string
	for time.Now().Before(deadline) {
		if got, err := t.LogLinesSince(ctx, component, since); err == nil {
			lines = got
		}
		if LinesContain(lines, needle) {
			return true, lines
		}
		if !sleep(ctx, 3*time.Second) {
			return false, lines
		}
	}
	return false, lines
}

// LinesContain reports whether any line contains needle (case-insensitive).
func LinesContain(lines []string, needle string) bool {
	n := strings.ToLower(needle)
	for _, l := range lines {
		if strings.Contains(strings.ToLower(l), n) {
			return true
		}
	}
	return false
}

// sleep waits d or until ctx is done; returns false if ctx was canceled.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// ── extensions ────────────────────────────────────────────────────────────────

// Ext routes a named operation to a loaded extension plugin via the host
// (Target.Ext). The payload is opaque end to end — the scenario and the
// extension agree on the encoding; the host never reads it.
func (t *Target) Ext(ctx context.Context, op string, payload []byte) ([]byte, error) {
	resp, err := t.cli.Ext(ctx, &chaos.ExtReq{Op: op, Payload: payload})
	if err != nil {
		return nil, err
	}
	return resp.GetPayload(), nil
}

// WipePaths deletes the given paths' contents inside a component — the generic
// "lose this state" primitive (a message store that must not survive a crash).
func (t *Target) WipePaths(ctx context.Context, component string, paths []string) error {
	_, err := t.cli.WipePaths(ctx, &chaos.WipeReq{Component: component, Paths: paths})
	return err
}

// NewClientTarget wraps an established Target connection for callers OUTSIDE a
// run stream — extension plugins composing primitives. Step/Log events are
// discarded (there is no stream to carry them) and no run params exist.
func NewClientTarget(conn grpc.ClientConnInterface) *Target {
	return &Target{cli: chaos.NewTargetClient(conn), emit: func(*chaos.RunEvent) {}}
}
