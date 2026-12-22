// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package host

// Environment providers: the host's side of the Environment service.
//
// A provider is a "<name>-provider" binary (go-plugin, dispense key
// "environment") that stands up, describes and tears down the environment a
// scenario runs against. Unlike scenarios and extensions, providers are not all
// spawned at discovery: a run uses exactly one, named on the command line, so
// only that one is started.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	goplugin "github.com/hashicorp/go-plugin"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// providerSuffix is the filename convention for provider binaries, e.g.
// "kind-compose-provider".
const providerSuffix = "-provider"

// Provider is the host's view of an environment provider.
type Provider interface {
	Info(ctx context.Context) (*chaos.ProviderInfo, error)
	// Provision streams the provider's progress to sink and returns the
	// descriptor from its final `ready` event.
	Provision(ctx context.Context, req *chaos.ProvisionRequest, sink Sink) (*chaos.EnvironmentDescriptor, error)
	Attach(ctx context.Context, options map[string]string) (*chaos.EnvironmentDescriptor, error)
	Teardown(ctx context.Context, req *chaos.TeardownRequest, sink Sink) error
}

// grpcProvider adapts a dispensed EnvironmentClient to Provider.
type grpcProvider struct {
	c chaos.EnvironmentClient
}

// NewGRPCProvider wraps an EnvironmentClient.
func NewGRPCProvider(c chaos.EnvironmentClient) Provider { return &grpcProvider{c: c} }

func (p *grpcProvider) Info(ctx context.Context) (*chaos.ProviderInfo, error) {
	return p.c.DescribeProvider(ctx, &chaos.Empty{})
}

func (p *grpcProvider) Provision(
	ctx context.Context, req *chaos.ProvisionRequest, sink Sink,
) (*chaos.EnvironmentDescriptor, error) {
	stream, err := p.c.Provision(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("provision: %w", err)
	}
	env, err := drainProvision(stream, sink)
	if err != nil {
		return nil, fmt.Errorf("provision: %w", err)
	}
	if env == nil {
		return nil, errors.New("provision: the provider finished without describing an environment")
	}
	return env, nil
}

func (p *grpcProvider) Attach(ctx context.Context, options map[string]string) (*chaos.EnvironmentDescriptor, error) {
	env, err := p.c.Attach(ctx, &chaos.AttachRequest{Options: options})
	if err != nil {
		return nil, fmt.Errorf("attach: %w", err)
	}
	return env, nil
}

func (p *grpcProvider) Teardown(ctx context.Context, req *chaos.TeardownRequest, sink Sink) error {
	stream, err := p.c.Teardown(ctx, req)
	if err != nil {
		return fmt.Errorf("teardown: %w", err)
	}
	if _, err := drainProvision(stream, sink); err != nil {
		return fmt.Errorf("teardown: %w", err)
	}
	return nil
}

type provisionStream interface {
	Recv() (*chaos.ProvisionEvent, error)
}

// drainProvision forwards a provider's progress to sink and returns the last
// `ready` descriptor it sent (nil if none).
func drainProvision(stream provisionStream, sink Sink) (*chaos.EnvironmentDescriptor, error) {
	var env *chaos.EnvironmentDescriptor
	for {
		ev, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return env, nil
		}
		if err != nil {
			return nil, err
		}
		switch k := ev.GetKind().(type) {
		case *chaos.ProvisionEvent_Step:
			note(sink, k.Step.GetText())
		case *chaos.ProvisionEvent_Log:
			if sink != nil {
				sink.Log(k.Log.GetComponent(), k.Log.GetLine())
			}
		case *chaos.ProvisionEvent_Ready:
			env = k.Ready
		}
	}
}

// LoadedProvider is a running provider subprocess.
type LoadedProvider struct {
	Provider
	client  *goplugin.Client
	proc    *providerProcess
	BinName string
	Path    string
}

func (l *LoadedProvider) exited() <-chan struct{} { return l.proc.done }

func (l *LoadedProvider) exitStatus() string { return l.proc.status }

// Close kills the provider subprocess.
func (l *LoadedProvider) Close() {
	if l.client != nil {
		l.client.Kill()
	}
}

// SetProviderLookup makes FindProvider ask lookup first. A lookup that
// handles a name (the plugin registry, for a provider the project requires)
// decides it, error and all; one that does not leaves it to the plugin dir,
// then to the fallback.
func (m *Manager) SetProviderLookup(lookup func(name string) (path string, handled bool, err error)) {
	m.lookup = lookup
}

// SetProviderFallback makes FindProvider ask fallback for a provider neither
// the lookup nor the plugin dir has: the plugin registry, which resolves it
// the way Terraform resolves a provider a configuration does not declare.
func (m *Manager) SetProviderFallback(fallback func(name string) (path string, err error)) {
	m.fallback = fallback
}

// SetProviderEnv adds env to every provider process's environment.
func (m *Manager) SetProviderEnv(env []string) { m.providerEnv = env }

// FindProvider resolves a provider name to its binary: from the lookup when
// one is set and handles the name, else "<name>-provider" in the plugin dir,
// else from the fallback when one is set. PATH is never searched: a provider
// is downloaded, or linked with `chaos-lab dev link`, never installed beside
// chaos-lab. A name containing a path separator is used as a path.
func (m *Manager) FindProvider(name string) (string, error) {
	if filepath.Base(name) != name {
		return name, nil
	}
	if m.lookup != nil {
		p, handled, err := m.lookup(name)
		if handled {
			if err != nil {
				return "", fmt.Errorf("provider %q: %w", name, err)
			}
			return p, nil
		}
	}
	bin := name + providerSuffix
	if p := filepath.Join(m.dir, bin); isExecutable(p) {
		return p, nil
	}
	if m.fallback != nil {
		p, err := m.fallback(name)
		if err != nil {
			return "", fmt.Errorf("provider %q not found: no %s in %s, and from the registry: %w", name, bin, m.dir, err)
		}
		return p, nil
	}
	return "", fmt.Errorf("provider %q not found: no %s in %s", name, bin, m.dir)
}

// LoadProvider starts the named provider and dispenses its Environment client.
// The caller closes it.
func (m *Manager) LoadProvider(name string) (*LoadedProvider, error) {
	path, err := m.FindProvider(name)
	if err != nil {
		return nil, err
	}
	// With a runner, go-plugin makes the directory for the provider's socket.
	sockBase, err := targetSocketBase()
	if err != nil {
		return nil, err
	}
	var proc *providerProcess
	client := goplugin.NewClient(&goplugin.ClientConfig{
		HandshakeConfig:  chaos.ProviderHandshake,
		Plugins:          chaos.ProviderPluginMap,
		RunnerFunc:       providerRunner(path, m.providerEnv, func(p *providerProcess) { proc = p }),
		UnixSocketConfig: &goplugin.UnixSocketConfig{TempDir: sockBase},
		AllowedProtocols: []goplugin.Protocol{goplugin.ProtocolGRPC},
		Logger:           hclogAdapter(),
		Stderr:           m.stderr,
	})
	rpcClient, err := client.Client()
	if err != nil {
		client.Kill()
		return nil, fmt.Errorf("provider %s: connect: %w", name, err)
	}
	m.track(client)
	raw, err := rpcClient.Dispense(chaos.ProviderDispenseKey)
	if err != nil {
		client.Kill()
		return nil, fmt.Errorf("provider %s: dispense: %w", name, err)
	}
	ec, ok := raw.(chaos.EnvironmentClient)
	if !ok {
		client.Kill()
		return nil, fmt.Errorf("provider %s does not implement Environment", name)
	}
	return &LoadedProvider{
		Provider: NewGRPCProvider(ec), BinName: filepath.Base(path), Path: path, client: client, proc: proc,
	}, nil
}

func isExecutable(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir() && st.Mode()&0o111 != 0
}

// StaticProvider is the built-in attach provider: it describes an environment
// someone else stood up, from a descriptor the caller built (command-line flags
// or a file). It cannot provision.
type StaticProvider struct {
	Env *chaos.EnvironmentDescriptor
	// Detected are the capabilities the Target looks for itself. Nobody
	// promised them here, and attaching stands nothing up, so they pass the
	// first gate and the Target's answer decides at the second.
	Detected []string
}

// Info names the attach provider, with the descriptor's capabilities and those
// the Target will look for.
func (s StaticProvider) Info(context.Context) (*chaos.ProviderInfo, error) {
	return &chaos.ProviderInfo{
		Name: "attach", CanAttach: true, CapabilityNames: slices.Concat(s.Env.GetCapabilityNames(), s.Detected),
	}, nil
}

// Provision refuses: attach only connects to what is already running.
func (s StaticProvider) Provision(
	context.Context,
	*chaos.ProvisionRequest,
	Sink,
) (*chaos.EnvironmentDescriptor, error) {
	return nil, errors.New("the attach provider cannot provision")
}

// Attach returns the descriptor it was built with.
func (s StaticProvider) Attach(context.Context, map[string]string) (*chaos.EnvironmentDescriptor, error) {
	return s.Env, nil
}

// Teardown does nothing: attach never owns the environment.
func (s StaticProvider) Teardown(context.Context, *chaos.TeardownRequest, Sink) error { return nil }
