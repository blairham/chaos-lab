// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kubetarget

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// What client_golang serves: a counter vec, a gauge, a histogram, a counter
// vec with no child yet, and an escaped label.
const clientGolangExposition = `# HELP http_requests_total Requests.
# TYPE http_requests_total counter
http_requests_total{code="200",method="GET"} 12
http_requests_total{method="GET",code="503"} 3
http_requests_total{code="200",method="POST"} 1
# TYPE queue_depth gauge
queue_depth 7.5
# TYPE latency_seconds histogram
latency_seconds_bucket{le="0.1"} 4
latency_seconds_bucket{le="+Inf"} 5
latency_seconds_sum 0.42
latency_seconds_count 5
# HELP errors_total Errors, none yet.
# TYPE errors_total counter
paths_total{path="a \"quoted\" \\ path\nline"} 2 1700000000000
weird_value NaN
`

func TestSelectSeries(t *testing.T) {
	for _, tc := range []struct {
		want        map[string]float64
		labels      map[string]string
		name        string
		wantPresent bool
	}{
		{
			name: "http_requests_total", labels: map[string]string{"method": "GET"}, wantPresent: true,
			want: map[string]float64{`code="200",method="GET"`: 12, `code="503",method="GET"`: 3},
		},
		{
			name: "http_requests_total", labels: map[string]string{"code": "200", "method": "POST"}, wantPresent: true,
			want: map[string]float64{`code="200",method="POST"`: 1},
		},
		// present, nothing matches: empty, not an error
		{name: "http_requests_total", labels: map[string]string{"code": "500"}, wantPresent: true, want: map[string]float64{}},
		{name: "queue_depth", wantPresent: true, want: map[string]float64{"": 7.5}},
		{
			name: "latency_seconds_bucket", labels: map[string]string{"le": "+Inf"}, wantPresent: true,
			want: map[string]float64{`le="+Inf"`: 5},
		},
		{name: "latency_seconds_count", wantPresent: true, want: map[string]float64{"": 5}},
		// declared with no series yet (a vec before its first Inc)
		{name: "errors_total", wantPresent: true, want: map[string]float64{}},
		{name: "paths_total", wantPresent: true, want: map[string]float64{`path="a \"quoted\" \\ path\nline"`: 2}},
		{name: "no_such_metric", wantPresent: false, want: map[string]float64{}},
		// a prefix of a real name is not that name
		{name: "http_requests", wantPresent: false, want: map[string]float64{}},
	} {
		got, present, err := selectSeries([]byte(clientGolangExposition), tc.name, tc.labels)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if present != tc.wantPresent || len(got) != len(tc.want) {
			t.Errorf("%s %v: present %v, got %v; want %v, %v", tc.name, tc.labels, present, got, tc.wantPresent, tc.want)
			continue
		}
		for k, v := range tc.want {
			if got[k] != v {
				t.Errorf("%s: [%s] = %v, want %v", tc.name, k, got[k], v)
			}
		}
	}
	got, _, err := selectSeries([]byte(clientGolangExposition), "weird_value", nil)
	if err != nil || !math.IsNaN(got[""]) {
		t.Errorf("NaN: %v, %v", got, err)
	}
}

func TestSelectSeriesRejectsMalformedLines(t *testing.T) {
	for _, line := range []string{
		`foo{a="1"`, `foo{a=1} 2`, `foo{a="1} 2`, `foo twelve`, `foo 1 2 3`, `{a="1"} 2`, `foo`,
	} {
		if _, _, err := selectSeries([]byte(line+"\n"), "foo", nil); err == nil {
			t.Errorf("%q parsed", line)
		}
	}
}

func FuzzSelectSeries(f *testing.F) {
	f.Add([]byte(clientGolangExposition), "http_requests_total")
	f.Fuzz(func(_ *testing.T, body []byte, name string) {
		_, _, _ = selectSeries(body, name, map[string]string{"a": "b"}) //nolint:errcheck // must not panic
	})
}

func metricsServer(t *testing.T, code int, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != metricsPath || r.Header.Get("Accept") != textFormat {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body)) //nolint:errcheck // a test server
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestPodMetricScrapesTheComponent(t *testing.T) {
	srv := metricsServer(t, http.StatusOK, clientGolangExposition)
	ref := apiRef()
	ref.HttpPort = 8080
	tg, _ := newFake(env(map[string]*chaos.ComponentRef{"api": ref}), apiPod("api-a"))
	fw := &fakeForwarder{addr: strings.TrimPrefix(srv.URL, "http://")}
	tg.forward = fw.forward
	ctx := context.Background()

	got, err := tg.PodMetric(ctx, &chaos.PodMetricReq{
		Component: "api", MetricName: "http_requests_total", Labels: map[string]string{"code": "503"},
	})
	if err != nil || len(got.GetValues()) != 1 || got.GetValues()[`code="503",method="GET"`] != 3 {
		t.Fatalf("got %v, %v", got.GetValues(), err)
	}
	// On another port: a forward of its own to that port.
	if _, err := tg.PodMetric(
		ctx,
		&chaos.PodMetricReq{Component: "api", Port: 9090, MetricName: "queue_depth"},
	); err != nil {
		t.Fatal(err)
	}
	if len(fw.calls) != 2 {
		t.Errorf("forwards %v; want the component's, then one to the metrics port", fw.calls)
	}
	if _, err := tg.PodMetric(
		ctx,
		&chaos.PodMetricReq{Component: "api", MetricName: "nope_total"},
	); code(
		err,
	) != codes.NotFound {
		t.Errorf("an absent metric: %v; want NotFound", err)
	}
	if _, err := tg.PodMetric(ctx, &chaos.PodMetricReq{Component: "api"}); code(err) != codes.InvalidArgument {
		t.Errorf("no metric name: %v; want InvalidArgument", err)
	}
}

func TestPodMetricWithoutMetrics(t *testing.T) {
	srv := metricsServer(t, http.StatusNotFound, "404 page not found\n")
	ref := apiRef()
	ref.HttpPort = 8080
	tg, _ := newFake(env(map[string]*chaos.ComponentRef{"api": ref}), apiPod("api-a"))
	tg.forward = (&fakeForwarder{addr: strings.TrimPrefix(srv.URL, "http://")}).forward
	_, err := tg.PodMetric(context.Background(), &chaos.PodMetricReq{Component: "api", MetricName: "x"})
	if code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "404") {
		t.Errorf("a component with no /metrics: %v; want FailedPrecondition naming the 404", err)
	}
}

func TestInfoAdvertisesMetricsScrape(t *testing.T) {
	tg, _ := newFake(env(nil))
	info, err := tg.Info(context.Background(), &chaos.Empty{})
	if err != nil || !contains(info.GetCapabilityNames(), chaos.CapMetricsScrape) {
		t.Errorf("caps %v, %v", info.GetCapabilityNames(), err)
	}
}
