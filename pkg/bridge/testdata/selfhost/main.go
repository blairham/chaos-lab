// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Command selfhost embeds the host and is its own bridge. With -child it
// declares that child as a config scenario and bridges it through itself
// (host.BridgeSelf); with -dir it discovers the plugins there, where a copy of
// itself beside a manifest is a bridge. Either way it runs one scenario (Raw,
// unless -scenario says otherwise) and prints the result.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/blairham/chaos-lab/pkg/bridge"
	"github.com/blairham/chaos-lab/pkg/chaos"
	"github.com/blairham/chaos-lab/pkg/host"
)

type target struct {
	chaos.UnimplementedTargetServer
}

func (target) Info(context.Context, *chaos.Empty) (*chaos.TargetInfo, error) {
	return chaos.NewTargetInfo("self", "test", nil, nil), nil
}

func main() {
	bridge.ServeIfRequested(bridge.Options{})

	child := flag.String("child", "", "a scenario child to bridge through this binary")
	dir := flag.String("dir", "", "a plugin directory to discover")
	scenario := flag.String("scenario", "Raw", "the scenario to run")
	flag.Parse()

	m := host.NewManager(*dir, nil, os.Stderr)
	defer m.Close()
	var (
		loaded []*host.Loaded
		err    error
	)
	if *child != "" {
		m.SetBridge(host.BridgeSelf)
		err = m.LoadSpecs([]host.Spec{{
			Name: "raw", Command: []string{*child}, Env: map[string]string{"RAW_TAG": "spec"},
		}})
		loaded = m.Loaded()
	} else {
		loaded, err = m.Discover()
	}
	if err != nil || len(loaded) != 1 {
		fmt.Printf("load: %d plugins, %v\n", len(loaded), err)
		return
	}
	res, err := host.Run(context.Background(), loaded, *scenario, host.RunOptions{
		Provider: host.StaticProvider{Env: &chaos.EnvironmentDescriptor{}},
		NewTarget: func(context.Context, *chaos.EnvironmentDescriptor) (chaos.TargetServer, func(), error) {
			return target{}, func() {}, nil
		},
	}, nil)
	if err != nil {
		fmt.Printf("run: %v\n", err)
		return
	}
	fmt.Printf("%s %s\n", res.StatusName(), res.Summary)
}
