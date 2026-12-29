// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Command host is a chaos-lab host for the host-death test: it starts the
// plugins the way chaos-lab does (internal/host's Manager), attaches to a
// described environment, and runs each scenario named on the command line at
// once, each against a stub Target, so every plugin is mid-call when the test
// kills it. Usage: host <plugin dir> <scenario>...
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"sync"

	"github.com/blairham/chaos-lab/internal/host"
	"github.com/blairham/chaos-lab/pkg/chaos"
)

func main() {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "usage: host <plugin dir> <scenario>...")
		os.Exit(2)
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	mgr := host.NewManager(os.Args[1], log, os.Stderr)
	defer mgr.Close()
	env := host.StaticProvider{Env: &chaos.EnvironmentDescriptor{KubeContext: "stub", Namespace: "stub"}}
	loaded, err := mgr.Discover()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	var wg sync.WaitGroup
	for _, name := range os.Args[2:] {
		wg.Go(func() {
			res, err := host.Run(context.Background(), loaded, name, host.RunOptions{
				Provider:  env,
				Attach:    true,
				NewTarget: stubTarget,
			}, nopSink{})
			fmt.Fprintln(os.Stderr, name, res, err)
		})
	}
	wg.Wait()
}

type target struct{ chaos.UnimplementedTargetServer }

func (target) Info(context.Context, *chaos.Empty) (*chaos.TargetInfo, error) {
	return &chaos.TargetInfo{Name: "stub"}, nil
}

func stubTarget(context.Context, *chaos.EnvironmentDescriptor) (chaos.TargetServer, func(), error) {
	return target{}, func() {}, nil
}

type nopSink struct{}

func (nopSink) Step(string)        {}
func (nopSink) Log(string, string) {}
