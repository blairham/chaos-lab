// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kubetarget

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// sampleLookback is how far back a container's last sample may be. It covers a
// scrape interval of a minute or two, which remote clusters often use.
const sampleLookback = "5m"

// prometheusForward is the Prometheus port-forward's key in Target.forwards.
// No component can have it: a component name holds no NUL.
const prometheusForward = "\x00prometheus"

// prometheus is where the environment's Prometheus answers: a URL this host
// reaches, or a Service inside the cluster, reached by port-forward to one of
// its pods (so the runner needs rights only in that namespace, and no network
// path from the API server to the pod's port).
type prometheus struct {
	url       string
	namespace string
	service   string
	port      string // the Service's port, a number or a name
}

// parsePrometheus parses the descriptor's "prometheus" endpoint:
// http(s)://host[:port][/prefix], or <namespace>/<service>:<port>.
func parsePrometheus(s string) (*prometheus, error) {
	if strings.Contains(s, "://") {
		u, err := url.Parse(s)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return nil, errors.New("prometheus endpoint: not an http(s) URL with a host")
		}
		return &prometheus{url: strings.TrimSuffix(s, "/")}, nil
	}
	ns, rest, ok := strings.Cut(s, "/")
	svc, port, ok2 := strings.Cut(rest, ":")
	if !ok || !ok2 || ns == "" || svc == "" || port == "" || strings.ContainsAny(rest, "/ ") {
		return nil, fmt.Errorf("prometheus endpoint %q: want <namespace>/<service>:<port> or an http(s) URL", s)
	}
	return &prometheus{namespace: ns, service: svc, port: port}, nil
}

// promSeries is one series of a range-vector result.
type promSeries struct {
	Metric map[string]string `json:"metric"`
	Values [][2]any          `json:"values"`
}

// last is the series' newest raw sample: its value and its own time, in Unix
// milliseconds.
func (s promSeries) last() (value float64, ms int64, err error) {
	if len(s.Values) == 0 {
		return 0, 0, fmt.Errorf("series %v has no samples", s.Metric)
	}
	v := s.Values[len(s.Values)-1]
	sec, ok := v[0].(float64)
	text, ok2 := v[1].(string)
	if !ok || !ok2 {
		return 0, 0, fmt.Errorf("series %v: malformed sample %v", s.Metric, v)
	}
	value, err = strconv.ParseFloat(text, 64)
	return value, int64(math.Round(sec * 1000)), err
}

// promQuery runs an instant query whose result is a range vector, so each series
// comes back with the raw samples and the times they were taken at.
func (t *Target) promQuery(ctx context.Context, q string) ([]promSeries, error) {
	body, err := t.promGet(ctx, "/api/v1/query?"+url.Values{"query": {q}}.Encode())
	if err != nil {
		return nil, err
	}
	var r struct {
		Status string `json:"status"`
		Error  string `json:"error"`
		Data   struct {
			ResultType string       `json:"resultType"`
			Result     []promSeries `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, status.Errorf(codes.Internal, "prometheus: not a query reply: %v", err)
	}
	if r.Status != "success" || r.Data.ResultType != "matrix" {
		return nil, status.Errorf(codes.Internal, "prometheus: %s %s %s", r.Status, r.Data.ResultType, r.Error)
	}
	return r.Data.Result, nil
}

// promGet GETs a Prometheus path. A cached port-forward whose pod has gone is
// replaced once.
func (t *Target) promGet(ctx context.Context, path string) ([]byte, error) {
	if t.prom.url != "" {
		return httpGet(ctx, t.prom.url+path)
	}
	addr, err := t.promForward(ctx)
	if err != nil {
		return nil, err
	}
	body, err := httpGet(ctx, "http://"+addr+path)
	if err == nil || !transportFailure(err) || ctx.Err() != nil {
		return body, err
	}
	t.dropForward(prometheusForward)
	if addr, err = t.promForward(ctx); err != nil {
		return nil, err
	}
	return httpGet(ctx, "http://"+addr+path)
}

func httpGet(ctx context.Context, u string) ([]byte, error) {
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, u, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("prometheus: %w", err)
	}
	resp, err := (&http.Client{Timeout: requestTimeout}).Do(r)
	if err != nil {
		return nil, fmt.Errorf("prometheus: %w", err)
	}
	defer func() { _ = resp.Body.Close() }() //nolint:errcheck // the body was read in full
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("prometheus: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, status.Errorf(codes.Unavailable, "prometheus answered %d: %.200s", resp.StatusCode, body)
	}
	return body, nil
}

// promForward is the cached port-forward to a Running pod behind the
// Prometheus Service.
func (t *Target) promForward(ctx context.Context) (string, error) {
	t.mu.Lock()
	f, ok := t.forwards[prometheusForward]
	t.mu.Unlock()
	if ok {
		return f.addr, nil
	}
	p := t.prom
	svc, err := t.cs.CoreV1().Services(p.namespace).Get(ctx, p.service, metav1.GetOptions{})
	if err != nil {
		return "", status.Errorf(codes.Unavailable, "prometheus service: %v", err)
	}
	if len(svc.Spec.Selector) == 0 {
		return "", status.Errorf(codes.FailedPrecondition, "prometheus service %s/%s selects no pods", p.namespace, p.service)
	}
	pods, err := t.cs.CoreV1().Pods(p.namespace).List(ctx, metav1.ListOptions{
		LabelSelector: labels.SelectorFromSet(svc.Spec.Selector).String(),
	})
	if err != nil {
		return "", status.Errorf(codes.Unavailable, "prometheus pods: %v", err)
	}
	pod := runningPod(pods.Items)
	if pod == nil {
		return "", status.Errorf(codes.Unavailable, "prometheus service %s/%s has no Running pod", p.namespace, p.service)
	}
	port, err := podPort(svc, pod, p.port)
	if err != nil {
		return "", err
	}
	addr, stop, err := t.openForward(ctx, p.namespace, pod.Name, port)
	if err != nil {
		return "", err
	}
	return t.keepForward(prometheusForward, &openForward{pod: pod.Name, addr: addr, stop: stop})
}

// podPort resolves a Service's port (by number or name) to the pod's.
func podPort(svc *corev1.Service, pod *corev1.Pod, port string) (int, error) {
	for _, sp := range svc.Spec.Ports {
		if sp.Name != port && strconv.Itoa(int(sp.Port)) != port {
			continue
		}
		if sp.TargetPort.Type == intstr.Int {
			if sp.TargetPort.IntVal == 0 {
				return int(sp.Port), nil
			}
			return int(sp.TargetPort.IntVal), nil
		}
		for _, c := range pod.Spec.Containers {
			for _, cp := range c.Ports {
				if cp.Name == sp.TargetPort.StrVal {
					return int(cp.ContainerPort), nil
				}
			}
		}
	}
	return 0, status.Errorf(
		codes.FailedPrecondition,
		"prometheus service %s/%s: no port %s",
		svc.Namespace,
		svc.Name,
		port,
	)
}

// prometheusUsage is the newest sample Prometheus has of each of pods'
// containers. pods are in one namespace.
func (t *Target) prometheusUsage(ctx context.Context, pods []corev1.Pod) ([]*chaos.ContainerUsage, error) {
	names := make([]string, 0, len(pods))
	want := map[[2]string]bool{}
	for i := range pods {
		names = append(names, regexp.QuoteMeta(pods[i].Name))
		want[[2]string{pods[i].Namespace, pods[i].Name}] = true
	}
	// A container that restarted is a second series (cAdvisor labels it with
	// its cgroup), so each metric keeps the series sampled last.
	newest := map[string]map[[3]string]sample{cpuSeries: {}, memorySeries: {}}
	for name, byContainer := range newest {
		q := fmt.Sprintf(`%s{namespace=%s,pod=~%s,container!="",container!="POD"}[%s]`,
			name, strconv.Quote(pods[0].Namespace), strconv.Quote(strings.Join(names, "|")), sampleLookback)
		series, err := t.promQuery(ctx, q)
		if err != nil {
			return nil, err
		}
		for _, s := range series {
			v, ms, err := s.last()
			if err != nil {
				return nil, status.Errorf(codes.Internal, "prometheus: %v", err)
			}
			k := [3]string{s.Metric["namespace"], s.Metric["pod"], s.Metric["container"]}
			if old, ok := byContainer[k]; !ok || ms > old.tsMs {
				byContainer[k] = sample{name: name, labels: s.Metric, value: v, tsMs: ms}
			}
		}
	}
	found := map[[3]string]*chaos.ContainerUsage{}
	for _, byContainer := range newest {
		for _, s := range byContainer {
			addSample(found, want, s)
		}
	}
	return sortedUsage(found), nil
}
