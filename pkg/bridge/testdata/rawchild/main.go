// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Command rawchild is a scenario child as a non-Go SDK writes one: it speaks
// only chaos.proto, serving Scenario over plain gRPC on
// $CHAOSLAB_SCENARIO_SOCKET and dialing the Target it is handed. No go-plugin.
package main

import (
	"context"
	"fmt"
	"net"
	"os"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

type server struct {
	chaos.UnimplementedScenarioServer
}

func (server) List(context.Context, *chaos.Empty) (*chaos.ScenarioList, error) {
	return &chaos.ScenarioList{Scenarios: []*chaos.ScenarioInfo{{Name: "Raw"}, {Name: "Hold"}}}, nil
}

func (server) Describe(_ context.Context, r *chaos.DescribeRequest) (*chaos.ScenarioInfo, error) {
	return &chaos.ScenarioInfo{Name: r.GetName()}, nil
}

func (server) Run(r *chaos.RunRequest, stream chaos.Scenario_RunServer) error {
	if r.GetScenario() == "Hold" {
		// Say who is running (this child and the bridge above it), then hold
		// the run open until something ends it.
		ids := fmt.Sprintf("%d %d\n", os.Getpid(), os.Getppid())
		if err := os.WriteFile(os.Getenv("RAW_PIDFILE"), []byte(ids), 0o600); err != nil {
			return err
		}
		<-stream.Context().Done()
		return nil
	}
	conn, err := grpc.NewClient(r.GetTargetEndpoint(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return err
	}
	defer conn.Close()
	ti, err := chaos.NewTargetClient(conn).Info(stream.Context(), &chaos.Empty{})
	if err != nil {
		return err
	}
	return stream.Send(&chaos.RunEvent{Kind: &chaos.RunEvent_Verdict{Verdict: &chaos.Verdict{
		Status: chaos.Status_STATUS_PASS, StatusSet: true,
		Summary: fmt.Sprintf("target=%s child=%s", ti.GetName(), os.Getenv("RAW_TAG")),
	}}})
}

func main() {
	ln, err := net.Listen("unix", os.Getenv("CHAOSLAB_SCENARIO_SOCKET"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	s := grpc.NewServer()
	chaos.RegisterScenarioServer(s, server{})
	_ = s.Serve(ln) //nolint:errcheck // runs until the bridge kills it
}
