// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package httpsend is how every Target sends a scenario's HTTP request to a
// component, once it knows an address that reaches it.
package httpsend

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

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// RequestTimeout bounds one HTTP request to a component.
const RequestTimeout = 15 * time.Second

// DefaultReadyPath is HttpReady's path when a component names none.
const DefaultReadyPath = "/ready"

// Send makes req to addr (host:port): over TLS, unverified, when secure
// (ComponentRef.http_tls), as the address a Target reaches a component at
// (a forward's 127.0.0.1, a published port) matches no certificate.
func Send(ctx context.Context, addr string, req *chaos.HttpReq, secure bool) (*chaos.HttpResp, error) {
	method := req.GetMethod()
	if method == "" {
		method = http.MethodGet
	}
	var body io.Reader
	if len(req.GetBody()) > 0 {
		body = bytes.NewReader(req.GetBody())
	}
	scheme, client := "http://", &http.Client{Timeout: RequestTimeout}
	if secure {
		scheme = "https://"
		client.Transport = &http.Transport{TLSClientConfig: &tls.Config{
			MinVersion:         tls.VersionTLS12,
			InsecureSkipVerify: true, //nolint:gosec // opt-in per component; see Send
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

// TransportFailure reports an error that never reached the component's
// HTTP server: a refused or dropped connection.
func TransportFailure(err error) bool {
	var ne net.Error
	var ue *url.Error
	return errors.As(err, &ne) || errors.As(err, &ue) || errors.Is(err, io.EOF)
}

// ConfigError reports an error that no amount of waiting fixes: the request
// or the environment's descriptor is wrong.
func ConfigError(err error) bool {
	switch status.Code(err) {
	case codes.InvalidArgument, codes.FailedPrecondition:
		return true
	default:
		return false
	}
}
