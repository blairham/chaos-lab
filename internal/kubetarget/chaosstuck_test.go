// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kubetarget

import (
	"context"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// stuckRevert reverts an experiment whose finalizer never lets go, with the given
// record events and cluster events, and returns the error.
func stuckRevert(t *testing.T, recordEvents []any, events ...corev1.Event) string {
	t.Helper()
	tg, dyn := faultTarget(t)
	ctx := context.Background()
	h, err := tg.InjectChaosMesh(
		ctx,
		&chaos.ChaosMeshReq{Kind: "NetworkChaos", Component: "redis", SpecJson: `{"action":"delay"}`},
	)
	if err != nil {
		t.Fatal(err)
	}
	gvr, _ := chaosGVR("NetworkChaos")
	res := dyn.Resource(gvr).Namespace("app")
	obj, err := res.Get(ctx, h.GetName(), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	obj.SetFinalizers([]string{"chaos-mesh/records"})
	if err = unstructured.SetNestedSlice(obj.Object, []any{map[string]any{
		"id": "app/redis-1/redis", "phase": "Injected", "events": recordEvents,
	}}, "status", "experiment", "containerRecords"); err != nil {
		t.Fatal(err)
	}
	if _, err = res.Update(ctx, obj, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	for i := range events {
		if events[i].InvolvedObject.Name == "" {
			events[i].InvolvedObject = corev1.ObjectReference{Kind: "NetworkChaos", Name: h.GetName(), Namespace: "app"}
		}
		if _, err = tg.cs.CoreV1().Events("app").Create(ctx, &events[i], metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	dyn.PrependReactor("delete", "networkchaos",
		func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, nil })
	_, err = tg.RevertChaosMesh(ctx, h)
	if status.Code(err) != codes.DeadlineExceeded {
		t.Fatalf("stuck experiment: %v, want DeadlineExceeded", err)
	}
	return err.Error()
}

func recordEvent(typ, op, msg string) map[string]any {
	return map[string]any{"type": typ, "operation": op, "message": msg, "timestamp": "2026-12-17T20:00:00Z"}
}

func chaosEvent(name, typ, msg string, at int64) corev1.Event {
	return corev1.Event{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "app"}, Type: typ, Reason: "Failed", Message: msg,
		LastTimestamp: metav1.NewTime(time.Unix(at, 0)),
	}
}

// Chaos Mesh failing to recover is quoted: the last failure, not the first, and
// only this experiment's warnings, the latest of them.
func TestAStuckRevertQuotesChaosMesh(t *testing.T) {
	other := chaosEvent("other", corev1.EventTypeWarning, "another experiment's", 9)
	other.InvolvedObject = corev1.ObjectReference{Kind: "NetworkChaos", Name: "someone-elses", Namespace: "app"}
	got := stuckRevert(t,
		[]any{
			recordEvent("Succeeded", "Apply", ""), recordEvent("Failed", "Recover", "first try"),
			recordEvent("Failed", "Recover", "umount: target is busy"),
		},
		chaosEvent("e4", corev1.EventTypeWarning, "newest", 4), chaosEvent("e1", corev1.EventTypeWarning, "oldest", 1),
		chaosEvent("e2", corev1.EventTypeWarning, "second", 2), chaosEvent("e3", corev1.EventTypeWarning, "third", 3),
		chaosEvent("n", corev1.EventTypeNormal, "routine", 5), other,
	)
	for _, want := range []string{
		"its fault may still be in place", `app/redis-1/redis is "Injected"`, "Recover: umount: target is busy",
		"held by finalizer chaos-mesh/records", "Failed: second | Failed: third | Failed: newest",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in: %s", want, got)
		}
	}
	for _, not := range []string{"first try", "oldest", "routine", "another experiment's"} {
		if strings.Contains(got, not) {
			t.Errorf("%q should not be in: %s", not, got)
		}
	}
}

// Nothing failed, only slow: the error says that too.
func TestAStuckRevertWithNoFailureSaysSo(t *testing.T) {
	got := stuckRevert(t, []any{recordEvent("Succeeded", "Apply", "")})
	for _, want := range []string{"no failed operation recorded", "no warning events"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in: %s", want, got)
		}
	}
}
