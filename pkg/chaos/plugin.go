// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

//go:generate make -C ../.. proto

// Package chaos defines the chaos-lab plugin contract: the generated gRPC stubs
// and the hashicorp/go-plugin handshakes and adapters for the three plugin
// kinds the host dispenses: scenarios, extensions and environment providers.
//
// The host discovers a plugin binary, spawns it with go-plugin, and talks to it
// over gRPC. Here the dispensed
// service is Scenario (host -> plugin). The reverse direction — a scenario
// driving the host's Target service — does NOT use the go-plugin broker; the
// host serves Target on a per-run unix socket whose path it passes in
// RunRequest.target_endpoint, and the plugin dials it with plain gRPC. That
// keeps the callback path identical for Go and non-Go (bridged) plugins.
package chaos

import (
	"context"

	"github.com/blairham/plugin-registry/family"
	goplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
)

// Handshake validates plugin compatibility. A scenario plugin binary must echo
// the magic cookie back on the CHAOSLAB_SCENARIO_PLUGIN env var at startup.
var Handshake = goplugin.HandshakeConfig{
	ProtocolVersion:  1,
	MagicCookieKey:   "CHAOSLAB_SCENARIO_PLUGIN",
	MagicCookieValue: "chaoslab-scenario",
}

// DispenseKey is the single plugin kind this host dispenses.
const DispenseKey = "scenario"

// ScenarioPlugin adapts a generated ScenarioServer to hashicorp/go-plugin.
// The plugin process sets Impl; the host leaves it nil and receives a
// ScenarioClient from GRPCClient.
type ScenarioPlugin struct {
	goplugin.NetRPCUnsupportedPlugin // gRPC only
	Impl                             ScenarioServer
}

// GRPCServer registers the Scenario gRPC server backed by the plugin's Impl.
func (p *ScenarioPlugin) GRPCServer(_ *goplugin.GRPCBroker, s *grpc.Server) error {
	RegisterScenarioServer(s, p.Impl)
	return nil
}

// GRPCClient returns the generated ScenarioClient; host code uses it directly.
func (p *ScenarioPlugin) GRPCClient(_ context.Context, _ *goplugin.GRPCBroker, c *grpc.ClientConn) (any, error) {
	return NewScenarioClient(c), nil
}

// ScenarioFamily is the scenario protocol family, as the host registers it
// with the plugin registry's shared host: Handshake's cookie and version.
var ScenarioFamily = family.Family{
	Name:      "chaos-lab-scenario",
	Type:      "chaos-lab/scenario",
	Protocols: []int{int(Handshake.ProtocolVersion)},
	Cookie:    family.Cookie{Key: Handshake.MagicCookieKey, Value: Handshake.MagicCookieValue},
}

// PluginMap is the set of plugins the host can dispense.
var PluginMap = map[string]goplugin.Plugin{
	DispenseKey: &ScenarioPlugin{},
}

// ── extension plugins ────────────────────────────────────────────────────────

// ExtensionHandshake validates extension-plugin compatibility. Distinct from the
// scenario handshake so a scenario binary can never be dispensed as an extension
// (or vice versa) by accident.
var ExtensionHandshake = goplugin.HandshakeConfig{
	ProtocolVersion:  1,
	MagicCookieKey:   "CHAOSLAB_EXTENSION_PLUGIN",
	MagicCookieValue: "chaoslab-extension",
}

// ExtensionDispenseKey is the plugin kind an extension binary serves.
const ExtensionDispenseKey = "extension"

// ExtensionPlugin adapts a generated ExtensionServer to hashicorp/go-plugin.
// The plugin process sets Impl; the host leaves it nil and receives an
// ExtensionClient from GRPCClient.
type ExtensionPlugin struct {
	goplugin.NetRPCUnsupportedPlugin // gRPC only
	Impl                             ExtensionServer
}

// GRPCServer registers the Extension gRPC server backed by the plugin's Impl.
func (p *ExtensionPlugin) GRPCServer(_ *goplugin.GRPCBroker, s *grpc.Server) error {
	RegisterExtensionServer(s, p.Impl)
	return nil
}

// GRPCClient returns the generated ExtensionClient; host code uses it directly.
func (p *ExtensionPlugin) GRPCClient(_ context.Context, _ *goplugin.GRPCBroker, c *grpc.ClientConn) (any, error) {
	return NewExtensionClient(c), nil
}

// ExtensionFamily is the extension protocol family: ExtensionHandshake's
// cookie and version.
var ExtensionFamily = family.Family{
	Name:      "chaos-lab-extension",
	Type:      "chaos-lab/extension",
	Protocols: []int{int(ExtensionHandshake.ProtocolVersion)},
	Cookie:    family.Cookie{Key: ExtensionHandshake.MagicCookieKey, Value: ExtensionHandshake.MagicCookieValue},
}

// ExtensionPluginMap is the plugin set an extension binary serves.
var ExtensionPluginMap = map[string]goplugin.Plugin{
	ExtensionDispenseKey: &ExtensionPlugin{},
}

// ── environment providers ────────────────────────────────────────────────────

// ProviderHandshake validates environment-provider compatibility. Distinct from
// the other two, so no binary can be dispensed as the wrong kind.
var ProviderHandshake = goplugin.HandshakeConfig{
	ProtocolVersion:  1,
	MagicCookieKey:   "CHAOSLAB_PROVIDER_PLUGIN",
	MagicCookieValue: "chaoslab-provider",
}

// ProviderDispenseKey is the plugin kind a provider binary serves.
const ProviderDispenseKey = "environment"

// EnvironmentPlugin adapts a generated EnvironmentServer to hashicorp/go-plugin.
type EnvironmentPlugin struct {
	goplugin.NetRPCUnsupportedPlugin // gRPC only
	Impl                             EnvironmentServer
}

// GRPCServer registers the Environment gRPC server backed by the plugin's Impl.
func (p *EnvironmentPlugin) GRPCServer(_ *goplugin.GRPCBroker, s *grpc.Server) error {
	RegisterEnvironmentServer(s, p.Impl)
	return nil
}

// GRPCClient returns the generated EnvironmentClient.
func (p *EnvironmentPlugin) GRPCClient(_ context.Context, _ *goplugin.GRPCBroker, c *grpc.ClientConn) (any, error) {
	return NewEnvironmentClient(c), nil
}

// ProviderFamily is the environment provider protocol family:
// ProviderHandshake's cookie and version. Its plugins are published at
// chaos-lab/provider/<name>, and the registry checks a pinned provider's
// protocol against it.
var ProviderFamily = family.Family{
	Name:      "chaos-lab-provider",
	Type:      "chaos-lab/provider",
	Protocols: []int{int(ProviderHandshake.ProtocolVersion)},
	Cookie:    family.Cookie{Key: ProviderHandshake.MagicCookieKey, Value: ProviderHandshake.MagicCookieValue},
}

// ProviderPluginMap is the plugin set a provider binary serves.
var ProviderPluginMap = map[string]goplugin.Plugin{
	ProviderDispenseKey: &EnvironmentPlugin{},
}
