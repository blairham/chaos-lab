// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package bridge is the go-plugin bridge that lets a NON-Go process (.NET, Node,
// Python) act as a scenario plugin.
//
// The host discovers and drives a bridge over hashicorp/go-plugin exactly like a
// native Go plugin. The bridge launches the external process its manifest
// describes and forwards the Scenario service to it over plain gRPC. The
// external child dials the host's Target socket (RunRequest.target_endpoint)
// directly, so the bridge is a pure Scenario proxy: no go-plugin internals
// (handshake, broker, mTLS, yamux) ever cross the language boundary. A non-Go
// author implements only chaos.proto: serve Scenario, dial Target.
//
// Any Go binary can be a bridge. chaos-lab-exec-scenario is one; a tool that
// embeds the host can be its own by calling ServeIfRequested first thing in
// main, and pointing its Manager at itself (host.BridgeSelf). Copied to
// bin/plugins/<name>-scenario beside a <name>-scenario.json manifest, such a
// binary serves that manifest's child.
package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	hclog "github.com/hashicorp/go-hclog"
	goplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/blairham/chaos-lab/internal/logging"
	"github.com/blairham/chaos-lab/pkg/chaos"
	"github.com/blairham/chaos-lab/sdk/go/hostwatch"
)

// manifest describes the external child process this bridge fronts.
type manifest struct {
	Env     map[string]string `json:"env,omitempty"`
	Name    string            `json:"name"`
	Dir     string            `json:"dir,omitempty"`
	Command []string          `json:"command"`
}

// ManifestEnv names the manifest a host hands a bridge it launches.
const ManifestEnv = "CHAOSLAB_PLUGIN_MANIFEST"

// Options configures Serve.
type Options struct {
	// Handler receives the bridge's own log lines; they must not go to stdout,
	// which carries the go-plugin handshake. Nil is a stderr handler at the
	// level $CHAOS_LAB_LOG_LEVEL sets.
	Handler slog.Handler
	// Manifest is the manifest's path. Empty is $CHAOSLAB_PLUGIN_MANIFEST,
	// else this executable's path plus ".json".
	Manifest string
}

// Requested reports whether this process was started as a bridge: a host set
// the scenario plugin's handshake cookie, and a manifest resolves (the one
// opts or $CHAOSLAB_PLUGIN_MANIFEST names, or one beside this executable).
func Requested(opts Options) bool {
	if os.Getenv(chaos.Handshake.MagicCookieKey) != chaos.Handshake.MagicCookieValue {
		return false
	}
	path, err := manifestPath(opts)
	if err != nil {
		return false
	}
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

// ServeIfRequested serves as a bridge and exits when Requested, and returns at
// once otherwise. A binary that embeds the host calls it first thing in main.
func ServeIfRequested(opts Options) {
	if !Requested(opts) {
		return
	}
	if err := Serve(opts); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

// Serve runs the bridge until the host is done with it. It owns the process
// while it runs: it watches for the host's death and exits on it, and it
// handles SIGINT and SIGTERM by killing the child and exiting. An error means
// it never served; it has been logged.
func Serve(opts Options) error {
	h := opts.Handler
	if h == nil {
		h = logging.Handler(os.Stderr)
	}
	log := slog.New(h)
	// A host killed without shutting the bridge down (SIGKILL) must not leave it,
	// or the child it launched, running: from here on, a host gone is an exit,
	// and once the child is launched, the exit kills it first.
	hostwatch.Start()

	mf, err := loadManifest(opts)
	if err != nil {
		log.Error("load manifest", "err", err)
		return err
	}

	// Socket the child serves its Scenario service on (created 0700).
	dir, err := os.MkdirTemp(os.Getenv("XDG_RUNTIME_DIR"), "chaoslab-child-")
	if err != nil {
		log.Error("temp dir", "err", err)
		return err
	}
	sock := filepath.Join(dir, "scenario.sock")

	// Announce the launch up front — this line streams to the host's loading view, so a
	// slow bridged child (e.g. a .NET cold start) shows what's happening instead of a
	// silent spinner.
	log.Debug("launching scenario child", "command", strings.Join(mf.Command, " "), "dir", mf.Dir)
	child, err := launchChild(mf, sock)
	if err != nil {
		//nolint:errcheck,gosec // best effort on the way out; dir is our own temp dir
		_ = os.RemoveAll(dir)
		log.Error("launch child", "command", mf.Command, "err", err)
		return err
	}
	cleanup := func() {
		killChild(child)
		//nolint:errcheck,gosec // best effort on the way out; dir is our own temp dir
		_ = os.RemoveAll(dir)
	}
	// The host SIGKILLs us on shutdown; best-effort kill the child group on signals too.
	go reapOnSignal(cleanup)
	hostwatch.OnGone(func(context.Context) { cleanup() })

	// Watch the child, so a child that dies before it serves (bad command, a crash
	// at import) fails the dial at once instead of costing the full ready timeout.
	exited := make(chan error, 1)
	go func() { exited <- child.Wait() }()

	client, err := dialChild(log, sock, exited, childReadyTimeout)
	if err != nil {
		cleanup()
		log.Error("connect to child", "err", err)
		return err
	}
	log.Debug("bridge ready", "name", mf.Name, "command", mf.Command)

	goplugin.Serve(&goplugin.ServeConfig{
		HandshakeConfig: chaos.Handshake,
		Plugins: map[string]goplugin.Plugin{
			chaos.DispenseKey: &chaos.ScenarioPlugin{Impl: &forwarder{child: client}},
		},
		GRPCServer: hostwatch.GRPCServer,
		Logger:     hclog.New(&hclog.LoggerOptions{Name: "bridge", Output: os.Stderr, Level: hclog.Warn}),
	})

	cleanup()
	return nil
}

// manifestPath is opts.Manifest, else $CHAOSLAB_PLUGIN_MANIFEST, else
// "<this-binary>.json".
func manifestPath(opts Options) (string, error) {
	if opts.Manifest != "" {
		return opts.Manifest, nil
	}
	if p := os.Getenv(ManifestEnv); p != "" {
		return p, nil
	}
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("locate executable: %w", err)
	}
	return exe + ".json", nil
}

func loadManifest(opts Options) (manifest, error) {
	path, err := manifestPath(opts)
	if err != nil {
		return manifest{}, err
	}
	b, err := os.ReadFile(path) //nolint:gosec // the manifest the host wrote for this bridge
	if err != nil {
		return manifest{}, fmt.Errorf("read manifest %s: %w", path, err)
	}
	var mf manifest
	if err := json.Unmarshal(b, &mf); err != nil {
		return manifest{}, fmt.Errorf("parse manifest %s: %w", path, err)
	}
	if len(mf.Command) == 0 {
		return manifest{}, fmt.Errorf("manifest %s has empty command", path)
	}
	return mf, nil
}

func launchChild(mf manifest, sock string) (*exec.Cmd, error) {
	//nolint:gosec,noctx // a trusted sidecar manifest; the child lives as long as the bridge, which kills it
	cmd := exec.Command(mf.Command[0], mf.Command[1:]...)
	cmd.Env = childEnv(os.Environ(), sock, mf.Env)
	cmd.Dir = mf.Dir
	// Route the child's stdout to OUR stderr: our stdout is reserved for the
	// go-plugin handshake, and a chatty child must never corrupt it.
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // own process group, so we can kill the tree
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return cmd, nil
}

// childEnv is the child's environment: ours, minus the go-plugin handshake
// variables the host set for THIS process (the magic cookies and every PLUGIN_*
// knob), plus the socket, this process's pid as the child's host (so a child
// started through a wrapper such as `dotnet run` still sees the bridge go; see
// hostwatch.HostPIDEnv), and the manifest's env. The child is not a go-plugin
// plugin, and a cookie it inherited would make any go-plugin binary it runs, or a
// Go-SDK child started without the socket, try to handshake with a host that is
// not there.
func childEnv(environ []string, sock string, extra map[string]string) []string {
	out := make([]string, 0, len(environ)+1+len(extra))
	for _, kv := range environ {
		k, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(k, "PLUGIN_") || k == hostwatch.HostPIDEnv ||
			k == chaos.Handshake.MagicCookieKey || k == chaos.ExtensionHandshake.MagicCookieKey {
			continue
		}
		out = append(out, kv)
	}
	out = append(out, "CHAOSLAB_SCENARIO_SOCKET="+sock, hostwatch.HostPIDEnv+"="+strconv.Itoa(os.Getpid()))
	for k, v := range extra {
		out = append(out, k+"="+v)
	}
	return out
}

// errChildExited is returned by dialChild when the child process ends before it
// serves.
var errChildExited = errors.New("scenario child exited before it was ready")

// childReadyTimeout bounds the wait for the child to bind + serve. Generous because a
// non-Go child (e.g. a .NET scenario) can have a slow cold start: first-run JIT plus
// assembly load, worse when the box is under heavy build load. The host's
// bridgeStartTimeout (pkg/host/specs.go) must exceed it.
const childReadyTimeout = 120 * time.Second

// dialChild waits until the child serves List, the child exits (exited
// receives its Wait result), or timeout passes.
func dialChild(
	log *slog.Logger,
	sock string,
	exited <-chan error,
	timeout time.Duration,
) (chaos.ScenarioClient, error) {
	conn, err := grpc.NewClient("unix://"+sock, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, err
	}
	client := chaos.NewScenarioClient(conn)

	// A heartbeat every few seconds streams to the host's loading view so the wait is
	// visible, not a blind hang.
	start := time.Now()
	deadline := start.Add(timeout)
	nextBeat := 3 * time.Second
	for {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_, err = client.List(ctx, &chaos.Empty{})
		cancel()
		if err == nil {
			log.Debug("scenario child ready", "after", time.Since(start).Truncate(time.Second).String())
			return client, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("child did not become ready within %s: %w", timeout, err)
		}
		if elapsed := time.Since(start); elapsed >= nextBeat {
			log.Info("waiting for scenario child to register…",
				"elapsed", elapsed.Truncate(time.Second).String(), "timeout", timeout.String())
			nextBeat += 3 * time.Second
		}
		select {
		case werr := <-exited:
			return nil, fmt.Errorf("%w (%w): last dial error: %w", errChildExited, werr, err)
		case <-time.After(150 * time.Millisecond):
		}
	}
}

func killChild(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) //nolint:errcheck // the group may be gone already
}

func reapOnSignal(cleanup func()) {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM)
	<-ch
	cleanup()
	os.Exit(0)
}

// forwarder implements chaos.ScenarioServer by relaying to the child's gRPC client.
type forwarder struct {
	chaos.UnimplementedScenarioServer
	child chaos.ScenarioClient
}

func (f *forwarder) List(ctx context.Context, e *chaos.Empty) (*chaos.ScenarioList, error) {
	return f.child.List(ctx, e)
}

func (f *forwarder) Describe(ctx context.Context, r *chaos.DescribeRequest) (*chaos.ScenarioInfo, error) {
	return f.child.Describe(ctx, r)
}

func (f *forwarder) Run(req *chaos.RunRequest, host grpc.ServerStreamingServer[chaos.RunEvent]) error {
	// Forward the RunRequest unchanged — the child dials target_endpoint itself.
	childStream, err := f.child.Run(host.Context(), req)
	if err != nil {
		return err
	}
	for {
		ev, recvErr := childStream.Recv()
		if errors.Is(recvErr, io.EOF) {
			return nil
		}
		if recvErr != nil {
			return recvErr
		}
		if sendErr := host.Send(ev); sendErr != nil {
			return sendErr
		}
	}
}
