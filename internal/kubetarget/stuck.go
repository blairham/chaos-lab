// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kubetarget

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// maxReason caps a reason's length: an event message can run to kilobytes.
const maxReason = 300

// stuckReasons says why each of pods that is not ready is stuck, by pod name,
// when the platform says. A pod that is ready, or about which nothing says,
// has no entry. Events are read once for the namespace; when they cannot be
// (a role without list on events), only containers' own reasons are given.
func (t *Target) stuckReasons(ctx context.Context, ns string, pods []corev1.Pod) map[string]string {
	out := map[string]string{}
	var waiting []string
	for i := range pods {
		p := &pods[i]
		if podReady(p) {
			continue
		}
		if r := containerWaiting(p); r != "" {
			out[p.Name] = r
			continue
		}
		waiting = append(waiting, p.Name)
	}
	if len(waiting) == 0 {
		return out
	}
	events, err := t.cs.CoreV1().Events(ns).List(ctx, metav1.ListOptions{
		FieldSelector: "type=Warning,involvedObject.kind=Pod",
	})
	if err != nil {
		return out
	}
	latest := map[string]corev1.Event{}
	for _, e := range events.Items {
		name := e.InvolvedObject.Name
		if !slices.Contains(waiting, name) {
			continue
		}
		if old, ok := latest[name]; !ok || eventTime(e).After(eventTime(old)) {
			latest[name] = e
		}
	}
	for name, e := range latest {
		out[name] = clip(e.Reason + ": " + e.Message)
	}
	return out
}

// containerWaiting is the first container's reason for waiting, init
// containers first, when it is more than "starting".
func containerWaiting(p *corev1.Pod) string {
	for _, c := range slices.Concat(p.Status.InitContainerStatuses, p.Status.ContainerStatuses) {
		w := c.State.Waiting
		if w == nil || w.Reason == "" || w.Reason == "ContainerCreating" || w.Reason == "PodInitializing" {
			continue
		}
		if w.Message == "" {
			return clip(fmt.Sprintf("%s (container %s)", w.Reason, c.Name))
		}
		return clip(fmt.Sprintf("%s (container %s): %s", w.Reason, c.Name, w.Message))
	}
	return ""
}

func eventTime(e corev1.Event) time.Time {
	switch {
	case !e.LastTimestamp.IsZero():
		return e.LastTimestamp.Time
	case !e.EventTime.IsZero():
		return e.EventTime.Time
	}
	return e.CreationTimestamp.Time
}

func clip(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > maxReason {
		return s[:maxReason] + "..."
	}
	return s
}
