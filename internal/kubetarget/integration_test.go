// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package kubetarget

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// These run against a real, throwaway cluster: CHAOS_LAB_IT_CONTEXT names its
// context (CHAOS_LAB_IT_KUBECONFIG its kubeconfig, else the default). Each test
// makes its own namespace and deletes it. Never point them at a cluster that
// matters. make integration runs them on a kind cluster of their own.

func itTarget(t *testing.T) (*Target, string) {
	t.Helper()
	return itEnv(t, map[string]*chaos.ComponentRef{"box": {Selector: map[string]string{"app": "box"}}},
		func(ctx context.Context, cs kubernetes.Interface, ns string) error {
			_, err := cs.CoreV1().Pods(ns).Create(ctx, boxPod("box", corev1.RestartPolicyAlways), metav1.CreateOptions{})
			return err
		})
}

// boxPod is a pod of one busybox container that sleeps, labeled app=name.
func boxPod(name string, restart corev1.RestartPolicy) *corev1.Pod {
	zero := int64(0)
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{"app": name}},
		Spec: corev1.PodSpec{
			TerminationGracePeriodSeconds: &zero, RestartPolicy: restart,
			Containers: []corev1.Container{{Name: "box", Image: "busybox:1.37", Command: []string{"sleep", "3600"}}},
		},
	}
}

// itEnv makes a namespace of its own, lets setup fill it, waits until every
// pod in it runs, and returns a Target over it built as a run builds one.
func itEnv(
	t *testing.T, comps map[string]*chaos.ComponentRef,
	setup func(ctx context.Context, cs kubernetes.Interface, ns string) error,
) (*Target, string) {
	t.Helper()
	kctx := os.Getenv("CHAOS_LAB_IT_CONTEXT")
	if kctx == "" {
		t.Fatal("CHAOS_LAB_IT_CONTEXT is not set: name a throwaway cluster's context")
	}
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	ns := "chaoslab-it-" + hex.EncodeToString(b)
	tg, err := New(t.Context(), &chaos.EnvironmentDescriptor{
		Kubeconfig: os.Getenv("CHAOS_LAB_IT_KUBECONFIG"), KubeContext: kctx, Namespace: ns, Label: "it",
		Components: comps,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tg.Close)
	ctx := t.Context()
	if _, err := tg.cs.CoreV1().Namespaces().Create(ctx,
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := tg.cs.CoreV1().Namespaces().Delete(ctx, ns, metav1.DeleteOptions{}); err != nil {
			t.Errorf("deleting %s: %v", ns, err)
		}
	})
	if err := setup(ctx, tg.cs, ns); err != nil {
		t.Fatal(err)
	}
	err = wait.PollUntilContextTimeout(ctx, time.Second, 3*time.Minute, true, func(ctx context.Context) (bool, error) {
		pods, lerr := tg.cs.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{})
		if lerr != nil || len(pods.Items) == 0 {
			return false, nil
		}
		for i := range pods.Items {
			if pods.Items[i].Status.Phase != corev1.PodRunning {
				return false, nil
			}
		}
		return true, nil
	})
	if err != nil {
		t.Fatalf("the pods in %s never ran: %v", ns, err)
	}
	return tg, ns
}

func TestIntegrationExec(t *testing.T) {
	tg, _ := itTarget(t)
	ctx := t.Context()
	exec := func(stdin string, argv ...string) *chaos.ExecReply {
		t.Helper()
		r, err := tg.Exec(ctx, &chaos.ExecReq{Component: "box", Argv: argv, Stdin: []byte(stdin)})
		if err != nil {
			t.Fatalf("exec %v: %v", argv, err)
		}
		return r
	}

	r := exec("", "echo", "hello")
	if r.GetExitCode() != 0 || string(r.GetStdout()) != "hello\n" || len(r.GetStderr()) != 0 {
		t.Errorf("echo: exit %d, stdout %q, stderr %q", r.GetExitCode(), r.GetStdout(), r.GetStderr())
	}
	// A failing command is a reply with its exit status, not an error, and
	// keeps both streams apart.
	r = exec("", "sh", "-c", "echo out; echo err >&2; exit 3")
	if r.GetExitCode() != 3 || string(r.GetStdout()) != "out\n" || string(r.GetStderr()) != "err\n" {
		t.Errorf("exit 3: exit %d, stdout %q, stderr %q", r.GetExitCode(), r.GetStdout(), r.GetStderr())
	}
	r = exec("piped in", "cat")
	if r.GetExitCode() != 0 || string(r.GetStdout()) != "piped in" {
		t.Errorf("stdin: exit %d, stdout %q", r.GetExitCode(), r.GetStdout())
	}
	// A command that is not there fails, whichever way the runtime says so.
	got, err := tg.Exec(ctx, &chaos.ExecReq{Component: "box", Argv: []string{"/no/such/command"}})
	if err == nil && got.GetExitCode() == 0 {
		t.Error("a missing command reported success")
	}
}

func TestIntegrationWipePaths(t *testing.T) {
	tg, _ := itTarget(t)
	ctx := t.Context()
	run := func(argv ...string) *chaos.ExecReply {
		t.Helper()
		r, err := tg.Exec(ctx, &chaos.ExecReq{Component: "box", Argv: argv})
		if err != nil {
			t.Fatalf("exec %v: %v", argv, err)
		}
		return r
	}
	if r := run("sh", "-c", "mkdir -p /tmp/data/sub && touch /tmp/data/sub/f /tmp/keep"); r.GetExitCode() != 0 {
		t.Fatalf("setup: exit %d: %s", r.GetExitCode(), r.GetStderr())
	}
	if _, err := tg.WipePaths(ctx, &chaos.WipeReq{Component: "box", Paths: []string{"/tmp/data"}}); err != nil {
		t.Fatal(err)
	}
	if r := run("test", "-e", "/tmp/data"); r.GetExitCode() == 0 {
		t.Error("/tmp/data survived the wipe")
	}
	if r := run("test", "-e", "/tmp/keep"); r.GetExitCode() != 0 {
		t.Error("the wipe removed /tmp/keep, which it was not given")
	}
	// rm -rf of a path it may not remove fails, and the wipe says so.
	_, err := tg.WipePaths(ctx, &chaos.WipeReq{Component: "box", Paths: []string{"/proc/1"}})
	if err == nil || !strings.Contains(err.Error(), "exit") {
		t.Errorf("wiping /proc/1: err = %v, want the failed rm reported", err)
	}
}

// PodMetric through a real port-forward: a busybox httpd serving a fixed
// exposition on the component's HTTP port and another on a second port.
func TestIntegrationPodMetric(t *testing.T) {
	const script = `mkdir -p /a /b
printf '# TYPE hits_total counter\nhits_total{code="200"} 12\nhits_total{code="503"} 3\n' > /a/metrics
printf '# TYPE depth gauge\ndepth 7\n' > /b/metrics
httpd -p 9090 -h /b
exec httpd -f -p 8080 -h /a`
	tg, _ := itEnv(t, map[string]*chaos.ComponentRef{"web": {Selector: map[string]string{"app": "web"}, HttpPort: 8080}},
		func(ctx context.Context, cs kubernetes.Interface, ns string) error {
			p := boxPod("web", corev1.RestartPolicyAlways)
			p.Spec.Containers[0].Command = []string{"sh", "-c", script}
			_, err := cs.CoreV1().Pods(ns).Create(ctx, p, metav1.CreateOptions{})
			return err
		})
	ctx := t.Context()
	var got *chaos.PodMetricReply
	err := wait.PollUntilContextTimeout(ctx, time.Second, time.Minute, true, func(ctx context.Context) (bool, error) {
		var err error
		got, err = tg.PodMetric(ctx, &chaos.PodMetricReq{
			Component: "web", MetricName: "hits_total", Labels: map[string]string{"code": "503"},
		})
		return err == nil, nil
	})
	if err != nil || len(got.GetValues()) != 1 || got.GetValues()[`code="503"`] != 3 {
		t.Fatalf("hits_total{code=503}: %v, %v", got.GetValues(), err)
	}
	other, err := tg.PodMetric(ctx, &chaos.PodMetricReq{Component: "web", Port: 9090, MetricName: "depth"})
	if err != nil || other.GetValues()[""] != 7 {
		t.Fatalf("depth on 9090: %v, %v", other.GetValues(), err)
	}
	if _, err := tg.PodMetric(
		ctx,
		&chaos.PodMetricReq{Component: "web", MetricName: "depth"},
	); status.Code(
		err,
	) != codes.NotFound {
		t.Errorf("depth on 8080 (it is on 9090 only): %v; want NotFound", err)
	}
}

// ContainerUsage on a real kubelet: a container spinning one core reads as
// about one core, and an idle one beside it as nearly none (the control).
func TestIntegrationContainerUsage(t *testing.T) {
	tg, _ := itEnv(t, map[string]*chaos.ComponentRef{
		"busy": {Selector: map[string]string{"app": "busy"}},
		"idle": {Selector: map[string]string{"app": "idle"}},
	}, func(ctx context.Context, cs kubernetes.Interface, ns string) error {
		busy := boxPod("busy", corev1.RestartPolicyAlways)
		busy.Spec.Containers[0].Command = []string{"sh", "-c", "while :; do :; done"}
		if _, err := cs.CoreV1().Pods(ns).Create(ctx, busy, metav1.CreateOptions{}); err != nil {
			return err
		}
		_, err := cs.CoreV1().Pods(ns).Create(ctx, boxPod("idle", corev1.RestartPolicyAlways), metav1.CreateOptions{})
		return err
	})
	ctx := t.Context()
	read := func(comp string) *chaos.ContainerUsage {
		t.Helper()
		var got *chaos.ContainerUsageReply
		err := wait.PollUntilContextTimeout(ctx, time.Second, 2*time.Minute, true, func(ctx context.Context) (bool, error) {
			var err error
			got, err = tg.ContainerUsage(ctx, &chaos.ContainerUsageReq{Component: comp})
			return err == nil && len(got.GetContainers()) == 1, nil
		})
		if err != nil {
			t.Fatalf("ContainerUsage %s: %v", comp, err)
		}
		return got.GetContainers()[0]
	}
	// cores between two samples the kubelet took at least 10s apart
	rate := func(comp string) float64 {
		t.Helper()
		a := read(comp)
		var b *chaos.ContainerUsage
		_ = wait.PollUntilContextTimeout(ctx, time.Second, 2*time.Minute, false, func(context.Context) (bool, error) {
			b = read(comp)
			return b.GetSampledAtMs()-a.GetSampledAtMs() >= 10_000, nil
		})
		dt := float64(b.GetSampledAtMs()-a.GetSampledAtMs()) / 1000
		if dt < 10 {
			t.Fatalf("%s: the kubelet's samples never moved 10s apart (%v, %v)", comp, a, b)
		}
		r := (b.GetCpuSeconds() - a.GetCpuSeconds()) / dt
		t.Logf("%s: %.3f cores over %.1fs, %.0f bytes", comp, r, dt, b.GetMemoryBytes())
		return r
	}
	if r := rate("busy"); r < 0.7 || r > 1.3 {
		t.Errorf("busy: %.3f cores; want about 1", r)
	}
	if r := rate("idle"); r > 0.1 {
		t.Errorf("idle: %.3f cores; want nearly 0", r)
	}
	if os.Getenv("CHAOS_LAB_IT_CHAOS_MESH") != "1" {
		return
	}
	// The point of ContainerUsage: a StressChaos stressor runs in the target
	// container's cgroup, so the idle container now reads as busy.
	h, err := tg.InjectChaosMesh(ctx, &chaos.ChaosMeshReq{
		Kind: "StressChaos", Component: "idle", Duration: "5m",
		SpecJson: `{"mode":"all","stressors":{"cpu":{"workers":1,"load":100}}}`,
	})
	if err != nil {
		t.Fatalf("StressChaos: %v", err)
	}
	defer func() { _, _ = tg.RevertChaosMesh(context.WithoutCancel(ctx), h) }() //nolint:errcheck // cleanup
	if ok, err := tg.WaitChaosInjected(ctx, h); err != nil || !ok.GetValue() {
		t.Fatalf("StressChaos not injected: %v, %v", ok, err)
	}
	if r := rate("idle"); r < 0.5 {
		t.Errorf("idle under StressChaos (1 worker, 100%%): %.3f cores; want the stressor's load", r)
	}
}
