// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package kubetarget

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/yaml"

	"github.com/blairham/chaos-lab/internal/targettest"
	"github.com/blairham/chaos-lab/pkg/chaos"
)

// These run against a real, throwaway cluster: CHAOS_LAB_IT_CONTEXT names its
// context (CHAOS_LAB_IT_KUBECONFIG its kubeconfig, else the default). Each test
// makes its own namespace and deletes it. Never point them at a cluster that
// matters. make integration runs them on a kind cluster of their own.

// itPrometheus names its port, and the Service names the pod's, so both lookups
// are exercised.
const itPrometheus = "monitoring/prometheus:web"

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
	with ...func(*chaos.EnvironmentDescriptor),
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
	desc := &chaos.EnvironmentDescriptor{
		Kubeconfig: os.Getenv("CHAOS_LAB_IT_KUBECONFIG"), KubeContext: kctx, Namespace: ns, Label: "it",
		Components: comps,
		// testdata/prometheus.yaml, which make integration applies.
		Endpoints: map[string]string{chaos.EndpointPrometheus: itPrometheus},
	}
	for _, w := range with {
		w(desc)
	}
	tg, err := New(t.Context(), desc)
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
	// As in a run, the usage source is chosen once the environment runs, and
	// checked against its containers.
	if desc.GetEndpoints()[chaos.EndpointPrometheus] != "" {
		tg.usageCheck = 30 * time.Second
		var last error
		// Prometheus may not have scraped yet, or not these pods.
		err = wait.PollUntilContextTimeout(ctx, time.Second, 3*time.Minute, true, func(ctx context.Context) (bool, error) {
			tg.usage, last = tg.usageSource(ctx)
			return last == nil, nil
		})
		if err != nil {
			t.Fatalf("Prometheus never had the environment's containers: %v", last)
		}
		t.Logf("container usage from Prometheus, matched by %s", tg.promMatch)
	} else if desc.GetKubeletUsage() {
		var uerr error
		if tg.usage, uerr = tg.usageSource(ctx); uerr != nil {
			t.Logf("no kubelet usage source: %v", uerr)
		}
	}
	return tg, ns
}

// itVcluster is whether the suite runs inside a vcluster (make integration
// IT_VCLUSTER=1), where the nodes' kubelets are vcluster's stand-ins.
var itVcluster = os.Getenv("CHAOS_LAB_IT_VCLUSTER") == "1"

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

// ContainerUsage from each source: a container spinning one core reads as about
// one core, and an idle one beside it as nearly none (the control).
func TestIntegrationContainerUsage(t *testing.T) {
	t.Run("prometheus", func(t *testing.T) { checkContainerUsage(t) })
	t.Run("kubelet", func(t *testing.T) {
		kubelet := func(d *chaos.EnvironmentDescriptor) { d.Endpoints, d.KubeletUsage = nil, true }
		if !itVcluster {
			checkContainerUsage(t, kubelet)
			return
		}
		// A vcluster's stand-in kubelet refuses the read without nodes/proxy
		// on the host: the source is found wanting up front, not mid-scenario.
		tg, _ := itEnv(t, map[string]*chaos.ComponentRef{"box": {Selector: map[string]string{"app": "box"}}}, oneBox, kubelet)
		info, err := tg.Info(t.Context(), &chaos.Empty{})
		if err != nil || contains(info.GetCapabilityNames(), chaos.CapContainerUsage) {
			t.Errorf("kubelet read in a vcluster: %v, %v; want no container-usage", info.GetCapabilityNames(), err)
		}
	})
	t.Run("none", func(t *testing.T) {
		tg, _ := itEnv(t, map[string]*chaos.ComponentRef{"box": {Selector: map[string]string{"app": "box"}}}, oneBox,
			func(d *chaos.EnvironmentDescriptor) { d.Endpoints = nil })
		info, err := tg.Info(t.Context(), &chaos.Empty{})
		if err != nil || contains(info.GetCapabilityNames(), chaos.CapContainerUsage) {
			t.Errorf("with no source: %v, %v; want no container-usage", info.GetCapabilityNames(), err)
		}
	})
}

func oneBox(ctx context.Context, cs kubernetes.Interface, ns string) error {
	_, err := cs.CoreV1().Pods(ns).Create(ctx, boxPod("box", corev1.RestartPolicyAlways), metav1.CreateOptions{})
	return err
}

func containerUsageTarget(t *testing.T, with ...func(*chaos.EnvironmentDescriptor)) *Target {
	t.Helper()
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
	}, with...)
	return tg
}

func checkContainerUsage(t *testing.T, with ...func(*chaos.EnvironmentDescriptor)) {
	t.Helper()
	tg := containerUsageTarget(t, with...)
	ctx := t.Context()
	if r := itRate(t, tg, "busy"); r < 0.7 || r > 1.3 {
		t.Errorf("busy: %.3f cores; want about 1", r)
	}
	if r := itRate(t, tg, "idle"); r > 0.1 {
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
	if r := itRate(t, tg, "idle"); r < 0.5 {
		t.Errorf("idle under StressChaos (1 worker, 100%%): %.3f cores; want the stressor's load", r)
	}
}

// itRate is comp's CPU in cores over at least 10s, from samples newer than the
// call: the second to appear was taken after the first was collected.
func itRate(t *testing.T, tg *Target, comp string) float64 {
	t.Helper()
	next := func(after *chaos.ContainerUsage, by int64) *chaos.ContainerUsage {
		t.Helper()
		var got *chaos.ContainerUsage
		err := wait.PollUntilContextTimeout(t.Context(), time.Second, 2*time.Minute, true,
			func(ctx context.Context) (bool, error) {
				r, err := tg.ContainerUsage(ctx, &chaos.ContainerUsageReq{Component: comp})
				if err != nil || len(r.GetContainers()) != 1 {
					return false, nil
				}
				got = r.GetContainers()[0]
				return got.GetSampledAtMs()-after.GetSampledAtMs() >= by, nil
			})
		if err != nil {
			t.Fatalf("%s: no sample %dms after %v: %v", comp, by, after, err)
		}
		return got
	}
	a := next(next(next(nil, 1), 1), 1)
	b := next(a, 10_000)
	dt := float64(b.GetSampledAtMs()-a.GetSampledAtMs()) / 1000
	r := (b.GetCpuSeconds() - a.GetCpuSeconds()) / dt
	t.Logf("%s: %.3f cores over %.1fs, %.0f bytes", comp, r, dt, b.GetMemoryBytes())
	return r
}

// docs/remote-rbac.yaml is enough: a user with those roles and nothing else
// runs the primitives, and cannot reach the kubelets.
func TestIntegrationRemoteRole(t *testing.T) {
	admin, ns := itEnv(t, map[string]*chaos.ComponentRef{"ctl": {Selector: map[string]string{"app": "ctl"}}},
		func(ctx context.Context, cs kubernetes.Interface, ns string) error {
			tmpl := boxPod("ctl", corev1.RestartPolicyAlways)
			tmpl.Spec.Containers[0].Command = []string{
				"sh",
				"-c",
				"mkdir /w && echo up > /w/ready && exec httpd -f -p 8080 -h /w",
			}
			_, err := cs.AppsV1().Deployments(ns).Create(ctx, &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Name: "ctl"},
				Spec: appsv1.DeploymentSpec{
					Selector: &metav1.LabelSelector{MatchLabels: tmpl.Labels},
					Template: corev1.PodTemplateSpec{ObjectMeta: tmpl.ObjectMeta, Spec: tmpl.Spec},
				},
			}, metav1.CreateOptions{})
			return err
		})
	applyRemoteRole(t, admin, ns)
	tg, err := New(t.Context(), &chaos.EnvironmentDescriptor{
		Kubeconfig:  runnerKubeconfig(t),
		KubeContext: os.Getenv("CHAOS_LAB_IT_CONTEXT"), Namespace: ns, Label: "it",
		Components: map[string]*chaos.ComponentRef{"ctl": {
			Selector: map[string]string{"app": "ctl"}, HttpPort: 8080, WorkloadKind: "Deployment", WorkloadName: "ctl",
		}},
		Endpoints: map[string]string{chaos.EndpointPrometheus: itPrometheus},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tg.Close)
	if _, err := tg.nodeMetrics(t.Context(), "any"); !apierrors.IsForbidden(err) {
		t.Fatalf("the runner reads a kubelet: %v; want Forbidden, or this test proves nothing", err)
	}
	targettest.Run(t, targettest.Fixture{Target: tg, Controlled: "ctl"})
	if c, err := tg.HttpReady(t.Context(), &chaos.Component{Component: "ctl"}); err != nil || c.GetCode() != 200 {
		t.Errorf("HttpReady: %v, %v", c, err)
	}
	if _, err := tg.LogLinesSince(t.Context(), &chaos.LogReq{Component: "ctl"}); err != nil {
		t.Errorf("LogLinesSince: %v", err)
	}
	if os.Getenv("CHAOS_LAB_IT_CHAOS_MESH") != "1" {
		return
	}
	h, err := tg.InjectChaosMesh(t.Context(), &chaos.ChaosMeshReq{
		Kind: "StressChaos", Component: "ctl", Duration: "5m",
		SpecJson: `{"mode":"all","stressors":{"cpu":{"workers":1,"load":100}}}`,
	})
	if err != nil {
		t.Fatalf("StressChaos: %v", err)
	}
	if ok, err := tg.WaitChaosInjected(t.Context(), h); err != nil || !ok.GetValue() {
		t.Errorf("StressChaos not injected: %v, %v", ok, err)
	}
	if _, err := tg.RevertChaosMesh(t.Context(), h); err != nil {
		t.Errorf("revert: %v", err)
	}
}

// applyRemoteRole creates docs/remote-rbac.yaml's objects, with ns for "shop".
func applyRemoteRole(t *testing.T, tg *Target, ns string) {
	t.Helper()
	raw, err := os.ReadFile("../../docs/remote-rbac.yaml")
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	applied := 0
	for _, doc := range strings.Split(string(raw), "\n---\n") {
		u := &unstructured.Unstructured{}
		if err := yaml.Unmarshal([]byte(doc), &u.Object); err != nil {
			t.Fatal(err)
		}
		if u.GetNamespace() == "shop" {
			u.SetNamespace(ns)
		}
		gvr := rbacv1.SchemeGroupVersion.WithResource(strings.ToLower(u.GetKind()) + "s")
		if _, err := tg.dyn.Resource(gvr).Namespace(u.GetNamespace()).Create(ctx, u, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		applied++
		if u.GetNamespace() != ns { // ns is deleted whole
			t.Cleanup(func() {
				_ = tg.dyn.Resource(gvr).Namespace(u.GetNamespace()). //nolint:errcheck // a throwaway cluster
											Delete(context.WithoutCancel(ctx), u.GetName(), metav1.DeleteOptions{})
			})
		}
	}
	if applied != 4 {
		t.Fatalf("applied %d objects; want the two roles and their bindings", applied)
	}
}

// runnerKubeconfig is the test kubeconfig acting as a member of
// chaos-lab-runners and of nothing else.
func runnerKubeconfig(t *testing.T) string {
	t.Helper()
	cfg, err := clientcmd.LoadFromFile(os.Getenv("CHAOS_LAB_IT_KUBECONFIG"))
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range cfg.AuthInfos {
		a.Impersonate, a.ImpersonateGroups = "runner", []string{"chaos-lab-runners"}
	}
	path := filepath.Join(t.TempDir(), "kubeconfig")
	if err := clientcmd.WriteToFile(*cfg, path); err != nil {
		t.Fatal(err)
	}
	return path
}
