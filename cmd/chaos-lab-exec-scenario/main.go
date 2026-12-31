// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Command chaos-lab-exec-scenario is the go-plugin bridge that lets a NON-Go
// process (.NET, Node, Python) act as a scenario plugin: see package bridge.
//
// To use: copy this binary to bin/plugins/<name>-scenario and place a manifest at
// bin/plugins/<name>-scenario.json describing the child command.
package main

import (
	"os"

	"github.com/blairham/chaos-lab/pkg/bridge"
)

func main() {
	if err := bridge.Serve(bridge.Options{}); err != nil {
		os.Exit(1)
	}
}
