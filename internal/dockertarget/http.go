// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package dockertarget

import (
	"context"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/blairham/chaos-lab/internal/httpsend"
	"github.com/blairham/chaos-lab/pkg/chaos"
)

// HttpReady GETs the component's ready path and returns the status code, or
// 0 when it cannot be reached right now (no running container, a refused
// connection), the normal state while a killed component restarts. A
// mistake in the request or the descriptor is still an error.
//
//nolint:revive // the name is the generated chaos.TargetServer method's
func (t *Target) HttpReady(ctx context.Context, req *chaos.Component) (*chaos.HttpCode, error) {
	ref, err := t.component(req.GetComponent())
	if err != nil {
		return nil, err
	}
	path := ref.GetReadyPath()
	if path == "" {
		path = httpsend.DefaultReadyPath
	}
	resp, err := t.HttpRequest(ctx, &chaos.HttpReq{Method: http.MethodGet, Component: req.GetComponent(), Path: path})
	if err != nil {
		if ctx.Err() != nil || httpsend.ConfigError(err) {
			return nil, err
		}
		return &chaos.HttpCode{Code: 0}, nil
	}
	return &chaos.HttpCode{Code: resp.GetCode()}, nil
}

// HttpRequest sends a request to the component's HTTP port where the daemon
// publishes it: one ready container's, or with pod set that container's.
//
//nolint:revive // the name is the generated chaos.TargetServer method's
func (t *Target) HttpRequest(ctx context.Context, req *chaos.HttpReq) (*chaos.HttpResp, error) {
	ref, err := t.component(req.GetComponent())
	if err != nil {
		return nil, err
	}
	var c container
	if pod := req.GetPod(); pod != "" {
		c, err = t.member(ctx, req.GetComponent(), pod)
	} else {
		c, err = t.running(ctx, req.GetComponent())
	}
	if err != nil {
		return nil, err
	}
	addr, err := t.published(c, req.GetComponent(), int(ref.GetHttpPort()))
	if err != nil {
		return nil, err
	}
	resp, err := httpsend.Send(ctx, addr, req, ref.GetHttpTls())
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "%v", err)
	}
	return resp, nil
}

// published is where this host reaches a container's TCP port: the binding
// the daemon published it at. With port 0, the container's only published
// TCP port.
func (t *Target) published(c container, comp string, port int) (string, error) {
	var keys []string
	for k, bs := range c.NetworkSettings.Ports {
		if strings.HasSuffix(k, "/tcp") && len(bs) > 0 {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	key := strconv.Itoa(port) + "/tcp"
	switch {
	case port == 0 && len(keys) == 1:
		key = keys[0]
	case port == 0:
		return "", status.Errorf(codes.FailedPrecondition,
			"component %q has no http_port in the descriptor, and its container publishes %d TCP ports (%v)",
			comp, len(keys), keys)
	case !slices.Contains(keys, key):
		if !c.State.Running {
			return "", status.Errorf(codes.Unavailable, "%s is not running", c.name)
		}
		return "", status.Errorf(codes.FailedPrecondition,
			"%s does not publish port %d, so it cannot be reached from here: give the service that port", c.name, port)
	}
	b := c.NetworkSettings.Ports[key][0]
	host := b.HostIP
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = t.host
	}
	return net.JoinHostPort(host, b.HostPort), nil
}
