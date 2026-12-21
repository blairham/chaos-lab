// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kubetarget

import (
	"bufio"
	"bytes"
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// metricsPath is where PodMetric scrapes, as Prometheus does by default.
const metricsPath = "/metrics"

// textFormat asks for the Prometheus text exposition format, which every
// client library serves, rather than protobuf or OpenMetrics.
const textFormat = "text/plain;version=0.0.4"

// PodMetric scrapes the component's /metrics (on req.port, else its HTTP port)
// and returns metric_name's series whose labels include every pair in
// req.labels, keyed by their labels rendered canonically. A metric the
// component exposes with no matching series is an empty reply; one it does not
// expose at all is NotFound, so a misspelled name is not read as "zero".
//
//nolint:revive // the name is the generated chaos.TargetServer method's
func (t *Target) PodMetric(ctx context.Context, req *chaos.PodMetricReq) (*chaos.PodMetricReply, error) {
	name := req.GetMetricName()
	if name == "" {
		return nil, status.Error(codes.InvalidArgument, "PodMetric needs a metric_name")
	}
	body, err := t.scrape(ctx, req.GetComponent(), int(req.GetPort()))
	if err != nil {
		return nil, err
	}
	values, present, err := selectSeries(body, name, req.GetLabels())
	if err != nil {
		return nil, status.Errorf(codes.FailedPrecondition, "component %q %s: %v", req.GetComponent(), metricsPath, err)
	}
	if !present {
		return nil, status.Errorf(codes.NotFound, "component %q does not expose %s", req.GetComponent(), name)
	}
	return &chaos.PodMetricReply{Values: values}, nil
}

// scrape GETs the component's metrics: through HttpRequest (its cached
// forward, re-forwarded after a kill) on its HTTP port, or through a one-shot
// forward to a Running pod on another port.
func (t *Target) scrape(ctx context.Context, comp string, port int) ([]byte, error) {
	req := &chaos.HttpReq{
		Method: http.MethodGet, Component: comp, Path: metricsPath,
		Headers: map[string]string{"Accept": textFormat},
	}
	var (
		resp *chaos.HttpResp
		err  error
	)
	if port == 0 {
		resp, err = t.HttpRequest(ctx, req)
	} else {
		resp, err = t.scrapePort(ctx, req, port)
	}
	if err != nil {
		return nil, err
	}
	if c := resp.GetCode(); c != http.StatusOK {
		return nil, status.Errorf(codes.FailedPrecondition, "component %q answered %s with %d", comp, metricsPath, c)
	}
	return resp.GetBody(), nil
}

func (t *Target) scrapePort(ctx context.Context, req *chaos.HttpReq, port int) (*chaos.HttpResp, error) {
	pods, _, ns, err := t.pods(ctx, req.GetComponent())
	if err != nil {
		return nil, err
	}
	p := runningPod(pods)
	if p == nil {
		return nil, status.Errorf(codes.Unavailable, "component %q has no Running pod in %s", req.GetComponent(), ns)
	}
	addr, stop, err := t.openForward(ctx, ns, p.Name, port)
	if err != nil {
		return nil, err
	}
	defer stop()
	return send(ctx, addr, req, false) // another port than the HTTP port: never TLS
}

// selectSeries reads a text exposition and returns name's series that carry
// every pair in want, and whether the exposition has name at all (a series of
// it, or a HELP or TYPE line for it or, for a histogram's or summary's
// _bucket, _sum and _count, for its family).
func selectSeries(body []byte, name string, want map[string]string) (map[string]float64, bool, error) {
	values := map[string]float64{}
	present := false
	sc := bufio.NewScanner(bytes.NewReader(body))
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#") {
			if declares(line, name) {
				present = true
			}
			continue
		}
		s, err := parseSample(line)
		if err != nil {
			return nil, false, err
		}
		if s.name != name {
			continue
		}
		present = true
		if matches(s.labels, want) {
			values[canonical(s.labels)] = s.value
		}
	}
	if err := sc.Err(); err != nil {
		return nil, false, err
	}
	return values, present, nil
}

// declares reports whether a comment line is a HELP or TYPE for name, or a
// TYPE that makes name one of a histogram's or summary's parts.
func declares(line, name string) bool {
	f := strings.Fields(line)
	if len(f) < 3 || f[0] != "#" || (f[1] != "HELP" && f[1] != "TYPE") {
		return false
	}
	if f[2] == name {
		return true
	}
	if f[1] != "TYPE" || len(f) < 4 || (f[3] != "histogram" && f[3] != "summary") {
		return false
	}
	for _, suffix := range []string{"_bucket", "_sum", "_count"} {
		if name == f[2]+suffix && (suffix != "_bucket" || f[3] == "histogram") {
			return true
		}
	}
	return false
}

func matches(have, want map[string]string) bool {
	for k, v := range want {
		if got, ok := have[k]; !ok || got != v {
			return false
		}
	}
	return true
}

// canonical renders labels as `a="1",b="2"`, sorted by name, with values
// escaped as the exposition format escapes them; "" when there are none.
func canonical(labels map[string]string) string {
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var b strings.Builder
	for i, k := range keys {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(k)
		b.WriteString(`="`)
		b.WriteString(labelEscaper.Replace(labels[k]))
		b.WriteByte('"')
	}
	return b.String()
}

var labelEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

type sample struct {
	labels map[string]string
	name   string
	value  float64
	tsMs   int64 // the sample's own timestamp, 0 when it has none
}

// parseSample parses `name{a="1",b="x\"y"} value [timestamp]`.
func parseSample(line string) (sample, error) {
	s := sample{labels: map[string]string{}}
	i := strings.IndexAny(line, "{ \t")
	if i <= 0 {
		return s, status.Errorf(codes.InvalidArgument, "not a sample: %q", line)
	}
	s.name = line[:i]
	rest := line[i:]
	if rest[0] == '{' {
		var err error
		if rest, err = parseLabels(rest[1:], s.labels); err != nil {
			return s, status.Errorf(codes.InvalidArgument, "%v in %q", err, line)
		}
	}
	f := strings.Fields(rest)
	if len(f) == 0 || len(f) > 2 {
		return s, status.Errorf(codes.InvalidArgument, "no value in %q", line)
	}
	v, err := strconv.ParseFloat(f[0], 64)
	if err != nil {
		return s, status.Errorf(codes.InvalidArgument, "value %q in %q", f[0], line)
	}
	s.value = v
	if len(f) == 2 {
		if s.tsMs, err = strconv.ParseInt(f[1], 10, 64); err != nil {
			return s, status.Errorf(codes.InvalidArgument, "timestamp %q in %q", f[1], line)
		}
	}
	return s, nil
}

// parseLabels reads `a="1",b="2"}` into into and returns what follows the
// closing brace.
func parseLabels(in string, into map[string]string) (string, error) {
	for {
		in = strings.TrimLeft(in, " \t")
		if strings.HasPrefix(in, "}") {
			return in[1:], nil
		}
		eq := strings.IndexByte(in, '=')
		if eq <= 0 {
			return "", status.Error(codes.InvalidArgument, "label without a value")
		}
		key := strings.TrimSpace(in[:eq])
		in = strings.TrimLeft(in[eq+1:], " \t")
		if !strings.HasPrefix(in, `"`) {
			return "", status.Errorf(codes.InvalidArgument, "label %s: value is not quoted", key)
		}
		val, rest, err := unquote(in[1:])
		if err != nil {
			return "", status.Errorf(codes.InvalidArgument, "label %s: %v", key, err)
		}
		into[key] = val
		in = strings.TrimPrefix(strings.TrimLeft(rest, " \t"), ",")
	}
}

// unquote reads an escaped label value up to its closing quote.
func unquote(in string) (val, rest string, err error) {
	var b strings.Builder
	for i := 0; i < len(in); i++ {
		switch c := in[i]; c {
		case '"':
			return b.String(), in[i+1:], nil
		case '\\':
			if i+1 == len(in) {
				return "", "", status.Error(codes.InvalidArgument, "unterminated escape")
			}
			i++
			switch in[i] {
			case 'n':
				b.WriteByte('\n')
			default: // \\ and \" stand for themselves
				b.WriteByte(in[i])
			}
		default:
			b.WriteByte(c)
		}
	}
	return "", "", status.Error(codes.InvalidArgument, "unterminated value")
}
