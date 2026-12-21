// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package rig_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/blairham/chaos-lab/sdk/go/rig"
)

// A three-broker KRaft quorum is three components: kafka is a broker of its
// own accord, the other two by kafka_broker, and the provider gets them in
// order; a component can opt out.
func TestThreeBrokerRig(t *testing.T) {
	p, doc := render(t, spec(map[string]string{
		"kafka.image": "apache/kafka:3.9.1", "kafka-1.image": "apache/kafka:3.9.1", "kafka-2.image": "apache/kafka:3.9.1",
		"kafka-1.kafka_broker": "true", "kafka-2.kafka_broker": "true", "api.image": "x",
	}, "kafka", "kafka-1", "kafka-2", "api"))
	if got := p.KafkaBrokers(); !reflect.DeepEqual(got, []string{"kafka", "kafka-1", "kafka-2"}) {
		t.Errorf("brokers = %v", got)
	}
	for _, name := range []string{"kafka", "kafka-1", "kafka-2"} {
		if svc(t, doc, name)["image"] != "apache/kafka:3.9.1" {
			t.Errorf("%s not rendered", name)
		}
	}
	p, _ = render(t, spec(map[string]string{"kafka.image": "x", "kafka.kafka_broker": "false"}, "kafka"))
	if got := p.KafkaBrokers(); len(got) != 0 {
		t.Errorf("an opted-out kafka is a broker: %v", got)
	}
}

// readiness_http_path is an httpGet probe on http_port, HTTPS with tls, and
// tls reaches the descriptor through Component.
func TestReadinessHTTPPathAndTLS(t *testing.T) {
	p, doc := render(t, spec(map[string]string{
		"api.image": "x", "api.http_port": "8443", "api.readiness_http_path": "/readyz", "api.tls": "true",
		"web.image": "x", "web.http_port": "8080", "web.readiness_http_path": "/ready",
		"plain.image": "x", "plain.http_port": "8080",
	}, "api", "web", "plain"))
	want := map[string]any{"path": "/readyz", "port": float64(8443), "scheme": "HTTPS"}
	if got := at(t, svc(t, doc, "api"), "x-kind-compose", "readinessHTTP"); !reflect.DeepEqual(got, want) {
		t.Errorf("api probe = %v, want %v", got, want)
	}
	if got := at(t, svc(t, doc, "web"), "x-kind-compose", "readinessHTTP", "scheme"); got != "HTTP" {
		t.Errorf("web scheme = %v", got)
	}
	if _, ok := svc(t, doc, "plain")["x-kind-compose"]; ok {
		t.Error("a component without readiness_http_path got an extension")
	}
	if !p.Components["api"].TLS || p.Components["web"].TLS {
		t.Errorf("TLS = %v, %v; want only api", p.Components["api"].TLS, p.Components["web"].TLS)
	}
	if p.Components["api"].ReadyPath != "" {
		t.Error("readiness_http_path set the host's ready_path")
	}
}

func TestNewKnobRefusals(t *testing.T) {
	for want, knobs := range map[string]map[string]string{
		"needs http_port":      {"a.image": "x", "a.readiness_http_path": "/r"},
		"want a path starting": {"a.image": "x", "a.http_port": "80", "a.readiness_http_path": "r"},
		"a.tls":                {"a.image": "x", "a.tls": "yes please"},
		"a.kafka_broker":       {"a.image": "x", "a.kafka_broker": "sure"},
		"one component per":    {"a.image": "x", "a.stateful_replicas": "3"},
		"publish not-ready":    {"a.image": "x", "a.publish_not_ready": "true"},
	} {
		_, err := rig.Compose(spec(knobs, "a"), rig.Options{BaseDir: "/work"})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: err = %v, want %q", knobs, err, want)
		}
	}
}
