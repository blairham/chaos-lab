// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package environment

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/docker"
	"github.com/blairham/cluster-providers/runtime"
	"github.com/blairham/stack-spec/backends"
	"github.com/blairham/stack-spec/engine"
	"github.com/blairham/stack-spec/stack"

	"github.com/blairham/chaos-lab/internal/dockertarget"
	"github.com/blairham/chaos-lab/pkg/chaos"
	"github.com/blairham/chaos-lab/pkg/host"
	"github.com/blairham/chaos-lab/sdk/go/stackrender"
)

// Provider is a backend as the runner's environment provider. Provision
// brings the backend's cluster up through the runtime, deploys the
// scenario's stack with the backend's engine and describes it; Teardown
// removes the stack and, only when this run created them, the cluster and
// its host. A cluster, host or add-on that existed before the run is never
// deleted.
type Provider struct {
	sink      host.Sink
	rt        *Runtime
	resolved  *backends.Resolved
	runs      map[string]*run
	block     Block
	attachRef engine.Ref
	// attachDir and attachFiles are the stack files an attach reads its
	// components from (HTTP port, ready path), absolute.
	attachDir   string
	attachFiles []string
	label       string
	sinkMu      sync.Mutex
	mu          sync.Mutex
}

// run is what Provision made for one run id, for Teardown.
type run struct {
	env *runtime.Env
	eng engine.Engine
	ref engine.Ref
	// dir holds the descriptor's kubeconfig.
	dir string
	// desc is the descriptor this run's environment was described as.
	desc *chaos.EnvironmentDescriptor
	// deployed says the engine was asked to bring the stack up.
	deployed bool
}

// NewProvider returns the provider for a resolved backend.
func NewProvider(rt *Runtime, res *backends.Resolved) (*Provider, error) {
	b := Block{}
	if v, ok := res.Blocks[BlockName].(*Block); ok && v != nil {
		b = *v
	}
	if b.Cluster == "" {
		b.Cluster = DefaultCluster
		if res.Session.Value == backends.SessionDocker {
			b.Cluster = dockerDaemonName(res)
		}
	}
	return &Provider{rt: rt, resolved: res, block: b, label: backendLabel(res), runs: map[string]*run{}}, nil
}

// dockerDaemonName is the name a docker provider's daemon answers to: its
// options' name, else the provider's default. The provider finds only that
// name and never creates one, so chaos-lab's own default would not be found.
func dockerDaemonName(res *backends.Resolved) string {
	if o, ok := res.ProviderOptions.Value.(*docker.Options); ok && o != nil && o.Name != "" {
		return o.Name
	}
	return docker.DefaultName()
}

// WithAttach names the environment Attach describes: ref.Name is the name
// it was brought up under (kind-compose's project, k8s-rigging's ref).
func (p *Provider) WithAttach(ref engine.Ref) *Provider {
	p.attachRef = ref
	return p
}

// WithAttachStack gives Attach the stack files the environment was brought
// up from (absolute, under workDir), for what the engine cannot report: each
// service's HTTP port and ready path. Nothing is deployed from them.
func (p *Provider) WithAttachStack(workDir string, files []string) *Provider {
	p.attachDir, p.attachFiles = workDir, files
	return p
}

// Progress is the runtime's progress function: each event goes to the sink
// of the call in flight.
func (p *Provider) Progress(e cluster.Event) {
	if e.Message == "" || e.Done {
		return
	}
	p.step(e.Message)
}

func (p *Provider) step(msg string) {
	p.sinkMu.Lock()
	s := p.sink
	p.sinkMu.Unlock()
	if s != nil {
		s.Step(msg)
	}
}

func (p *Provider) setSink(s host.Sink) func() {
	p.sinkMu.Lock()
	p.sink = s
	p.sinkMu.Unlock()
	return func() {
		p.sinkMu.Lock()
		p.sink = nil
		p.sinkMu.Unlock()
	}
}

// Label is the backend as the run record names it.
func (p *Provider) Label() string { return p.label }

// Info names the backend's provider, and the capabilities its add-ons, or
// a Prometheus its block names, can give an environment.
func (p *Provider) Info(context.Context) (*host.ProviderInfo, error) {
	var caps []string
	add := func(cs ...string) {
		for _, c := range cs {
			if !slices.Contains(caps, c) {
				caps = append(caps, c)
			}
		}
	}
	for _, a := range p.resolved.Addons {
		add(AddonCapabilities[a.Name]...)
	}
	if p.block.Prometheus != "" {
		add(chaos.CapContainerUsage)
	}
	if p.docker() {
		// What the docker Target may detect; it says once it is up.
		add(dockertarget.BuiltinCaps...)
		for _, c := range dockertarget.DetectedCaps {
			if !p.block.Docker.helpersOff() || !slices.Contains(dockertarget.HelperCaps, c) {
				add(c)
			}
		}
	}
	return &host.ProviderInfo{
		Name:         p.resolved.Provider.Value,
		Capabilities: caps,
		CanProvision: true,
		CanAttach:    p.attachRef.Name != "",
	}, nil
}

// backend is the runtime's view of the resolved backend.
func (p *Provider) backend() runtime.Backend {
	return runtime.Backend{Resolved: p.resolved, Name: p.block.Cluster, Host: p.block.Host}
}

// Provision brings the backend up, deploys the scenario's stack as req.RunID
// and describes it.
func (p *Provider) Provision(
	ctx context.Context, req *host.ProvisionRequest, sink host.Sink,
) (*chaos.EnvironmentDescriptor, error) {
	defer p.setSink(sink)()
	st, components, err := render(ctx, req)
	if err != nil {
		return nil, err
	}
	eng, err := p.engine(ctx)
	if err != nil {
		return nil, err
	}
	r := &run{eng: eng, ref: engine.Ref{Name: req.RunID, Owner: Owner}}
	p.mu.Lock()
	p.runs[req.RunID] = r
	p.mu.Unlock()

	if p.docker() {
		p.step(fmt.Sprintf("bringing up backend %s (the provider's docker daemon)", p.label))
	} else {
		p.step(fmt.Sprintf("bringing up backend %s (cluster %s)", p.label, p.block.Cluster))
	}
	env, err := p.rt.Up(ctx, p.backend())
	if err != nil {
		return nil, fmt.Errorf("backend %s: %w", p.label, err)
	}
	r.env = env
	if cerr := eng.Check(ctx, st, env.Session); cerr != nil {
		return nil, cerr
	}
	p.step(fmt.Sprintf("deploying %d services with %s", len(st.Services), eng.Name()))
	r.deployed = true
	if _, err = eng.Up(ctx, st, env.Session, r.ref, engine.UpOptions{Events: p.events()}); err != nil {
		return nil, fmt.Errorf("deploy: %w", err)
	}
	if r.dir, err = os.MkdirTemp("", "chaos-lab-env-"); err != nil {
		return nil, err
	}
	return p.describe(ctx, r, describeInput{
		env: env, eng: eng, ref: r.ref, dir: r.dir, label: p.label, components: components,
		prometheus: p.block.Prometheus,
	})
}

// Attach describes the environment WithAttach named on the backend's
// cluster, which must already exist. Nothing is created or installed, and
// nothing is ever torn down after it.
func (p *Provider) Attach(ctx context.Context) (*chaos.EnvironmentDescriptor, error) {
	if p.attachRef.Name == "" {
		return nil, errors.New("attach to a backend needs the environment's name (-attach-name)")
	}
	var components map[string]stackrender.Component
	if len(p.attachFiles) > 0 {
		st, lerr := loadFiles(ctx, p.attachDir, p.attachFiles)
		if lerr != nil {
			return nil, lerr
		}
		components = fileComponents(st)
	}
	eng, err := p.engine(ctx)
	if err != nil {
		return nil, err
	}
	env, err := p.rt.Attach(ctx, p.backend())
	if err != nil {
		return nil, fmt.Errorf("backend %s: %w", p.label, err)
	}
	dir, err := os.MkdirTemp("", "chaos-lab-env-")
	if err != nil {
		return nil, errors.Join(err, env.Close())
	}
	r := &run{env: env, eng: eng, ref: p.attachRef, dir: dir}
	p.mu.Lock()
	p.runs[""] = r
	p.mu.Unlock()
	return p.describe(ctx, r, describeInput{
		env: env, eng: eng, ref: p.attachRef, dir: dir, label: p.label, components: components,
		prometheus: p.block.Prometheus,
	})
}

// describe describes a run's environment, by its session's kind, and
// remembers the descriptor for DockerServices.
func (p *Provider) describe(ctx context.Context, r *run, in describeInput) (*chaos.EnvironmentDescriptor, error) {
	var desc *chaos.EnvironmentDescriptor
	var err error
	if p.docker() {
		desc, err = describeDocker(ctx, in, p.block.Docker.helpersOff())
	} else {
		desc, err = describe(ctx, in)
	}
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	r.desc = desc
	p.mu.Unlock()
	return desc, nil
}

// docker is whether the backend's provider makes docker sessions.
func (p *Provider) docker() bool { return p.resolved.Session.Value == backends.SessionDocker }

// DockerServices is the engine's service operations for the environment
// env describes, for the docker Target: nil when no run of this provider
// described it.
func (p *Provider) DockerServices(env *chaos.EnvironmentDescriptor) dockertarget.Services {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, r := range p.runs {
		if r.desc == env && r.env != nil {
			return dockerServices{eng: r.eng, sess: r.env.Session, ref: r.ref}
		}
	}
	return nil
}

// Teardown removes what Provision made for runID: the stack, then the
// cluster and its host when this run created them. Add-ons are left on a
// cluster that is kept: one that was there before the run must stay, and
// the run cannot tell the two apart.
func (p *Provider) Teardown(ctx context.Context, runID string, sink host.Sink) error {
	defer p.setSink(sink)()
	p.step("tearing down environment " + runID)
	p.mu.Lock()
	r := p.runs[runID]
	delete(p.runs, runID)
	p.mu.Unlock()
	if r == nil {
		return nil
	}
	defer removeDir(r.dir)
	if r.env == nil {
		// The runtime failed before it had a session. What it made, if
		// anything, stays for a later run on the same backend.
		return nil
	}
	var errs []error
	if r.deployed {
		if err := r.eng.Down(ctx, r.env.Session, r.ref, engine.DownOptions{Events: p.events()}); err != nil {
			errs = append(errs, fmt.Errorf("remove the stack: %w", err))
		}
	}
	d := downFor(r.env.Info, r.env.HostInfo)
	if d.Delete {
		p.step("deleting cluster " + p.block.Cluster + ", which this run created")
	} else if len(r.env.Installed) > 0 {
		p.step(fmt.Sprintf("uninstalling %s, which this run installed", strings.Join(r.env.Installed, ", ")))
	}
	if err := r.env.Down(ctx, d); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// downFor is what a run's teardown removes from its cluster and host: each
// only when this run's Up created it. On a cluster that is kept, the
// add-ons this run installed are uninstalled, last first, and any that were
// there before the run are left alone (the runtime's Env.Installed); on a
// deleted cluster they go with it.
func downFor(info, hostInfo *cluster.Info) runtime.Down {
	d := runtime.Down{
		Delete:     info != nil && info.Created,
		DeleteHost: hostInfo != nil && hostInfo.Created,
	}
	d.UninstallInstalled = !d.Delete
	return d
}

// Close releases an attached environment's session and files. It removes
// nothing from the cluster.
func (p *Provider) Close() error {
	p.mu.Lock()
	r := p.runs[""]
	delete(p.runs, "")
	p.mu.Unlock()
	if r == nil {
		return nil
	}
	removeDir(r.dir)
	return r.env.Close()
}

// engine opens the backend's engine with its options.
func (p *Provider) engine(ctx context.Context) (engine.Engine, error) {
	name := p.resolved.Engine.Value
	d, err := p.rt.Engine(ctx, name)
	if err != nil {
		return nil, err
	}
	return d.Open(p.resolved.EngineOptions.Value)
}

// events forwards an engine's progress to the sink in flight.
func (p *Provider) events() engine.EventSink {
	return engine.EventFunc(func(e engine.Event) {
		if e.Message == "" {
			return
		}
		if e.Service != "" {
			p.step(e.Service + ": " + e.Message)
			return
		}
		p.step(e.Message)
	})
}

// render is the stack a run deploys: the scenario's stack files with its
// overrides laid over them, or else its declared Stack rendered.
func render(
	ctx context.Context, req *host.ProvisionRequest,
) (*stack.Stack, map[string]stackrender.Component, error) {
	if len(req.EnvironmentFiles) > 0 {
		st, err := loadFiles(ctx, req.WorkDir, req.EnvironmentFiles)
		if err != nil {
			return nil, nil, err
		}
		if req.Stack != nil {
			if err := stackrender.Overlay(st, req.Stack); err != nil {
				return nil, nil, err
			}
		}
		return st, fileComponents(st), nil
	}
	if req.Stack == nil || len(req.Stack.GetComponents()) == 0 {
		return nil, nil, errors.New("the scenario declares no environment: give it a Stack or stack files, " +
			"or -attach to one that exists")
	}
	res, err := stackrender.Render(req.Stack, stackrender.Options{BaseDir: req.WorkDir, Name: req.RunID})
	if err != nil {
		return nil, nil, err
	}
	return res.Stack, res.Components, nil
}

// fileComponents is what the host's HTTP primitives use of a stack file's
// services: a service probed over HTTP is reached on its probe's port and
// polled at its probe's path, so HttpReady asks what the cluster asks.
func fileComponents(st *stack.Stack) map[string]stackrender.Component {
	out := map[string]stackrender.Component{}
	for name, svc := range st.Services {
		if svc.Readiness == nil || svc.Readiness.HTTP == nil {
			continue
		}
		port, ok := portNumber(svc, svc.Readiness.HTTP.Port)
		if !ok {
			continue
		}
		path := svc.Readiness.HTTP.Path
		if path == "" {
			path = "/"
		}
		out[name] = stackrender.Component{HTTPPort: port, ReadyPath: path}
	}
	return out
}

// portNumber is a probe's port: a number, or the name of one of svc's ports.
func portNumber(svc stack.Service, p string) (int32, bool) {
	if n, err := strconv.ParseInt(p, 10, 32); err == nil {
		return int32(n), true
	}
	for _, sp := range svc.Ports {
		if sp.Name == p {
			return int32(sp.Container), true //nolint:gosec // a port number
		}
	}
	return 0, false
}

// loadFiles loads and validates stack files, each relative to workDir.
func loadFiles(ctx context.Context, workDir string, files []string) (*stack.Stack, error) {
	rel := make([]string, 0, len(files))
	for _, f := range files {
		r, err := filepath.Rel(workDir, f)
		if err != nil || !filepath.IsLocal(r) {
			return nil, fmt.Errorf("stack file %s is outside the work dir %s", f, workDir)
		}
		rel = append(rel, filepath.ToSlash(r))
	}
	st, err := stack.Load(ctx, stack.LoadOptions{Root: os.DirFS(workDir), Files: rel})
	if err != nil {
		return nil, err
	}
	if err := stack.Validate(st); err != nil {
		return nil, err
	}
	return st, nil
}

func removeDir(dir string) {
	if dir != "" {
		//nolint:errcheck // a temp dir of ours; nothing to do if it lingers
		_ = os.RemoveAll(dir)
	}
}

// backendLabel names a resolved backend: its name, else its provider.
func backendLabel(res *backends.Resolved) string {
	if res.Backend.Value != "" {
		return res.Backend.Value
	}
	return res.Provider.Value
}
