// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package host

// Extension plugin discovery + the host-side Target wrapper that routes
// Target.Ext calls and merges extension-provided capabilities
//.
//
// An extension binary ("*-extension", go-plugin, dispense key "extension")
// declares named ops, the capability strings it PROVIDES, and the capability
// strings it REQUIRES of a target. The host advertises the provided strings on
// targets where the requirements hold; a scenario's Target.Ext(op, payload) is
// routed to the extension serving that op, with the current run's Target
// socket passed along so the extension composes the same generic primitives a
// scenario would. Extensions add vocabulary, never privileged host access.

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	goplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// extensionSuffix is the filename convention for extension plugin binaries,
// e.g. "acme-extension" (mirrors "-scenario").
const extensionSuffix = "-extension"

// LoadedExtension is a running extension subprocess with its client + manifest.
type LoadedExtension struct {
	Client  chaos.ExtensionClient
	Info    *chaos.ExtensionInfo
	client  *goplugin.Client
	BinName string
}

// discoverExtensions spawns every "*-extension" binary in dir and describes it.
// Extensions that fail to load are logged and skipped, like scenario plugins.
func (m *Manager) discoverExtensions(entries []os.DirEntry) {
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), extensionSuffix) {
			continue
		}
		info, statErr := e.Info()
		if statErr != nil || info.Mode()&0o111 == 0 {
			continue // not executable
		}
		le, err := m.loadExtension(e.Name(), filepath.Join(m.dir, e.Name()))
		if err != nil {
			m.log.Warn("skipping extension that failed to load", "extension", e.Name(), "err", err)
			continue
		}
		m.log.Debug("loaded extension plugin", "binary", e.Name(), "name", le.Info.GetName(),
			"ops", le.Info.GetOps(), "provides", le.Info.GetProvides())
		m.extensions = append(m.extensions, le)
	}
}

func (m *Manager) loadExtension(binName, path string) (*LoadedExtension, error) {
	client := goplugin.NewClient(&goplugin.ClientConfig{
		HandshakeConfig:  chaos.ExtensionHandshake,
		Plugins:          chaos.ExtensionPluginMap,
		Cmd:              exec.Command(path), //nolint:noctx // go-plugin owns the plugin process's lifetime
		AllowedProtocols: []goplugin.Protocol{goplugin.ProtocolGRPC},
		Logger:           hclogAdapter(),
		Stderr:           m.stderr,
	})
	rpcClient, err := client.Client()
	if err != nil {
		client.Kill()
		return nil, fmt.Errorf("connect: %w", err)
	}
	m.track(client)
	raw, err := rpcClient.Dispense(chaos.ExtensionDispenseKey)
	if err != nil {
		client.Kill()
		return nil, fmt.Errorf("dispense: %w", err)
	}
	ec, ok := raw.(chaos.ExtensionClient)
	if !ok {
		client.Kill()
		return nil, fmt.Errorf("plugin does not implement Extension")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	info, err := ec.DescribeExtension(ctx, &chaos.Empty{})
	if err != nil {
		client.Kill()
		return nil, fmt.Errorf("describe: %w", err)
	}
	return &LoadedExtension{BinName: binName, Info: info, Client: ec, client: client}, nil
}

// Extensions returns the loaded extension plugins.
func (m *Manager) Extensions() []*LoadedExtension { return m.extensions }

// ── the extension-aware Target wrapper ───────────────────────────────────────

// extTarget wraps the run's target: it routes Ext calls to the extension
// serving the op, and Info merges the capability strings of every applicable
// extension (one whose requirements the target covers). Everything else
// forwards to the embedded target unchanged.
type extTarget struct {
	chaos.TargetServer
	endpoint string
	exts     []*LoadedExtension
}

// WrapTarget returns ts wrapped with extension routing (ts unchanged when no
// extensions are loaded). The wrapper's Info is also what the runner gates on,
// so extension-provided capabilities admit scenarios that require them.
func WrapTarget(ts chaos.TargetServer, exts []*LoadedExtension) chaos.TargetServer {
	if len(exts) == 0 {
		return ts
	}
	return &extTarget{TargetServer: ts, exts: exts}
}

// Info merges extension-provided capability strings into the target's own,
// for every extension whose required capabilities the target covers.
func (t *extTarget) Info(ctx context.Context, req *chaos.Empty) (*chaos.TargetInfo, error) {
	ti, err := t.TargetServer.Info(ctx, req)
	if err != nil {
		return nil, err
	}
	have := chaos.TargetCapabilityNames(ti)
	haveSet := make(map[string]bool, len(have))
	for _, c := range have {
		haveSet[c] = true
	}
	names := ti.GetCapabilityNames()
	for _, ext := range t.exts {
		if len(chaos.MissingCaps(ext.Info.GetRequires(), have)) > 0 {
			continue // this target can't support the extension's ops
		}
		for _, p := range ext.Info.GetProvides() {
			if p != "" && !haveSet[p] {
				haveSet[p] = true
				names = append(names, p)
			}
		}
	}
	ti.CapabilityNames = names
	return ti, nil
}

// Ext routes the op to the extension that declared it, handing the extension
// this run's Target endpoint so it can compose primitives.
func (t *extTarget) Ext(ctx context.Context, req *chaos.ExtReq) (*chaos.ExtResp, error) {
	for _, ext := range t.exts {
		for _, op := range ext.Info.GetOps() {
			if op == req.GetOp() {
				return ext.Client.Call(ctx, &chaos.ExtCallReq{
					Op:             req.GetOp(),
					Payload:        req.GetPayload(),
					TargetEndpoint: t.endpoint,
				})
			}
		}
	}
	return nil, status.Errorf(codes.Unimplemented, "no loaded extension serves op %q", req.GetOp())
}

// setEndpoint records the served Target socket for Ext routing. Called by
// serveTarget after the listener is up and before the scenario receives the
// endpoint, so no Ext call can observe it unset.
func (t *extTarget) setEndpoint(ep string) { t.endpoint = ep }
