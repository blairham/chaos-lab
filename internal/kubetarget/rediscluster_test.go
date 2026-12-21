// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kubetarget

import (
	"reflect"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
	corev1 "k8s.io/api/core/v1"
)

// The endpoint is a cluster by its configuration endpoint's name, unless
// redis.cluster says otherwise.
func TestRedisIsCluster(t *testing.T) {
	for _, tc := range []struct {
		ep, setting string
		want        bool
	}{
		{"clustercfg.sessions.abc123.use1.cache.amazonaws.com:6379", "", true},
		{"ClusterCfg.sessions.abc123.use1.cache.amazonaws.com:6379", "", true},
		{"master.sessions.abc123.use1.cache.amazonaws.com:6379", "", false},
		{"clustercfg.sessions.abc123.use1.cache.amazonaws.com:6379", "false", false},
		{"redis.example:6379", "true", true},
		{"data/redis:6379", "", false},
		{"data/redis:6379", "true", true},
	} {
		a, err := parseEndpointAddr("redis", tc.ep)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := redisIsCluster(a, tc.setting); err != nil || got != tc.want {
			t.Errorf("%s with cluster=%q: %v, %v; want %v", tc.ep, tc.setting, got, err, tc.want)
		}
	}
	a, _ := parseEndpointAddr("redis", "r:1")
	if _, err := redisIsCluster(a, "maybe"); err == nil {
		t.Error("cluster=maybe accepted")
	}
}

// Settings that cannot work are the reason redis is not offered.
func TestRedisClusterSettings(t *testing.T) {
	for name, tc := range map[string]struct {
		eps  map[string]string
		want string
	}{
		"map without a cluster": {
			map[string]string{"redis": "r.example:6379", "redis.node_map": "n1.example=data/redis"},
			"redis.node_map is set but",
		},
		"bad map": {
			map[string]string{"redis": "r.example:6379", "redis.cluster": "true", "redis.node_map": "n1.example"},
			"redis.node_map entry",
		},
		"bad cluster": {map[string]string{"redis": "r.example:6379", "redis.cluster": "maybe"}, "cluster"},
	} {
		tg := brokerFake(t, tc.eps)
		tg.detectBrokers(t.Context())
		if tg.redis != nil || tg.redisErr == nil || !strings.Contains(tg.redisErr.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, tg.redisErr, tc.want)
		}
	}
}

// Each address a cluster announces is reached the way the settings say: a
// mapped node through a forward to its pod, with TLS checking the node's own
// name; the seed at the endpoint; the rest as announced.
func TestDialRedisNode(t *testing.T) {
	m := miniredis.RunT(t)
	tg := brokerFake(t, nil, redisService(), redisPod("u0"),
		pod("redis-1", "data", map[string]string{"app": "redis"}, corev1.PodRunning, "redis"))
	fw := &portForwarder{fakeForwarder: fakeForwarder{addr: m.Addr()}}
	tg.forward = fw.forward
	nodes, err := parseAddrMap("redis.node_map", "n2.example=data/redis-1.redis:7000")
	if err != nil {
		t.Fatal(err)
	}
	direct, _ := parseEndpointAddr("redis", m.Addr())
	dial := func(a endpointAddr, addr string) string {
		t.Helper()
		conn, name, err := tg.dialRedisNode(t.Context(), a, a.String(), addr, nodes)
		if err != nil {
			t.Fatalf("%s: %v", addr, err)
		}
		_ = conn.Close()
		return name
	}
	// A node a direct cluster announces that the map does not name is dialed
	// as announced: here the server itself, under a seed that is not it.
	if conn, name, err := tg.dialRedisNode(t.Context(), direct, "seed.example:6379", m.Addr(), nodes); err != nil ||
		name != "127.0.0.1" || len(fw.calls) != 0 {
		t.Errorf("unmapped direct node: %q, %v, forwards %v; want dialed directly", name, err, fw.calls)
	} else {
		_ = conn.Close()
	}
	if name := dial(direct, "n2.example:6379"); name != "n2.example" ||
		!reflect.DeepEqual(fw.calls, []string{"redis-1"}) || !reflect.DeepEqual(fw.ports, []int{7000}) {
		t.Errorf("mapped node: name %q, forwards %v on %v; want n2.example, redis-1:7000", name, fw.calls, fw.ports)
	}
	if name := dial(direct, m.Addr()); name != "127.0.0.1" || len(fw.calls) != 1 {
		t.Errorf("seed: name %q, forwards %v; want dialed directly", name, fw.calls)
	}
	inCluster, _ := parseEndpointAddr("redis", "data/redis:6379")
	if name := dial(inCluster, inCluster.String()); name != "redis.data.svc" || fw.calls[len(fw.calls)-1] != "redis-0" {
		t.Errorf("in-cluster seed: name %q, forwards %v", name, fw.calls)
	}
	if name := dial(
		inCluster,
		"redis-1.redis.data.svc.cluster.local:6379",
	); name != "redis-1.redis.data.svc.cluster.local" ||
		fw.calls[len(fw.calls)-1] != "redis-1" {
		t.Errorf("announced pod name: name %q, forwards %v", name, fw.calls)
	}
	// <pod>.<service> is in the endpoint's namespace.
	if name := dial(inCluster, "redis-1.redis:6379"); name != "redis-1.redis" || fw.calls[len(fw.calls)-1] != "redis-1" {
		t.Errorf("announced short name: name %q, forwards %v", name, fw.calls)
	}
}
