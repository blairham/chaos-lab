// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kubetarget

import (
	"bytes"
	"context"
	"net/http"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/blairham/chaos-lab/pkg/chaos"
	"github.com/blairham/chaos-lab/pkg/exposition"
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

// selectSeries reads a text exposition strictly: see exposition.Select.
func selectSeries(body []byte, name string, want map[string]string) (map[string]float64, bool, error) {
	return exposition.Select(bytes.NewReader(body), name, want, exposition.Options{})
}

type sample struct {
	labels map[string]string
	name   string
	value  float64
	tsMs   int64 // the sample's own timestamp, 0 when it has none
}

// parseSample parses `name{a="1",b="x\"y"} value [timestamp]`.
func parseSample(line string) (sample, error) {
	s, err := exposition.ParseSample(line)
	if err != nil {
		return sample{}, status.Error(codes.InvalidArgument, err.Error())
	}
	return sample{labels: s.Labels, name: s.Name, value: s.Value, tsMs: s.TimestampMs}, nil
}
