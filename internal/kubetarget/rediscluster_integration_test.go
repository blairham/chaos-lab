// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package kubetarget

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// onlyBox runs only the box pod itEnv waits for: the cluster is elsewhere.
func onlyBox(ctx context.Context, cs kubernetes.Interface, ns string) error {
	_, err := cs.CoreV1().Pods(ns).Create(ctx, boxPod("box", corev1.RestartPolicyAlways), metav1.CreateOptions{})
	return err
}

// TestIntegrationRedisCluster drives ElastiCache with cluster mode enabled
// (#49): kind-aws's stand-in, or a real one. It needs one already running, so
// it is skipped unless CHAOS_LAB_IT_REDIS_CLUSTER holds the redis endpoints,
// semicolon-separated key=value pairs without the "redis." prefix and with
// "redis" for the configuration endpoint, on a cluster of more than one shard.
// For a kind-aws services instance:
//
//	redis=clustercfg.<group>...:6379;node_map=clustercfg...=<ns>/elasticache-<group>,
//	<group>-0001-001...=<ns>/elasticache-<group>-0.elasticache-<group>-nodes,...;
//	tls_ca=<path>;password=<auth token>
//
// Keys written through the Target land on every shard and RedisScan finds them
// all; the same endpoint as a single node does not, which proves the client.
func TestIntegrationRedisCluster(t *testing.T) {
	spec := os.Getenv("CHAOS_LAB_IT_REDIS_CLUSTER")
	if spec == "" {
		t.Skip("CHAOS_LAB_IT_REDIS_CLUSTER is not set")
	}
	eps := map[string]string{}
	for _, kv := range strings.Split(spec, ";") {
		k, v, _ := strings.Cut(strings.TrimSpace(kv), "=")
		if k == "redis" {
			eps[k] = v
		} else if k != "" {
			eps["redis."+k] = v
		}
	}
	const n = 60
	prefix := fmt.Sprintf("it-cluster-%d:", time.Now().UnixNano())
	t.Run("cluster", func(t *testing.T) {
		tg, _ := itEnv(t, nil, onlyBox, noPrometheus)
		itBrokers(t, tg, eps)
		if tg.redis == nil {
			t.Fatalf("redis never answered: %v", tg.redisErr)
		}
		ctx := t.Context()
		for i := range n {
			if _, err := tg.RedisSet(ctx, &chaos.RedisKV{Key: fmt.Sprintf("%s%d", prefix, i), Value: "v"}); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := tg.RedisSAdd(ctx, &chaos.RedisKV{Key: prefix + "set", Value: "m"}); err != nil {
			t.Fatal(err)
		}
		keys, err := tg.RedisScan(ctx, &chaos.RedisPattern{Pattern: prefix + "*"})
		if err != nil || len(keys.GetKeys()) != n+1 {
			t.Fatalf("scan found %d keys, want %d: %v", len(keys.GetKeys()), n+1, err)
		}
		// Each key once before any dedupe: the primaries, not their replicas.
		if raw, err := scanRedis(ctx, tg.redis, prefix+"*"); err != nil || len(raw) != n+1 {
			t.Errorf("the walk saw %d keys, want %d: %v", len(raw), n+1, err)
		}
	})
	t.Run("as one node", func(t *testing.T) {
		tg, _ := itEnv(t, nil, onlyBox, noPrometheus)
		one := map[string]string{"redis.cluster": "false"}
		for k, v := range eps {
			if k != "redis.node_map" {
				one[k] = v
			}
		}
		if strings.Contains(one["redis"], "/") {
			t.Skip("an in-cluster endpoint")
		}
		// The configuration endpoint's own forward, as the map gave it.
		host := one["redis"]
		for entry := range strings.SplitSeq(eps["redis.node_map"], ",") {
			if from, to, _ := strings.Cut(entry, "="); strings.EqualFold(strings.TrimSpace(from), hostOf(host)) {
				_, port, _ := strings.Cut(host, ":")
				one["redis"] = strings.TrimSpace(to) + ":" + port
				one["redis.tls_server_name"] = hostOf(host)
			}
		}
		itBrokers(t, tg, one)
		if tg.redis == nil {
			t.Fatalf("redis never answered: %v", tg.redisErr)
		}
		var moved int
		for i := range n {
			if _, err := tg.RedisSet(t.Context(), &chaos.RedisKV{Key: fmt.Sprintf("%s%d", prefix, i), Value: "v"}); err != nil {
				if !strings.Contains(err.Error(), "MOVED") {
					t.Fatal(err)
				}
				moved++
			}
		}
		if moved == 0 {
			t.Fatal("every key was on one node: the cluster has one shard, and proves nothing")
		}
		t.Logf("%d of %d keys were on another shard", moved, n)
	})
}
