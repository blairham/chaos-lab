// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kubetarget

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

func TestParsePrometheus(t *testing.T) {
	for in, want := range map[string]*prometheus{
		"monitoring/prometheus:9090":       {svc: serviceAddr{namespace: "monitoring", service: "prometheus", port: "9090"}},
		"monitoring/prometheus:web":        {svc: serviceAddr{namespace: "monitoring", service: "prometheus", port: "web"}},
		"http://127.0.0.1:9090":            {url: "http://127.0.0.1:9090"},
		"https://prom.example.com/prefix/": {url: "https://prom.example.com/prefix"},
	} {
		if got, err := parsePrometheus(in); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%q = %+v, %v; want %+v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "prometheus:9090", "monitoring/prometheus", "a/b/c:1", "ftp://x", "http://", "/p:1", "m/:1", "m/p:"} {
		if got, err := parsePrometheus(in); err == nil {
			t.Errorf("%q = %+v; want an error", in, got)
		}
	}
}

// fakeProm answers CPU queries with cpu, memory ones with mem and the probe
// with probe, each the result array of a matrix.
func fakeProm(t *testing.T, probe, cpu, mem string) (srv *httptest.Server, queries *[]string) {
	t.Helper()
	queries = &[]string{}
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("query")
		*queries = append(*queries, q)
		result := cpu
		switch {
		case r.URL.Path != "/api/v1/query":
			w.WriteHeader(http.StatusNotFound)
			return
		case strings.HasPrefix(q, "topk("):
			result = probe
		case strings.HasPrefix(q, memorySeries):
			result = mem
		}
		_, _ = w.Write(
			[]byte(`{"status":"success","data":{"resultType":"matrix","result":[` + result + `]}}`),
		) //nolint:errcheck // a test server
	}))
	t.Cleanup(srv.Close)
	return srv, queries
}

const anySeries = `{"metric":{"container":"x"},"values":[[1700000000,"1"]]}`

func promService() *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "prometheus", Namespace: "monitoring"},
		Spec: corev1.ServiceSpec{
			Selector: map[string]string{"app": "prom"},
			Ports:    []corev1.ServicePort{{Name: "web", Port: 80, TargetPort: intstr.FromString("http")}},
		},
	}
}

func promPod(name string) *corev1.Pod {
	p := pod(name, "monitoring", map[string]string{"app": "prom"}, corev1.PodRunning, "prometheus")
	p.Spec.Containers[0].Ports = []corev1.ContainerPort{{Name: "http", ContainerPort: 9090}}
	return p
}

func promEnv() *chaos.EnvironmentDescriptor {
	e := env(map[string]*chaos.ComponentRef{"api": apiRef()})
	e.Endpoints = map[string]string{chaos.EndpointPrometheus: "monitoring/prometheus:web"}
	return e
}

func TestPrometheusUsage(t *testing.T) {
	srv, queries := fakeProm(
		t,
		anySeries,
		// api restarted: the old container's series is still there, and higher.
		`{"metric":{"namespace":"app","pod":"api-a","container":"api","id":"old"},"values":[[1700000000.5,"90"],[1700000010.5,"99"]]},
		 {"metric":{"namespace":"app","pod":"api-a","container":"api","id":"new"},"values":[[1700000020.25,"1.5"],[1700000030.25,"2.5"]]},
		 {"metric":{"namespace":"app","pod":"api-a","container":"setup"},"values":[[1700000001,"3"]]}`,
		`{"metric":{"namespace":"app","pod":"api-a","container":"api","id":"new"},"values":[[1700000031,"4096"]]}`,
	)
	a := onNode(apiPod("api-a"), "n")
	a.Status.InitContainerStatuses = []corev1.ContainerStatus{
		{Name: "setup", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{}}},
	}
	tg, _ := newFake(promEnv(), a, promService(), promPod("prom-0"))
	fw := &fakeForwarder{addr: strings.TrimPrefix(srv.URL, "http://")}
	tg.forward = fw.forward
	var err error
	if tg.usage, err = tg.usageSource(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, err := tg.ContainerUsage(t.Context(), &chaos.ContainerUsageReq{Component: "api"})
	if err != nil || len(got.GetContainers()) != 1 {
		t.Fatalf("got %v, %v; want only the running container", got.GetContainers(), err)
	}
	u := got.GetContainers()[0]
	if u.GetPod() != "api-a" || u.GetContainer() != "api" || u.GetCpuSeconds() != 2.5 ||
		u.GetMemoryBytes() != 4096 || u.GetSampledAtMs() != 1700000030250 {
		t.Errorf("got %v; want the new container's last CPU sample, at its own time", u)
	}
	if !reflect.DeepEqual(fw.calls, []string{"prom-0"}) {
		t.Errorf("forwards %v; want one, reused", fw.calls)
	}
	for _, q := range (*queries)[1:] {
		if !strings.Contains(q, `namespace="app",pod=~"api-a"`) {
			t.Errorf("query %s is not limited to the component's pods", q)
		}
	}
}

func TestPrometheusForwardIsReplacedWhenItsPodGoes(t *testing.T) {
	srv, _ := fakeProm(t, anySeries, "", "")
	tg, cs := newFake(promEnv(), promService(), promPod("prom-0"))
	fw := &fakeForwarder{addr: strings.TrimPrefix(srv.URL, "http://")}
	tg.forward = fw.forward
	if _, err := tg.usageSource(t.Context()); err != nil {
		t.Fatal(err)
	}
	tg.dropForward(prometheusForward)
	fw.dead = map[string]bool{"prom-0": true}
	if _, err := tg.promForward(t.Context()); err != nil { // cache a dead one
		t.Fatal(err)
	}
	_ = cs.CoreV1().
		Pods("monitoring").
		Delete(t.Context(), "prom-0", metav1.DeleteOptions{})
		//nolint:errcheck // a fake
	_, _ = cs.CoreV1().
		Pods("monitoring").
		Create(t.Context(), promPod("prom-1"), metav1.CreateOptions{})
		//nolint:errcheck // a fake
	if _, err := tg.promQuery(t.Context(), "topk(1, x)"); err != nil {
		t.Errorf("after the pod was replaced: %v", err)
	}
}

// container-usage is advertised exactly when a source answers.
func TestUsageSource(t *testing.T) {
	good, _ := fakeProm(t, anySeries, "", "")
	noCadvisor, _ := fakeProm(t, "", "", "")
	kubelet := func(allowed bool) func(*Target) {
		return func(tg *Target) {
			tg.env.KubeletUsage = true
			cs, ok := tg.cs.(*fake.Clientset)
			if !ok {
				t.Fatal("not a fake clientset")
			}
			cs.PrependReactor("create", "selfsubjectaccessreviews",
				func(k8stesting.Action) (bool, runtime.Object, error) {
					return true, &authv1.SelfSubjectAccessReview{Status: authv1.SubjectAccessReviewStatus{Allowed: allowed}}, nil
				})
		}
	}
	url := func(u string) func(*Target) {
		return func(tg *Target) { tg.env.Endpoints = map[string]string{chaos.EndpointPrometheus: u} }
	}
	for name, tc := range map[string]struct {
		setup func(*Target)
		why   string // "" when it works
	}{
		"nothing configured":          {func(*Target) {}, "names no prometheus"},
		"prometheus":                  {url(good.URL), ""},
		"prometheus without cAdvisor": {url(noCadvisor.URL), "does not scrape"},
		"prometheus down":             {url("http://127.0.0.1:1"), "prometheus"},
		"prometheus malformed":        {url("prometheus"), "want <namespace>"},
		"kubelet allowed":             {kubelet(true), ""},
		"kubelet denied":              {kubelet(false), "nodes/proxy"},
	} {
		t.Run(name, func(t *testing.T) {
			e := env(nil)
			e.CapabilityNames = append(e.CapabilityNames, chaos.CapContainerUsage) // a claim alone is not enough
			tg, _ := newFake(e)
			tc.setup(tg)
			usage, err := tg.usageSource(context.Background())
			if (tc.why == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.why)) {
				t.Fatalf("source error %v; want %q", err, tc.why)
			}
			tg.usage = usage
			info, err := tg.Info(context.Background(), &chaos.Empty{})
			if err != nil {
				t.Fatal(err)
			}
			if got := contains(info.GetCapabilityNames(), chaos.CapContainerUsage); got != (tc.why == "") {
				t.Errorf("advertised: %v", got)
			}
		})
	}
}

// promAnswering serves the probe's series, then whatever answer says for
// each query, recording them.
func promAnswering(t *testing.T, probe string, answer func(q string) string) (srv *httptest.Server, queries *[]string) {
	t.Helper()
	queries = &[]string{}
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("query")
		*queries = append(*queries, q)
		result := probe
		if !strings.HasPrefix(q, "topk(") {
			result = answer(q)
		}
		_, _ = w.Write(
			[]byte(`{"status":"success","data":{"resultType":"matrix","result":[` + result + `]}}`),
		) //nolint:errcheck // a test server
	}))
	t.Cleanup(srv.Close)
	return srv, queries
}

// withID gives the pod's containers running statuses with these IDs.
func withID(p *corev1.Pod, ids ...string) *corev1.Pod {
	for i, c := range p.Spec.Containers {
		p.Status.ContainerStatuses = append(p.Status.ContainerStatuses, corev1.ContainerStatus{
			Name: c.Name, ContainerID: "containerd://" + ids[i],
			State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
		})
	}
	return p
}

func urlEnv(u string) *chaos.EnvironmentDescriptor {
	e := env(map[string]*chaos.ComponentRef{"api": apiRef()})
	e.Endpoints = map[string]string{chaos.EndpointPrometheus: u}
	return e
}

// Seen from a vcluster's host, a pod has another namespace and name; its
// container ID is the same, and is what the query matches.
func TestPrometheusUsageMatchesByContainerID(t *testing.T) {
	const id = "4defe3aee3bf"
	hostSeries := func(label, value string) string {
		return `{"metric":{"namespace":"vc-host","pod":"api-a-x-app-x-rig","container":"api","` + label + `":"` + value + `"},"values":[[1700000010,"7"]]}`
	}
	for name, tc := range map[string]struct {
		label, value, query string
		want                promMatch
	}{
		"name label":   {"name", id, `{name=~"` + id + `"}`, matchName},
		"cgroup label": {"id", "/kubepods.slice/cri-containerd-" + id + ".scope", `{id=~".*(` + id + `).*"}`, matchCgroup},
	} {
		t.Run(name, func(t *testing.T) {
			series := hostSeries(tc.label, tc.value)
			srv, queries := promAnswering(t, series, func(q string) string {
				if strings.Contains(q, tc.query) {
					return series
				}
				return ""
			})
			tg, _ := newFake(urlEnv(srv.URL), withID(onNode(apiPod("api-a"), "n"), id))
			var err error
			if tg.usage, err = tg.usageSource(t.Context()); err != nil {
				t.Fatal(err)
			}
			if tg.promMatch != tc.want {
				t.Errorf("match %v; want %v", tg.promMatch, tc.want)
			}
			got, err := tg.ContainerUsage(t.Context(), &chaos.ContainerUsageReq{Component: "api"})
			if err != nil || len(got.GetContainers()) != 1 {
				t.Fatalf("got %v, %v; queries %q", got.GetContainers(), err, *queries)
			}
			if u := got.GetContainers()[0]; u.GetPod() != "api-a" || u.GetContainer() != "api" || u.GetCpuSeconds() != 7 {
				t.Errorf("got %v; want the cluster's own names for the host's series", u)
			}
		})
	}
}

// A container whose status has no ID yet is asked for by pod, beside the
// others by ID.
func TestPrometheusUsageAsksForANewContainerByPod(t *testing.T) {
	probe := `{"metric":{"container":"x","name":"abc"},"values":[[1700000000,"1"]]}`
	srv, queries := promAnswering(t, probe, func(q string) string {
		switch {
		case strings.Contains(q, `name=~"aaa"`):
			return `{"metric":{"name":"aaa"},"values":[[1700000010,"2"]]}`
		case strings.Contains(q, `pod=~"api-b"`):
			return `{"metric":{"namespace":"app","pod":"api-b","container":"api"},"values":[[1700000010,"3"]]}`
		}
		return ""
	})
	tg, _ := newFake(urlEnv(srv.URL), withID(onNode(apiPod("api-a"), "n"), "aaa"), onNode(apiPod("api-b"), "n"))
	var err error
	if tg.usage, err = tg.usageSource(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, err := tg.ContainerUsage(t.Context(), &chaos.ContainerUsageReq{Component: "api"})
	if err != nil || len(got.GetContainers()) != 2 {
		t.Fatalf("got %v, %v; queries %q", got.GetContainers(), err, *queries)
	}
}

// A Prometheus that answers but has none of the environment's containers is
// not a source: it scrapes other nodes, or its names cannot be matched.
func TestUsageSourceChecksTheEnvironmentsOwnContainers(t *testing.T) {
	probe := `{"metric":{"container":"x"},"values":[[1700000000,"1"]]}` // no name or id: matched by pod
	srv, _ := promAnswering(t, probe, func(string) string { return "" })
	tg, _ := newFake(urlEnv(srv.URL), onNode(apiPod("api-a"), "n"))
	tg.usageCheck = 50 * time.Millisecond
	_, err := tg.usageSource(t.Context())
	if err == nil || !strings.Contains(err.Error(), "no samples of the environment's 1 running pods") ||
		!strings.Contains(err.Error(), "namespace and pod") {
		t.Errorf("source error %v; want the check's reason, naming how it matched", err)
	}
}

// The kubelet read is tried on a node the environment runs on: a vcluster's
// stand-in kubelet refuses it even where the access review says yes.
func TestKubeletSourceReadsANodeTheEnvironmentRunsOn(t *testing.T) {
	e := env(map[string]*chaos.ComponentRef{"api": apiRef()})
	e.KubeletUsage = true
	tg, _ := newFake(e, onNode(apiPod("api-a"), "n1"))
	var asked string
	tg.nodeMetrics = func(_ context.Context, node string) ([]byte, error) {
		asked = node
		return nil, errors.New("403 Forbidden")
	}
	if _, err := tg.usageSource(t.Context()); err == nil || asked != "n1" {
		t.Errorf("source error %v after reading %q; want n1's refusal", err, asked)
	}
}

// A Prometheus that has just become ready has not scraped: its empty probe is
// asked again, not taken as "does not scrape cAdvisor".
func TestPrometheusProbeWaitsForTheFirstScrape(t *testing.T) {
	var probes int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		result := ""
		if strings.HasPrefix(r.URL.Query().Get("query"), "topk(") {
			if probes++; probes > 2 {
				result = `{"metric":{"name":"c1"},"values":[[1700000000,"1"]]}`
			}
		}
		_, _ = w.Write( //nolint:errcheck // a test server
			[]byte(`{"status":"success","data":{"resultType":"matrix","result":[` + result + `]}}`),
		)
	}))
	t.Cleanup(srv.Close)
	tg, _ := newFake(urlEnv(srv.URL))
	tg.usageCheck = 10 * time.Second
	if src, err := tg.usageSource(t.Context()); err != nil || src == nil {
		t.Fatalf("source %v, %v after %d probes; want one once the first scrape lands", src != nil, err, probes)
	}
	if tg.promMatch != matchName {
		t.Errorf("match %s, want by name", tg.promMatch)
	}
}

// Without a source, Info says why container-usage is missing, so a skipped
// scenario can.
func TestInfoSaysWhyContainerUsageIsMissing(t *testing.T) {
	srv, _ := promAnswering(t, "", func(string) string { return "" })
	tg, _ := newFake(urlEnv(srv.URL))
	tg.usageCheck = 50 * time.Millisecond
	_, err := tg.usageSource(t.Context())
	if err == nil {
		t.Fatal("an empty Prometheus is a source")
	}
	tg.usageWhy = err.Error()
	ti, _ := tg.Info(t.Context(), &chaos.Empty{})
	if why := ti.GetUnavailable()[chaos.CapContainerUsage]; !strings.Contains(why, "does not scrape the kubelets") {
		t.Errorf("unavailable = %v, want container-usage's reason", ti.GetUnavailable())
	}
}
