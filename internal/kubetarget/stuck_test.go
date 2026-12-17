// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kubetarget

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

func warning(pod, reason, msg string, at time.Time) *corev1.Event {
	return &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Name: pod + "." + reason, Namespace: "app"},
		InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: pod, Namespace: "app"},
		Type:           corev1.EventTypeWarning, Reason: reason, Message: msg,
		LastTimestamp: metav1.Time{Time: at},
	}
}

// A pod a vcluster's host refused stays Pending, and only an event says why:
// ListPods carries it, and ContainerUsage's "no Running pod" names it.
func TestStuckPodsSayWhy(t *testing.T) {
	now := time.Now()
	pending := pod("api-a", "app", map[string]string{"app": "api"}, corev1.PodPending, "api")
	crashing := pod("api-b", "app", map[string]string{"app": "api"}, corev1.PodRunning, "api")
	crashing.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "api", State: corev1.ContainerState{
		Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff", Message: "back-off 10s"},
	}}}
	tg, _ := newFake(env(map[string]*chaos.ComponentRef{"api": apiRef()}), pending, crashing,
		warning("api-a", "FailedScheduling", "0/1 nodes", now.Add(-time.Minute)),
		warning("api-a", "SyncError", `exceeded quota: vc-rig, requested: requests.cpu=11`, now),
		warning("other", "SyncError", "not this pod's", now))
	list, err := tg.ListPods(t.Context(), &chaos.Component{Component: "api"})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, s := range list.GetStatuses() {
		got[s.GetName()] = s.GetReason()
	}
	if !strings.HasPrefix(got["api-a"], "SyncError: exceeded quota") {
		t.Errorf("api-a: %q; want its latest warning", got["api-a"])
	}
	if got["api-b"] != "CrashLoopBackOff (container api): back-off 10s" {
		t.Errorf("api-b: %q; want its container's waiting reason", got["api-b"])
	}
	tg.usage = func(context.Context, []corev1.Pod) ([]*chaos.ContainerUsage, error) { return nil, nil }
	pending2 := pod("solo-a", "app", map[string]string{"app": "solo"}, corev1.PodPending, "solo")
	tg2, _ := newFake(env(map[string]*chaos.ComponentRef{"solo": {Selector: map[string]string{"app": "solo"}}}), pending2,
		warning("solo-a", "SyncError", "violates PodSecurity", now))
	tg2.usage = tg.usage
	_, err = tg2.ContainerUsage(t.Context(), &chaos.ContainerUsageReq{Component: "solo"})
	if err == nil || !strings.Contains(err.Error(), "solo-a: SyncError: violates PodSecurity") {
		t.Errorf("ContainerUsage: %v; want the stuck pod's reason", err)
	}
}
