// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package host_test

import (
	"context"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/blairham/chaos-lab/pkg/chaos"
	"github.com/blairham/chaos-lab/pkg/host"
)

// embedTarget is a Target a caller supplies: it implements only Info.
type embedTarget struct {
	chaos.UnimplementedTargetServer
}

func (embedTarget) Info(context.Context, *chaos.Empty) (*chaos.TargetInfo, error) {
	return chaos.NewTargetInfo("embedded", "test", nil, nil), nil
}

type recordSink struct{ logs [][2]string }

func (*recordSink) Step(string)                  {}
func (s *recordSink) Log(component, line string) { s.logs = append(s.logs, [2]string{component, line}) }

// TestRunFromAnotherPackage drives a scenario end to end through the exported
// API alone, as a tool that embeds the runner would: discover a plugin, attach
// to an environment the caller describes, hand the runner a Target, and run.
// HostName replaces chaos-lab's name in what the run says in its own voice.
func TestRunFromAnotherPackage(t *testing.T) {
	dir := t.TempDir()
	if out, err := exec.CommandContext(t.Context(), "go", "build",
		"-o", filepath.Join(dir, "embed-scenario"), "./testdata/embedplugin").CombinedOutput(); err != nil {
		t.Fatalf("build the plugin: %v\n%s", err, out)
	}

	m := host.NewManager(dir, nil, nil)
	m.SetName("embedder")
	t.Cleanup(m.Close)
	loaded, err := m.Discover()
	if err != nil || len(loaded) != 1 {
		t.Fatalf("discover: %d plugins, %v", len(loaded), err)
	}

	sink := &recordSink{}
	res, err := host.Run(t.Context(), loaded, "Embedded", host.RunOptions{
		Provider: host.StaticProvider{Env: &chaos.EnvironmentDescriptor{}},
		NewTarget: func(context.Context, *chaos.EnvironmentDescriptor) (chaos.TargetServer, func(), error) {
			return embedTarget{}, func() {}, nil
		},
		Params:   map[string]string{"p": "1"},
		HostName: "embedder",
	}, sink)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != chaos.Status_STATUS_PASS || res.Summary != "target=embedded p=1" {
		t.Fatalf("result = %s %q, want PASS %q", res.StatusName(), res.Summary, "target=embedded p=1")
	}
	if len(sink.logs) != 1 || sink.logs[0][0] != "embedder" {
		t.Errorf("host log lines = %q, want one from component %q", sink.logs, "embedder")
	}
}
