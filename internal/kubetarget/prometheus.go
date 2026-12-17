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
	"slices"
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

// How a Prometheus's cAdvisor series name their container, best first. The
// usage source picks one when it starts, from the labels a series carries.
type promMatch int

const (
	// matchName: the "name" label is the container ID. Stock cAdvisor scrapes
	// carry it, and a container ID is the same seen from a vcluster as from
	// its host, where the pod's namespace and name are not.
	matchName promMatch = iota
	// matchCgroup: the "id" label is the cgroup path, which ends in the ID.
	matchCgroup
	// matchPod: only the namespace, pod and container labels, which a
	// vcluster renames. A restarted container's old series has the same
	// labels, so the newest sample wins.
	matchPod
)

func (m promMatch) String() string {
	return [...]string{"container ID (name label)", "container ID (cgroup id label)", "namespace and pod"}[m]
}

// matchOf is how series labeled like these name their container.
func matchOf(m map[string]string) promMatch {
	switch {
	case m[labelName] != "":
		return matchName
	case m[labelCgroup] != "":
		return matchCgroup
	default:
		return matchPod
	}
}

// usageTarget is one running container a usage query is for.
type usageTarget struct {
	key [3]string // namespace, pod, container
	id  string    // runtime container ID; "" when the status does not say yet
}

// runningContainers are pods' containers that run, with their IDs. A
// container with no status yet is included without an ID; one whose status
// says it is not running (an init container that finished) is not.
func runningContainers(pods []corev1.Pod) []usageTarget {
	var out []usageTarget
	for i := range pods {
		p := &pods[i]
		statuses := map[string]corev1.ContainerStatus{}
		for _, c := range p.Status.ContainerStatuses {
			statuses[c.Name] = c
		}
		for _, c := range p.Spec.Containers {
			u := usageTarget{key: [3]string{p.Namespace, p.Name, c.Name}}
			if st, ok := statuses[c.Name]; ok {
				if st.State.Running == nil {
					continue
				}
				_, u.id, _ = strings.Cut(st.ContainerID, "://")
			}
			out = append(out, u)
		}
	}
	return out
}

// prometheusUsage is the newest sample Prometheus has of each of pods'
// running containers. pods are in one namespace.
func (t *Target) prometheusUsage(ctx context.Context, pods []corev1.Pod) ([]*chaos.ContainerUsage, error) {
	targets := runningContainers(pods)
	want := map[[2]string]bool{}
	for _, u := range targets {
		want[[2]string{u.key[0], u.key[1]}] = true
	}
	found := map[[3]string]*chaos.ContainerUsage{}
	for _, metric := range []string{cpuSeries, memorySeries} {
		got, err := t.newestSamples(ctx, metric, targets)
		if err != nil {
			return nil, err
		}
		for k, s := range got {
			s.labels = map[string]string{labelNamespace: k[0], labelPod: k[1], labelContainer: k[2]}
			addSample(found, want, s)
		}
	}
	return sortedUsage(found), nil
}

// cAdvisor's labels this file reads.
const (
	labelNamespace = "namespace"
	labelPod       = "pod"
	labelContainer = "container"
	labelName      = "name"
	labelCgroup    = "id"
)

// newestSamples queries metric for targets, matched as t.promMatch says. A
// container whose ID is not known yet is matched by pod.
func (t *Target) newestSamples(
	ctx context.Context,
	metric string,
	targets []usageTarget,
) (map[[3]string]sample, error) {
	byID := map[string][3]string{}
	byKey := map[[3]string]bool{}
	for _, u := range targets {
		if u.id != "" && t.promMatch != matchPod {
			byID[u.id] = u.key
		} else {
			byKey[u.key] = true
		}
	}
	got := map[[3]string]sample{}
	if len(byID) > 0 {
		label, q := t.idQuery(metric, byID)
		err := t.collect(ctx, q, metric, got, func(m map[string]string) ([3]string, bool) { return idOf(m[label], byID) })
		if err != nil {
			return nil, err
		}
	}
	if len(byKey) > 0 {
		pods := make([]string, 0, len(byKey))
		for k := range byKey {
			pods = append(pods, regexp.QuoteMeta(k[1]))
		}
		slices.Sort(pods)
		q := fmt.Sprintf(`%s{namespace=%s,pod=~%s,container!="",container!="POD"}[%s]`,
			metric, strconv.Quote(targets[0].key[0]), strconv.Quote(strings.Join(slices.Compact(pods), "|")), sampleLookback)
		err := t.collect(ctx, q, metric, got, func(m map[string]string) ([3]string, bool) {
			k := [3]string{m[labelNamespace], m[labelPod], m[labelContainer]}
			return k, byKey[k]
		})
		if err != nil {
			return nil, err
		}
	}
	return got, nil
}

// idQuery is the label containers are matched on and the query for these IDs.
func (t *Target) idQuery(metric string, byID map[string][3]string) (label, query string) {
	ids := make([]string, 0, len(byID))
	for id := range byID {
		ids = append(ids, regexp.QuoteMeta(id))
	}
	slices.Sort(ids)
	label, pattern := labelName, strings.Join(ids, "|")
	if t.promMatch == matchCgroup {
		label, pattern = labelCgroup, ".*("+pattern+").*"
	}
	return label, fmt.Sprintf(`%s{%s=~%s}[%s]`, metric, label, strconv.Quote(pattern), sampleLookback)
}

// collect runs q and keeps, per container resolve names, the series sampled
// last: a restarted container's old series can match too.
func (t *Target) collect(ctx context.Context, q, metric string, got map[[3]string]sample,
	resolve func(map[string]string) ([3]string, bool),
) error {
	series, err := t.promQuery(ctx, q)
	if err != nil {
		return err
	}
	for _, s := range series {
		k, ok := resolve(s.Metric)
		if !ok {
			continue
		}
		v, ms, err := s.last()
		if err != nil {
			return status.Errorf(codes.Internal, "prometheus: %v", err)
		}
		if old, ok := got[k]; !ok || ms > old.tsMs {
			got[k] = sample{name: metric, value: v, tsMs: ms}
		}
	}
	return nil
}

// idOf is the target whose container ID the label is, or (a cgroup path)
// ends in.
func idOf(label string, byID map[string][3]string) ([3]string, bool) {
	if k, ok := byID[label]; ok {
		return k, true
	}
	for id, k := range byID {
		if strings.Contains(label, id) {
			return k, true
		}
	}
	return [3]string{}, false
}
