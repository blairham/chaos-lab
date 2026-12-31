// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Command embedplugin is the scenario plugin pkg/host's embedding test runs. It
// implements the Scenario service directly, not through an SDK, so it can send
// events after its verdict.
package main

import (
	"context"
	"fmt"

	goplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

type server struct {
	chaos.UnimplementedScenarioServer
}

var info = &chaos.ScenarioInfo{Name: "Embedded", Description: "dials the Target and passes"}

func (server) List(context.Context, *chaos.Empty) (*chaos.ScenarioList, error) {
	return &chaos.ScenarioList{Scenarios: []*chaos.ScenarioInfo{info}}, nil
}

func (server) Describe(context.Context, *chaos.DescribeRequest) (*chaos.ScenarioInfo, error) {
	return info, nil
}

func (server) Run(r *chaos.RunRequest, stream chaos.Scenario_RunServer) error {
	conn, err := grpc.NewClient(r.GetTargetEndpoint(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return err
	}
	defer conn.Close()
	ti, err := chaos.NewTargetClient(conn).Info(stream.Context(), &chaos.Empty{})
	if err != nil {
		return err
	}
	if err := stream.Send(&chaos.RunEvent{Kind: &chaos.RunEvent_Verdict{Verdict: &chaos.Verdict{
		Status: chaos.Status_STATUS_PASS, StatusSet: true,
		Summary: fmt.Sprintf("target=%s p=%s", ti.GetName(), r.GetParams()["p"]),
	}}}); err != nil {
		return err
	}
	// After the verdict, so the host drops it and says so in its own name.
	return stream.Send(&chaos.RunEvent{Kind: &chaos.RunEvent_Step{Step: &chaos.Step{Text: "late"}}})
}

func main() {
	goplugin.Serve(&goplugin.ServeConfig{
		HandshakeConfig: chaos.Handshake,
		Plugins:         map[string]goplugin.Plugin{chaos.DispenseKey: &chaos.ScenarioPlugin{Impl: server{}}},
		GRPCServer:      goplugin.DefaultGRPCServer,
	})
}
