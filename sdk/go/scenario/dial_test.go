// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package scenario

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/grpc"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

type bigLogs struct {
	chaos.UnimplementedTargetServer
	line string
}

func (b bigLogs) LogLinesSince(context.Context, *chaos.LogReq) (*chaos.LogLines, error) {
	return &chaos.LogLines{Lines: []string{b.line}}, nil
}

// A LogLinesSince reply over 4MB must reach the scenario. At gRPC's default receive
// cap it failed with ResourceExhausted, so this is red without dialTarget's option.
func TestDialTargetReceivesRepliesOver4MB(t *testing.T) {
	// os.MkdirTemp, not t.TempDir: a unix socket path is capped near 104 bytes, and
	// t.TempDir nests the test name.
	dir, err := os.MkdirTemp("", "chaos-lab-dial")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "t.sock")
	lis, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer(grpc.MaxSendMsgSize(16 << 20))
	chaos.RegisterTargetServer(srv, bigLogs{line: strings.Repeat("x", 5<<20)})
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	conn, err := dialTarget("unix://" + sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	r, err := chaos.NewTargetClient(conn).LogLinesSince(context.Background(), &chaos.LogReq{Component: "c"})
	if err != nil {
		t.Fatalf("LogLinesSince over 4MB: %v", err)
	}
	if got := len(r.GetLines()[0]); got != 5<<20 {
		t.Fatalf("line length = %d, want %d", got, 5<<20)
	}
}
