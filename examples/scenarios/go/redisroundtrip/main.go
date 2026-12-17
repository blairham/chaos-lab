// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Command redisroundtrip-scenario is an example scenario plugin: it writes a
// string key and a set member to the environment's Redis and finds exactly
// those keys again with a SCAN. It needs the redis capability, which the kube
// Target offers only when the descriptor's "redis" endpoint answered PING, so
// it runs against ElastiCache, a stand-in at the same address, or a Redis in
// the cluster alike:
//
//	chaos-lab run -s RedisRoundTrip \
//	  -attach -context kind-dev -namespace shop -endpoint redis=shop/redis:6379
//
// Add -endpoint redis.password=... (better, an -environment file) for AUTH and
// -endpoint redis.tls=true for in-transit encryption. Its keys are left under
// chaoslab:roundtrip:<nonce>: the wire has no delete.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"slices"

	"github.com/blairham/chaos-lab/sdk/go/scenario"
)

type redisRoundTrip struct{}

func (redisRoundTrip) Name() string { return "RedisRoundTrip" }

func (redisRoundTrip) Description() string {
	return "Write a key and a set member to the environment's Redis; find exactly those with SCAN."
}

func (redisRoundTrip) Required() []scenario.Capability {
	return []scenario.Capability{scenario.Redis}
}

func (redisRoundTrip) Run(ctx context.Context, t *scenario.Target) scenario.Verdict {
	b := make([]byte, 6)
	_, _ = rand.Read(b) //nolint:errcheck // crypto/rand.Read never fails
	prefix := "chaoslab:roundtrip:" + hex.EncodeToString(b)
	key, set := prefix+":key", prefix+":set"

	t.Step("SET %s and SADD %s", key, set)
	if err := t.RedisSet(ctx, key, "value"); err != nil {
		return t.Fail("set %s: %v", key, err)
	}
	if err := t.RedisSAdd(ctx, set, "member"); err != nil {
		return t.Fail("sadd %s: %v", set, err)
	}
	got, err := t.RedisScan(ctx, prefix+":*")
	if err != nil {
		return t.Fail("scan %s:*: %v", prefix, err)
	}
	t.Step("SCAN %s:* found %v", prefix, got)
	if want := []string{key, set}; !slices.Equal(got, want) {
		return t.Fail("scan found %v, want %v", got, want)
	}
	// A pattern that matches nothing finds nothing: the scan filters.
	none, err := t.RedisScan(ctx, prefix+":nothing-*")
	if err != nil || len(none) != 0 {
		return t.Fail("scan of an unused pattern: %v, %v; want nothing", none, err)
	}
	return t.Pass("wrote %s and %s and found exactly them", key, set)
}

func main() { scenario.Serve(redisRoundTrip{}) }
