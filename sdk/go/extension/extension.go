// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package extension serves a chaos-lab extension plugin: a binary named
// "<name>-extension" in the plugin dir that adds named ops and capabilities to
// every Target (see pkg/chaos's Extension service).
package extension

import (
	goplugin "github.com/hashicorp/go-plugin"

	"github.com/blairham/chaos-lab/pkg/chaos"
	"github.com/blairham/chaos-lab/sdk/go/hostwatch"
)

// Serve runs impl as a go-plugin extension plugin. Call it from main().
//
// The plugin exits on its own when the host that started it is gone, after
// the calls in flight have their contexts canceled and returned and the hooks
// registered with hostwatch.OnGone have run. See package hostwatch.
func Serve(impl chaos.ExtensionServer) {
	hostwatch.Start()
	goplugin.Serve(&goplugin.ServeConfig{
		HandshakeConfig: chaos.ExtensionHandshake,
		Plugins: map[string]goplugin.Plugin{
			chaos.ExtensionDispenseKey: &chaos.ExtensionPlugin{Impl: impl},
		},
		GRPCServer: hostwatch.GRPCServer,
	})
}
