// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kubetarget

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

func env(components map[string]*chaos.ComponentRef) *chaos.EnvironmentDescriptor {
	return &chaos.EnvironmentDescriptor{
		KubeContext: "kind-test", Namespace: "app", Label: "test-env",
		Components: components, CapabilityNames: []string{"custom-cap", chaos.CapKafkaAdmin},
	}
}

func apiRef() *chaos.ComponentRef {
	return &chaos.ComponentRef{
		Selector:     map[string]string{"app": "api"},
		WorkloadKind: "Deployment", WorkloadName: "api",
	}
}

func pod(name, ns string, lbl map[string]string, phase corev1.PodPhase, containers ...string) *corev1.Pod {
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: lbl},
		Status:     corev1.PodStatus{Phase: phase},
	}
	for _, c := range containers {
		p.Spec.Containers = append(p.Spec.Containers, corev1.Container{Name: c})
	}
	return p
}

func apiPod(name string) *corev1.Pod {
	return pod(name, "app", map[string]string{"app": "api"}, corev1.PodRunning, "api")
}

func newFake(e *chaos.EnvironmentDescriptor, objs ...runtime.Object) (*Target, *fake.Clientset) {
	cs := fake.NewClientset(objs...)
	tg := newWithClient(e, cs)
	tg.usageCheck, tg.usagePoll = time.Second, 10*time.Millisecond
	return tg, cs
}

func code(err error) codes.Code { return status.Code(err) }

// New must refuse an environment with no context: falling back to the current
// one would aim every fault at whatever cluster the laptop last pointed at.
func TestNewRequiresAKubeContext(t *testing.T) {
	kc := writeKubeconfig(t)
	t.Setenv("KUBECONFIG", kc)
	_, err := New(context.Background(), &chaos.EnvironmentDescriptor{Kubeconfig: kc})
	if err == nil || !strings.Contains(err.Error(), "no kube context") {
		t.Fatalf("New with no context: err = %v, want a refusal", err)
	}
}

func TestNewUsesTheNamedContext(t *testing.T) {
	kc := writeKubeconfig(t)
	tg, err := New(context.Background(), &chaos.EnvironmentDescriptor{Kubeconfig: kc, KubeContext: "other"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer tg.Close()
	if tg.restCfg.Host != "https://other.example:6443" {
		t.Fatalf("host = %q, want the named context's server, not the current one", tg.restCfg.Host)
	}
	if _, err := New(
		context.Background(),
		&chaos.EnvironmentDescriptor{Kubeconfig: kc, KubeContext: "missing"},
	); err == nil {
		t.Fatal("New with an unknown context succeeded")
	}
}

// writeKubeconfig writes a kubeconfig whose CURRENT context is "current", so a
// fallback to it is visible.
func writeKubeconfig(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config")
	cfg := `apiVersion: v1
kind: Config
current-context: current
clusters:
- name: current
  cluster: {server: "https://current.example:6443"}
- name: other
  cluster: {server: "https://other.example:6443"}
users:
- name: u
  user: {token: t}
contexts:
- name: current
  context: {cluster: current, user: u}
- name: other
  context: {cluster: other, user: u}
`
	if err := os.WriteFile(p, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestInfoAdvertisesBuiltinAndEnvironmentCaps(t *testing.T) {
	tg, _ := newFake(env(nil))
	ti, err := tg.Info(context.Background(), &chaos.Empty{})
	if err != nil {
		t.Fatal(err)
	}
	got := chaos.TargetCapabilityNames(ti)
	for _, want := range append(append([]string(nil), BuiltinCaps...), "custom-cap") {
		if !contains(got, want) {
			t.Errorf("capabilities %v lack %q", got, want)
		}
	}
	// The environment claims kafka-admin, but no broker answered.
	if contains(got, chaos.CapKafkaAdmin) {
		t.Errorf("capabilities %v offer kafka-admin with no broker", got)
	}
	if ti.GetLabel() != "test-env" {
		t.Errorf("label = %q, want test-env", ti.GetLabel())
	}
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func TestUnknownComponentIsInvalidArgumentNamingTheKnownOnes(t *testing.T) {
	tg, _ := newFake(
		env(map[string]*chaos.ComponentRef{"api": apiRef(), "db": {Selector: map[string]string{"app": "db"}}}),
	)
	_, err := tg.ListPods(context.Background(), &chaos.Component{Component: "apu"})
	if code(err) != codes.InvalidArgument || !strings.Contains(err.Error(), "api, db") {
		t.Fatalf("err = %v, want InvalidArgument listing api, db", err)
	}
}

// Pods are found by the component's selector in its namespace, never by name,
// and other components' pods are left out.
func TestListPodsUsesTheSelectorAndIsSorted(t *testing.T) {
	tg, _ := newFake(env(map[string]*chaos.ComponentRef{"api": apiRef()}),
		apiPod("api-b"), apiPod("api-a"),
		pod("db-0", "app", map[string]string{"app": "db"}, corev1.PodRunning, "db"),
		pod("api-other-ns", "elsewhere", map[string]string{"app": "api"}, corev1.PodRunning, "api"),
	)
	got, err := tg.ListPods(context.Background(), &chaos.Component{Component: "api"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.GetPods(), []string{"api-a", "api-b"}) {
		t.Fatalf("pods = %v, want [api-a api-b]", got.GetPods())
	}
}

// A component's own namespace overrides the environment's.
func TestComponentNamespaceOverridesTheEnvironments(t *testing.T) {
	ref := apiRef()
	ref.Namespace = "elsewhere"
	tg, _ := newFake(env(map[string]*chaos.ComponentRef{"api": ref}),
		apiPod("api-a"),
		pod("api-z", "elsewhere", map[string]string{"app": "api"}, corev1.PodRunning, "api"),
	)
	got, err := tg.ListPods(context.Background(), &chaos.Component{Component: "api"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.GetPods(), []string{"api-z"}) {
		t.Fatalf("pods = %v, want [api-z]", got.GetPods())
	}
}

func deletes(cs *fake.Clientset) map[string]*int64 {
	out := map[string]*int64{}
	for _, a := range cs.Actions() {
		if d, ok := a.(k8stesting.DeleteActionImpl); ok && d.GetResource().Resource == "pods" {
			out[d.GetName()] = d.DeleteOptions.GracePeriodSeconds
		}
	}
	return out
}

// owned gives a pod a controller, as a ReplicaSet's or StatefulSet's pods have.
func owned(p *corev1.Pod) *corev1.Pod {
	yes := true
	p.OwnerReferences = []metav1.OwnerReference{{
		APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "api-rs", UID: "rs-uid", Controller: &yes,
	}}
	return p
}

func TestHardKillDeletesEveryControlledPodWithNoGrace(t *testing.T) {
	tg, cs := newFake(env(map[string]*chaos.ComponentRef{"api": apiRef()}),
		owned(apiPod("api-a")), owned(apiPod("api-b")),
		pod("db-0", "app", map[string]string{"app": "db"}, corev1.PodRunning, "db"),
	)
	if _, err := tg.HardKill(context.Background(), &chaos.Component{Component: "api"}); err != nil {
		t.Fatal(err)
	}
	d := deletes(cs)
	if len(d) != 2 || d["api-a"] == nil || *d["api-a"] != 0 || d["api-b"] == nil || *d["api-b"] != 0 {
		t.Fatalf("deletes = %v, want api-a and api-b at grace 0", d)
	}
}

// Without Chaos Mesh, deleting a bare pod is not a kill: nothing brings it
// back. HardKill refuses before touching any pod, even the controlled one.
func TestHardKillRefusesBarePodsWithoutChaosMesh(t *testing.T) {
	tg, cs := newFake(env(map[string]*chaos.ComponentRef{"api": apiRef()}),
		owned(apiPod("api-a")), apiPod("api-b"))
	_, err := tg.HardKill(context.Background(), &chaos.Component{Component: "api"})
	if status.Code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "api-b") {
		t.Fatalf("err = %v, want FailedPrecondition naming api-b", err)
	}
	if d := deletes(cs); len(d) != 0 {
		t.Fatalf("deleted %v; a refused kill must delete nothing", d)
	}
}

// DeletePod may only delete an instance of the named component: a generic
// primitive must not reach any pod in the namespace.
func TestDeletePodRefusesAPodOfAnotherComponent(t *testing.T) {
	tg, cs := newFake(env(map[string]*chaos.ComponentRef{"api": apiRef()}),
		apiPod("api-a"),
		pod("db-0", "app", map[string]string{"app": "db"}, corev1.PodRunning, "db"),
	)
	_, err := tg.DeletePod(context.Background(), &chaos.DeletePodReq{Component: "api", Pod: "db-0"})
	if code(err) != codes.InvalidArgument {
		t.Fatalf("err = %v, want InvalidArgument", err)
	}
	if d := deletes(cs); len(d) != 0 {
		t.Fatalf("deleted %v, want nothing", d)
	}
}

func TestDeletePodGracefulUsesThePodsGrace(t *testing.T) {
	tg, cs := newFake(env(map[string]*chaos.ComponentRef{"api": apiRef()}), apiPod("api-a"))
	if _, err := tg.DeletePod(
		context.Background(),
		&chaos.DeletePodReq{Component: "api", Pod: "api-a", Graceful: true},
	); err != nil {
		t.Fatal(err)
	}
	d := deletes(cs)
	if g, ok := d["api-a"]; !ok || g != nil {
		t.Fatalf("deletes = %v, want api-a with no grace override", d)
	}
}

func TestPodReadyReadsTheReadyCondition(t *testing.T) {
	ready := apiPod("api-a")
	ready.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	notReady := apiPod("api-b")
	notReady.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionFalse}}
	tg, _ := newFake(env(map[string]*chaos.ComponentRef{"api": apiRef()}), ready, notReady,
		pod("db-0", "app", map[string]string{"app": "db"}, corev1.PodRunning, "db"))
	for name, want := range map[string]bool{"api-a": true, "api-b": false} {
		got, err := tg.PodReady(context.Background(), &chaos.PodRef{Component: "api", Pod: name})
		if err != nil || got.GetValue() != want {
			t.Errorf("PodReady(%s) = %v, %v; want %v", name, got.GetValue(), err, want)
		}
	}
	if _, err := tg.PodReady(
		context.Background(),
		&chaos.PodRef{Component: "api", Pod: "db-0"},
	); code(
		err,
	) != codes.InvalidArgument {
		t.Errorf("PodReady of another component's pod: err = %v, want InvalidArgument", err)
	}
}

func TestScalePatchesTheWorkloadsReplicas(t *testing.T) {
	sts := &chaos.ComponentRef{Selector: map[string]string{"app": "db"}, WorkloadKind: "StatefulSet", WorkloadName: "db"}
	tg, cs := newFake(env(map[string]*chaos.ComponentRef{"api": apiRef(), "db": sts}),
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "app"}},
		&appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "app"}},
	)
	ctx := context.Background()
	if _, err := tg.Scale(ctx, &chaos.ScaleReq{Component: "api", Replicas: 3}); err != nil {
		t.Fatal(err)
	}
	if _, err := tg.GracefulStop(ctx, &chaos.Component{Component: "db"}); err != nil {
		t.Fatal(err)
	}
	d, _ := cs.AppsV1().Deployments("app").Get(ctx, "api", metav1.GetOptions{})
	s, _ := cs.AppsV1().StatefulSets("app").Get(ctx, "db", metav1.GetOptions{})
	if d.Spec.Replicas == nil || *d.Spec.Replicas != 3 || s.Spec.Replicas == nil || *s.Spec.Replicas != 0 {
		t.Fatalf("replicas: deployment %v, statefulset %v; want 3 and 0", d.Spec.Replicas, s.Spec.Replicas)
	}
}

func TestScaleWithoutAWorkloadNamesTheComponent(t *testing.T) {
	tg, _ := newFake(env(map[string]*chaos.ComponentRef{"api": {Selector: map[string]string{"app": "api"}}}))
	_, err := tg.Scale(context.Background(), &chaos.ScaleReq{Component: "api", Replicas: 1})
	if code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), `"api"`) {
		t.Fatalf("err = %v, want FailedPrecondition naming api", err)
	}
}

// The fake clientset answers every log read with "fake logs".
func TestLogLinesSinceReadsEveryPodOrJustOne(t *testing.T) {
	tg, cs := newFake(env(map[string]*chaos.ComponentRef{"api": apiRef()}), apiPod("api-a"), apiPod("api-b"))
	all, err := tg.LogLinesSince(context.Background(), &chaos.LogReq{Component: "api"})
	if err != nil || len(all.GetLines()) != 2 {
		t.Fatalf("all pods: %v, %v; want 2 lines", all.GetLines(), err)
	}
	cs.ClearActions()
	one, err := tg.LogLinesSince(context.Background(), &chaos.LogReq{Component: "api", Pod: "api-b"})
	if err != nil || len(one.GetLines()) != 1 {
		t.Fatalf("one pod: %v, %v; want 1 line", one.GetLines(), err)
	}
	if _, err := tg.LogLinesSince(
		context.Background(),
		&chaos.LogReq{Component: "api", Pod: "nope"},
	); code(
		err,
	) != codes.InvalidArgument {
		t.Fatalf("unknown pod: err = %v, want InvalidArgument", err)
	}
}

func TestChooseContainer(t *testing.T) {
	cases := []struct {
		name       string
		ref        string
		want       string
		containers []string
		wantErr    bool
	}{
		{name: "descriptor names it", containers: []string{"sidecar", "main"}, ref: "main", want: "main"},
		{name: "descriptor names a missing one", containers: []string{"api"}, ref: "main", wantErr: true},
		{name: "named like the component", containers: []string{"sidecar", "api"}, want: "api"},
		{name: "only container", containers: []string{"server"}, want: "server"},
		{name: "ambiguous", containers: []string{"a", "b"}, wantErr: true},
	}
	for _, c := range cases {
		p := pod("p", "app", nil, corev1.PodRunning, c.containers...)
		got, err := chooseContainer(p, "api", &chaos.ComponentRef{Container: c.ref})
		if (err != nil) != c.wantErr || got != c.want {
			t.Errorf("%s: got %q, %v; want %q (error %t)", c.name, got, err, c.want, c.wantErr)
		}
	}
}

func TestWaitForCrashLoop(t *testing.T) {
	looping := apiPod("api-a")
	looping.Status.ContainerStatuses = []corev1.ContainerStatus{{
		Name: "api", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
	}}
	tg, _ := newFake(env(map[string]*chaos.ComponentRef{"api": apiRef()}), looping)
	got, err := tg.WaitForCrashLoop(context.Background(), &chaos.CrashReq{Component: "api", TimeoutMs: 1})
	if err != nil || !got.GetValue() {
		t.Fatalf("crash-looping pod: %v, %v; want true", got.GetValue(), err)
	}

	healthy, _ := newFake(env(map[string]*chaos.ComponentRef{"api": apiRef()}), apiPod("api-a"))
	got, err = healthy.WaitForCrashLoop(context.Background(), &chaos.CrashReq{Component: "api", TimeoutMs: 1})
	if err != nil || got.GetValue() {
		t.Fatalf("healthy pod: %v, %v; want false", got.GetValue(), err)
	}
}

// fakeForwarder hands out the address of a local HTTP server, recording the
// pods it forwarded to. It can be told which of those pods are "gone".
type fakeForwarder struct {
	dead  map[string]bool
	addr  string
	calls []string
	mu    sync.Mutex
}

func (f *fakeForwarder) forward(_ context.Context, _, pod string, _ int) (string, func(), error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, pod)
	if f.dead[pod] {
		// An address nothing listens on: the request fails at the transport.
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return "", nil, err
		}
		addr := l.Addr().String()
		_ = l.Close()
		return addr, func() {}, nil
	}
	return f.addr, func() {}, nil
}

func TestHttpReadyUsesTheReadyPathAndCachesTheForward(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	ref := apiRef()
	ref.HttpPort = 8080
	tg, _ := newFake(env(map[string]*chaos.ComponentRef{"api": ref}), apiPod("api-a"))
	fw := &fakeForwarder{addr: strings.TrimPrefix(srv.URL, "http://")}
	tg.forward = fw.forward
	for range 2 {
		got, err := tg.HttpReady(context.Background(), &chaos.Component{Component: "api"})
		if err != nil || got.GetCode() != http.StatusServiceUnavailable {
			t.Fatalf("HttpReady = %v, %v; want 503", got.GetCode(), err)
		}
	}
	if !reflect.DeepEqual(paths, []string{"/ready", "/ready"}) || len(fw.calls) != 1 {
		t.Fatalf("paths = %v, forwards = %v; want two /ready over one forward", paths, fw.calls)
	}
}

// After a HardKill the cached forward points at a pod that is gone. The next
// request must re-forward to a live pod once, not fail for the rest of the run.
func TestHttpRequestReforwardsOnceAfterATransportFailure(t *testing.T) {
	srv := httptest.NewServer(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }),
	)
	defer srv.Close()
	ref := apiRef()
	ref.HttpPort = 8080
	tg, cs := newFake(env(map[string]*chaos.ComponentRef{"api": ref}), apiPod("api-a"))
	fw := &fakeForwarder{addr: strings.TrimPrefix(srv.URL, "http://"), dead: map[string]bool{"api-a": true}}
	tg.forward = fw.forward
	ctx := context.Background()
	if _, err := tg.HttpRequest(ctx, &chaos.HttpReq{Component: "api", Path: "/"}); err == nil {
		t.Fatal("request to a dead forward succeeded")
	}
	// The pod is replaced, as its Deployment would.
	_ = cs.CoreV1().Pods("app").Delete(ctx, "api-a", metav1.DeleteOptions{})
	_, _ = cs.CoreV1().Pods("app").Create(ctx, apiPod("api-b"), metav1.CreateOptions{})
	got, err := tg.HttpRequest(ctx, &chaos.HttpReq{Component: "api", Path: "/"})
	if err != nil || got.GetCode() != http.StatusOK {
		t.Fatalf("after replacement: %v, %v; want 200", got.GetCode(), err)
	}
	if fw.calls[len(fw.calls)-1] != "api-b" {
		t.Fatalf("forwards = %v, want the last one to api-b", fw.calls)
	}
}

// An HTTP error status is the component answering; it is never retried.
func TestHttpRequestDoesNotRetryAnHTTPError(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	ref := apiRef()
	ref.HttpPort = 8080
	tg, _ := newFake(env(map[string]*chaos.ComponentRef{"api": ref}), apiPod("api-a"))
	tg.forward = (&fakeForwarder{addr: strings.TrimPrefix(srv.URL, "http://")}).forward
	got, err := tg.HttpRequest(context.Background(), &chaos.HttpReq{Component: "api", Path: "/"})
	if err != nil || got.GetCode() != 500 || hits != 1 {
		t.Fatalf("got %v, %v after %d hits; want one 500", got.GetCode(), err, hits)
	}
}

func TestHttpPortFallsBackToTheContainersFirstPort(t *testing.T) {
	p := apiPod("api-a")
	p.Spec.Containers[0].Ports = []corev1.ContainerPort{{ContainerPort: 9090}, {ContainerPort: 9091}}
	got, err := httpPort(p, "api", apiRef())
	if err != nil || got != 9090 {
		t.Fatalf("httpPort = %d, %v; want 9090", got, err)
	}
	if _, err := httpPort(apiPod("api-b"), "api", apiRef()); code(err) != codes.FailedPrecondition {
		t.Fatalf("no port anywhere: err = %v, want FailedPrecondition", err)
	}
}

type recordedExec struct {
	pod, container string
	argv           []string
}

func TestExecPicksARunningPodAndItsContainer(t *testing.T) {
	pending := pod("api-a", "app", map[string]string{"app": "api"}, corev1.PodPending, "api")
	running := pod("api-b", "app", map[string]string{"app": "api"}, corev1.PodRunning, "sidecar", "api")
	tg, _ := newFake(env(map[string]*chaos.ComponentRef{"api": apiRef()}), pending, running)
	var got recordedExec
	tg.exec = func(_ context.Context, _, pod, container string, argv []string, _ []byte) (*chaos.ExecReply, error) {
		got = recordedExec{pod, container, argv}
		return &chaos.ExecReply{ExitCode: 3}, nil
	}
	reply, err := tg.Exec(context.Background(), &chaos.ExecReq{Component: "api", Argv: []string{"true"}})
	if err != nil || reply.GetExitCode() != 3 {
		t.Fatalf("Exec = %v, %v; want exit 3 as a result", reply, err)
	}
	if got.pod != "api-b" || got.container != "api" {
		t.Fatalf("exec'd %s/%s, want api-b/api", got.pod, got.container)
	}
}

func TestWipePathsRunsRmInEveryRunningPod(t *testing.T) {
	tg, _ := newFake(env(map[string]*chaos.ComponentRef{"api": apiRef()}), apiPod("api-a"), apiPod("api-b"),
		pod("api-c", "app", map[string]string{"app": "api"}, corev1.PodPending, "api"))
	var got []recordedExec
	tg.exec = func(_ context.Context, _, pod, container string, argv []string, _ []byte) (*chaos.ExecReply, error) {
		got = append(got, recordedExec{pod, container, argv})
		return &chaos.ExecReply{}, nil
	}
	if _, err := tg.WipePaths(
		context.Background(),
		&chaos.WipeReq{Component: "api", Paths: []string{"/data/store"}},
	); err != nil {
		t.Fatal(err)
	}
	want := []recordedExec{
		{"api-a", "api", []string{"rm", "-rf", "--", "/data/store"}},
		{"api-b", "api", []string{"rm", "-rf", "--", "/data/store"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("execs = %v, want %v", got, want)
	}
}

func TestWipePathsReportsAFailedRm(t *testing.T) {
	tg, _ := newFake(env(map[string]*chaos.ComponentRef{"api": apiRef()}), apiPod("api-a"))
	tg.exec = func(context.Context, string, string, string, []string, []byte) (*chaos.ExecReply, error) {
		return &chaos.ExecReply{ExitCode: 1, Stderr: []byte("read-only file system")}, nil
	}
	_, err := tg.WipePaths(context.Background(), &chaos.WipeReq{Component: "api", Paths: []string{"/x"}})
	if err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("err = %v, want the rm failure", err)
	}
}

func TestCloseStopsEveryForward(t *testing.T) {
	tg, _ := newFake(env(nil))
	stopped := 0
	tg.forwards["a"] = &openForward{stop: func() { stopped++ }}
	tg.forwards["b"] = &openForward{stop: func() { stopped++ }}
	tg.Close()
	if stopped != 2 || len(tg.forwards) != 0 {
		t.Fatalf("stopped %d, %d left; want 2 and 0", stopped, len(tg.forwards))
	}
}

// ListPods carries each pod's UID and summed restart count, so a scenario can
// tell a container restarted in place from a pod that was replaced.
func TestListPodsReportsUIDsAndRestarts(t *testing.T) {
	a, b := apiPod("api-a"), apiPod("api-b")
	a.UID, b.UID = "uid-a", "uid-b"
	a.Status.ContainerStatuses = []corev1.ContainerStatus{
		{Name: "api", RestartCount: 2, Ready: true},
		{Name: "side", RestartCount: 1},
	}
	a.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	tg, _ := newFake(env(map[string]*chaos.ComponentRef{"api": apiRef()}), a, b)
	got, err := tg.ListPods(context.Background(), &chaos.Component{Component: "api"})
	if err != nil {
		t.Fatal(err)
	}
	st := got.GetStatuses()
	if len(st) != 2 || len(got.GetPods()) != 2 {
		t.Fatalf("pods %v, statuses %v", got.GetPods(), st)
	}
	if st[0].GetName() != "api-a" || st[0].GetUid() != "uid-a" || st[0].GetRestarts() != 3 || !st[0].GetReady() {
		t.Errorf("api-a status = %v, want uid-a, 3 restarts (summed), ready", st[0])
	}
	if st[1].GetUid() != "uid-b" || st[1].GetRestarts() != 0 || st[1].GetReady() {
		t.Errorf("api-b status = %v", st[1])
	}
}

// A component that cannot be reached is not ready: HttpReady answers 0, so a
// scenario polling for readiness while a killed
// component restarts keeps polling instead of failing. A mistake in the
// request is still an error, and so is a canceled run.
func TestHttpReadyAnswersZeroWhileUnreachable(t *testing.T) {
	ref := apiRef()
	ref.HttpPort = 8080
	ctx := context.Background()

	refused, _ := newFake(env(map[string]*chaos.ComponentRef{"api": ref}), apiPod("api-a"))
	refused.forward = (&fakeForwarder{dead: map[string]bool{"api-a": true}}).forward
	if got, err := refused.HttpReady(ctx, &chaos.Component{Component: "api"}); err != nil || got.GetCode() != 0 {
		t.Errorf("connection refused: %v, %v; want 0 and no error", got.GetCode(), err)
	}

	pending := apiPod("api-a")
	pending.Status.Phase = corev1.PodPending
	noPod, _ := newFake(env(map[string]*chaos.ComponentRef{"api": ref}), pending)
	if got, err := noPod.HttpReady(ctx, &chaos.Component{Component: "api"}); err != nil || got.GetCode() != 0 {
		t.Errorf("no Running pod: %v, %v; want 0 and no error", got.GetCode(), err)
	}

	if _, err := refused.HttpReady(ctx, &chaos.Component{Component: "nope"}); status.Code(err) != codes.InvalidArgument {
		t.Errorf("unknown component: %v; want InvalidArgument", err)
	}
	// No HTTP port declared anywhere: found only after the pod is chosen, so it
	// goes through the same path an unreachable component does, and must not
	// pass for "not ready yet".
	noPort, _ := newFake(env(map[string]*chaos.ComponentRef{"api": apiRef()}), apiPod("api-a"))
	noPort.forward = refused.forward
	if _, err := noPort.HttpReady(ctx, &chaos.Component{Component: "api"}); status.Code(err) != codes.FailedPrecondition {
		t.Errorf("no HTTP port: %v; want FailedPrecondition, not 0", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := refused.HttpReady(canceled, &chaos.Component{Component: "api"}); err == nil {
		t.Error("a canceled run got an answer; want its error")
	}
}
