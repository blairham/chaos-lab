// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kubetarget

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/portforward"
	"k8s.io/client-go/transport/spdy"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// requestTimeout bounds one HTTP request to a component.
const requestTimeout = 15 * time.Second

// forwardReadyTimeout bounds how long one port-forward may take to come up.
const forwardReadyTimeout = 20 * time.Second

// forwardFunc opens a port-forward from a free local port to remote on a pod,
// and returns the local address and the func that stops it.
type forwardFunc func(ctx context.Context, ns, pod string, remote int) (addr string, stop func(), err error)

type openForward struct {
	stop func()
	pod  string
	addr string
	// namespace and uid are set for a forward liveForward checks before
	// each use; a component's forward is checked by its requests failing.
	namespace string
	uid       types.UID
}

// HttpReady GETs the component's ready path and returns the status code, or 0
// when the component cannot be reached right now: no Running pod, a forward
// that will not open, a refused or dropped connection. That is the normal
// state while a killed component restarts, and "not ready" is an answer, so a
// scenario polling for readiness keeps polling instead of failing. A mistake in the request or the
// environment (an unknown component, no HTTP port) is still an error, and so
// is a canceled run.
//
//nolint:revive // the name is the generated chaos.TargetServer method's
func (t *Target) HttpReady(ctx context.Context, req *chaos.Component) (*chaos.HttpCode, error) {
	ref, _, err := t.component(req.GetComponent())
	if err != nil {
		return nil, err
	}
	path := ref.GetReadyPath()
	if path == "" {
		path = defaultReadyPath
	}
	resp, err := t.HttpRequest(ctx, &chaos.HttpReq{Method: http.MethodGet, Component: req.GetComponent(), Path: path})
	if err != nil {
		if ctx.Err() != nil || configError(err) {
			return nil, err
		}
		return &chaos.HttpCode{Code: 0}, nil
	}
	return &chaos.HttpCode{Code: resp.GetCode()}, nil
}

// configError reports an error that no amount of waiting fixes: the request
// or the environment's descriptor is wrong.
func configError(err error) bool {
	switch status.Code(err) {
	case codes.InvalidArgument, codes.FailedPrecondition:
		return true
	default:
		return false
	}
}

// HttpRequest sends a request to the component through a port-forward. With
// HttpReq.pod set it reaches that instance through a one-shot forward;
// otherwise it reuses the component's forward, and re-forwards once if the
// request fails at the transport (the pod it was bound to is gone, which is
// the normal state after a HardKill). An HTTP response of any status is the
// component answering, so it is never retried.
//
//nolint:revive // the name is the generated chaos.TargetServer method's
func (t *Target) HttpRequest(ctx context.Context, req *chaos.HttpReq) (*chaos.HttpResp, error) {
	if pod := req.GetPod(); pod != "" {
		p, ref, ns, err := t.member(ctx, req.GetComponent(), pod)
		if err != nil {
			return nil, err
		}
		port, err := httpPort(p, req.GetComponent(), ref)
		if err != nil {
			return nil, err
		}
		addr, stop, err := t.openForward(ctx, ns, pod, port)
		if err != nil {
			return nil, err
		}
		defer stop()
		return send(ctx, addr, req, ref.GetHttpTls())
	}

	ref, _, err := t.component(req.GetComponent())
	if err != nil {
		return nil, err
	}
	addr, err := t.componentForward(ctx, req.GetComponent())
	if err != nil {
		return nil, err
	}
	resp, err := send(ctx, addr, req, ref.GetHttpTls())
	if err == nil || !transportFailure(err) {
		return resp, err
	}
	t.dropForward(req.GetComponent())
	addr, ferr := t.componentForward(ctx, req.GetComponent())
	if ferr != nil {
		return nil, err // the original failure is what the caller was doing
	}
	return send(ctx, addr, req, ref.GetHttpTls())
}

// componentForward returns the component's cached forward, opening one to a
// Running pod if there is none.
func (t *Target) componentForward(ctx context.Context, comp string) (string, error) {
	t.mu.Lock()
	if f, ok := t.forwards[comp]; ok {
		t.mu.Unlock()
		return f.addr, nil
	}
	t.mu.Unlock()

	pods, ref, ns, err := t.pods(ctx, comp)
	if err != nil {
		return "", err
	}
	p := runningPod(pods)
	if p == nil {
		return "", status.Errorf(codes.Unavailable, "component %q has no Running pod in %s", comp, ns)
	}
	port, err := httpPort(p, comp, ref)
	if err != nil {
		return "", err
	}
	addr, stop, err := t.openForward(ctx, ns, p.Name, port)
	if err != nil {
		return "", err
	}
	return t.keepForward(comp, &openForward{pod: p.Name, addr: addr, stop: stop})
}

// keepForward caches f under key and returns the address to use: f's, or a
// concurrent call's that won.
func (t *Target) keepForward(key string, f *openForward) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		f.stop()
		return "", errors.New("kubetarget: closed")
	}
	if won, ok := t.forwards[key]; ok {
		f.stop()
		return won.addr, nil
	}
	t.forwards[key] = f
	return f.addr, nil
}

func (t *Target) dropForward(comp string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if f, ok := t.forwards[comp]; ok {
		f.stop()
		delete(t.forwards, comp)
	}
}

func (t *Target) openForward(ctx context.Context, ns, pod string, port int) (string, func(), error) {
	if t.forward == nil {
		return "", nil, status.Error(codes.Unimplemented, "kubetarget: no port-forwarder configured")
	}
	return t.forward(ctx, ns, pod, port)
}

// httpPort is the component's http_port, else the first port the chosen
// container declares.
func httpPort(p *corev1.Pod, comp string, ref *chaos.ComponentRef) (int, error) {
	if port := ref.GetHttpPort(); port > 0 {
		return int(port), nil
	}
	name, err := chooseContainer(p, comp, ref)
	if err != nil {
		return 0, err
	}
	for _, c := range p.Spec.Containers {
		if c.Name == name && len(c.Ports) > 0 {
			return int(c.Ports[0].ContainerPort), nil
		}
	}
	return 0, status.Errorf(codes.FailedPrecondition,
		"component %q has no http_port in the descriptor, and container %q declares no port", comp, name)
}

// transportFailure reports whether err means the forward is gone, not that the
// component answered.
func transportFailure(err error) bool {
	var ne net.Error
	var ue *url.Error
	return errors.As(err, &ne) || errors.As(err, &ue) || errors.Is(err, io.EOF)
}

// send makes req to addr, the component's forward: over TLS, unverified, when
// secure (ComponentRef.http_tls), as the forward's 127.0.0.1 matches no
// certificate and a control plane's is its own.
func send(ctx context.Context, addr string, req *chaos.HttpReq, secure bool) (*chaos.HttpResp, error) {
	method := req.GetMethod()
	if method == "" {
		method = http.MethodGet
	}
	var body io.Reader
	if len(req.GetBody()) > 0 {
		body = bytes.NewReader(req.GetBody())
	}
	scheme, client := "http://", &http.Client{Timeout: requestTimeout}
	if secure {
		scheme = "https://"
		client.Transport = &http.Transport{TLSClientConfig: &tls.Config{
			MinVersion:         tls.VersionTLS12,
			InsecureSkipVerify: true, //nolint:gosec // opt-in per component; see send
		}}
	}
	r, err := http.NewRequestWithContext(ctx, method, scheme+addr+req.GetPath(), body)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	for k, v := range req.GetHeaders() {
		r.Header.Set(k, v)
	}
	resp, err := client.Do(r)
	if err != nil {
		return nil, fmt.Errorf("%s %s%s: %w", method, req.GetComponent(), req.GetPath(), err)
	}
	defer func() { _ = resp.Body.Close() }() //nolint:errcheck // the body was read in full
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read %s%s: %w", req.GetComponent(), req.GetPath(), err)
	}
	headers := make(map[string]string, len(resp.Header))
	for k := range resp.Header {
		headers[k] = resp.Header.Get(k)
	}
	return &chaos.HttpResp{Code: chaos.HTTPStatus(resp.StatusCode), Headers: headers, Body: data}, nil
}

// spdyForward is the production forwardFunc: a client-go SPDY port-forward on
// a free local port. It needs a real API server, so it is covered by an
// integration test, not the unit tests.
func (t *Target) spdyForward(ctx context.Context, ns, pod string, remote int) (string, func(), error) {
	rt, upgrader, err := spdy.RoundTripperFor(t.restCfg)
	if err != nil {
		return "", nil, fmt.Errorf("port-forward %s/%s: %w", ns, pod, err)
	}
	u := t.cs.CoreV1().RESTClient().Post().Resource("pods").Namespace(ns).Name(pod).SubResource("portforward").URL()
	dialer := spdy.NewDialer(upgrader, &http.Client{Transport: rt}, http.MethodPost, u)
	stopCh := make(chan struct{})
	readyCh := make(chan struct{})
	fw, err := portforward.NewOnAddresses(dialer, []string{"127.0.0.1"},
		[]string{fmt.Sprintf("0:%d", remote)}, stopCh, readyCh, io.Discard, io.Discard)
	if err != nil {
		return "", nil, fmt.Errorf("port-forward %s/%s: %w", ns, pod, err)
	}
	errCh := make(chan error, 1)
	go func() { errCh <- fw.ForwardPorts() }()
	stopped := false
	stop := func() {
		if !stopped {
			stopped = true
			close(stopCh)
		}
	}
	timer := time.NewTimer(forwardReadyTimeout)
	defer timer.Stop()
	select {
	case <-readyCh:
	case ferr := <-errCh:
		if ferr == nil {
			ferr = errors.New("forward ended before it was ready")
		}
		return "", nil, fmt.Errorf("port-forward %s/%s: %w", ns, pod, ferr)
	case <-ctx.Done():
		stop()
		return "", nil, ctx.Err()
	case <-timer.C:
		stop()
		return "", nil, fmt.Errorf("port-forward %s/%s never became ready", ns, pod)
	}
	ports, err := fw.GetPorts()
	if err != nil || len(ports) == 0 {
		stop()
		return "", nil, fmt.Errorf("port-forward %s/%s: no local port: %w", ns, pod, err)
	}
	return fmt.Sprintf("127.0.0.1:%d", ports[0].Local), stop, nil
}
