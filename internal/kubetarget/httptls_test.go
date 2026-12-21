// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kubetarget

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// A component whose HTTP port serves TLS (http_tls) is asked over https,
// with its own certificate accepted, by HttpReady, HttpRequest and a request
// to one pod; one that does not is asked over http.
func TestHTTPTLS(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "https://")
	for _, secure := range []bool{true, false} {
		ref := apiRef()
		ref.HttpPort, ref.HttpTls = 8443, secure
		tg, _ := newFake(env(map[string]*chaos.ComponentRef{"api": ref}), apiPod("api-a"))
		tg.forward = (&fakeForwarder{addr: addr}).forward
		ctx := context.Background()
		ready, rerr := tg.HttpReady(ctx, &chaos.Component{Component: "api"})
		resp, err := tg.HttpRequest(ctx, &chaos.HttpReq{Component: "api", Path: "/x"})
		one, oerr := tg.HttpRequest(ctx, &chaos.HttpReq{Component: "api", Path: "/x", Pod: "api-a"})
		if secure && (rerr != nil || ready.GetCode() != http.StatusNoContent || err != nil ||
			resp.GetCode() != http.StatusNoContent || oerr != nil || one.GetCode() != http.StatusNoContent) {
			t.Errorf("http_tls: ready %v %v, request %v %v, one pod %v %v; want 204 each",
				ready.GetCode(), rerr, resp.GetCode(), err, one.GetCode(), oerr)
		}
		if !secure && (ready.GetCode() == http.StatusNoContent || resp.GetCode() == http.StatusNoContent) {
			t.Error("plain http reached a TLS server")
		}
	}
}
