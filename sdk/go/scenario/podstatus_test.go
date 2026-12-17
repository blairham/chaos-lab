// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package scenario

import (
	"context"
	"reflect"
	"testing"

	"google.golang.org/grpc"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

type listPodsClient struct {
	chaos.TargetClient
	reply *chaos.PodList
}

func (c listPodsClient) ListPods(context.Context, *chaos.Component, ...grpc.CallOption) (*chaos.PodList, error) {
	return c.reply, nil
}

// A stuck pod's reason reaches the scenario.
func TestPodStatusesCarryWhyAPodIsStuck(t *testing.T) {
	tg := &Target{cli: listPodsClient{reply: &chaos.PodList{
		Pods: []string{"api-1", "api-2"},
		Statuses: []*chaos.PodStatus{
			{Name: "api-1", Uid: "u1", Restarts: 2, Ready: true},
			{Name: "api-2", Uid: "u2", Reason: "SyncError: exceeded quota"},
		},
	}}}
	got, err := tg.PodStatuses(t.Context(), "api")
	want := []PodStatus{
		{Name: "api-1", UID: "u1", Restarts: 2, Ready: true},
		{Name: "api-2", UID: "u2", Reason: "SyncError: exceeded quota"},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, %v; want %+v", got, err, want)
	}
}
