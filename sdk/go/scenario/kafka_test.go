// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package scenario

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

type consumeClient struct {
	chaos.TargetClient
	got *chaos.KafkaConsumeReq
}

func (c *consumeClient) ConsumeKafkaSince(
	_ context.Context, req *chaos.KafkaConsumeReq, _ ...grpc.CallOption,
) (*chaos.BoolReply, error) {
	c.got = req
	return &chaos.BoolReply{Value: true}, nil
}

// The request carries since to the nanosecond and the timeout in
// milliseconds, and a timeout that would arrive as the host's default is
// refused before it is sent.
func TestConsumeKafkaSince(t *testing.T) {
	cli := &consumeClient{}
	tg := &Target{cli: cli}
	since := time.Unix(1_700_000_000, 123_456_789)
	found, err := tg.ConsumeKafkaSince(t.Context(), "orders", since, `"o-1"`, 2500*time.Millisecond)
	if err != nil || !found {
		t.Fatalf("found %v, %v", found, err)
	}
	if g := cli.got; g.GetTopic() != "orders" || g.GetSinceUnixNanos() != 1_700_000_000_123_456_789 ||
		g.GetSubstr() != `"o-1"` || g.GetTimeoutMs() != 2500 {
		t.Errorf("request %v", g)
	}
	cli.got = nil
	for _, d := range []time.Duration{0, -time.Second, time.Microsecond} {
		if _, err := tg.ConsumeKafkaSince(t.Context(), "orders", since, "", d); err == nil || cli.got != nil {
			t.Errorf("timeout %s: err %v, sent %v; want refused unsent", d, err, cli.got)
		}
	}
}
