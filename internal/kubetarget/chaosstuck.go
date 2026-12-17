// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kubetarget

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/fields"
)

const (
	// stuckEvents is how many of the latest warning events whyStuck quotes.
	stuckEvents = 3
	// stuckTimeout bounds reading them, on top of the wait that already failed.
	stuckTimeout = 10 * time.Second
)

// whyStuck is Chaos Mesh's own account of an experiment it has not recovered:
// each target's phase and last failed operation, and the experiment's latest
// warning events. A target with no failure says so, because that is what tells
// a slow recovery from a broken one.
func (t *Target) whyStuck(ctx context.Context, obj *unstructured.Unstructured) string {
	if obj == nil {
		return "it was never read back"
	}
	var parts []string
	//nolint:errcheck // a status of another shape is reported as none
	records, _, _ := unstructured.NestedSlice(obj.Object, "status", "experiment", "containerRecords")
	for _, r := range records {
		if rec, ok := r.(map[string]any); ok {
			parts = append(parts, recordState(rec))
		}
	}
	if len(parts) == 0 {
		parts = append(parts, "its status names no target")
	}
	if f := obj.GetFinalizers(); len(f) > 0 {
		parts = append(parts, "held by finalizer "+strings.Join(f, ", "))
	}
	return strings.Join(append(parts, t.warnings(ctx, obj)), "; ")
}

// recordState is one target's line: what Chaos Mesh last knew of it.
func recordState(rec map[string]any) string {
	s := fmt.Sprintf("%v is %q", rec["id"], rec["phase"])
	events, _ := rec["events"].([]any) //nolint:errcheck // absent is none
	for _, e := range slices.Backward(events) {
		ev, ok := e.(map[string]any)
		if ok && ev["type"] == "Failed" {
			return s + fmt.Sprintf(", last failure at %v: %v: %v", ev["timestamp"], ev["operation"], ev["message"])
		}
	}
	return s + ", no failed operation recorded"
}

// warnings quotes the experiment's latest warning events.
func (t *Target) warnings(ctx context.Context, obj *unstructured.Unstructured) string {
	// The caller's deadline may be what ended the wait.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stuckTimeout)
	defer cancel()
	list, err := t.cs.CoreV1().Events(obj.GetNamespace()).List(ctx, metav1.ListOptions{
		FieldSelector: fields.OneTermEqualSelector("involvedObject.name", obj.GetName()).String(),
	})
	if err != nil {
		return fmt.Sprintf("its events could not be read: %v", err)
	}
	evs := slices.DeleteFunc(list.Items, func(e corev1.Event) bool {
		return e.Type != corev1.EventTypeWarning || e.InvolvedObject.Name != obj.GetName() ||
			e.InvolvedObject.Kind != obj.GetKind()
	})
	if len(evs) == 0 {
		return "no warning events"
	}
	slices.SortStableFunc(evs, func(a, b corev1.Event) int {
		return cmp.Compare(a.LastTimestamp.Unix(), b.LastTimestamp.Unix())
	})
	evs = evs[max(0, len(evs)-stuckEvents):]
	msgs := make([]string, 0, len(evs))
	for i := range evs {
		msgs = append(msgs, evs[i].Reason+": "+evs[i].Message)
	}
	return "warning events: " + strings.Join(msgs, " | ")
}
