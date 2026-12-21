// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kubetarget

import (
	"context"
	"fmt"
	"net"
	"strings"
	"sync"

	"github.com/redis/go-redis/v9"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// Cluster mode (#49): ElastiCache with cluster mode enabled is reached at its
// configuration endpoint (clustercfg.<group>...cache.amazonaws.com) and shards
// its keys over several primaries, so a single-node client gets MOVED for
// most keys and SCAN sees one shard. The redis endpoint is a cluster when its
// host starts with "clustercfg." or redis.cluster is "true", and then:
//
//	redis.cluster    "true": a cluster, whatever the endpoint is called; "false": not one
//	redis.node_map   <node host>[:<port>]=<namespace>/<name>[:<port>],...: where each node
//	                 is reached, for a stand-in whose nodes have names only the cluster's
//	                 DNS rewrites (kind-aws names them as AWS does)
//
// A node_map name is a Service or a StatefulSet pod as <pod>.<service>; the
// configuration endpoint may be mapped too. A node not in the map is dialed
// as it announces itself when the endpoint is direct, as any client in the
// same network would, and through the API server (a pod IP, a cluster DNS
// name) when the endpoint is in the cluster. TLS checks the node's own name.
// The client follows MOVED and ASK, every shard must answer PING before redis
// is offered, and RedisScan visits every primary.

// redis settings beside settingKeys.
const (
	redisClusterKey = "cluster"
	redisNodeMapKey = "node_map"
)

// redisNodeForward prefixes a cluster node's forward key in Target.forwards.
const redisNodeForward = "\x00redis-node\x00"

// redisIsCluster says whether the endpoint is a cluster: as redis.cluster
// says, else by the configuration endpoint's name.
func redisIsCluster(a endpointAddr, setting string) (bool, error) {
	if setting != "" {
		return boolSetting(chaos.EndpointRedis, redisClusterKey, setting)
	}
	return a.svc == nil && strings.HasPrefix(strings.ToLower(hostOf(a.direct)), "clustercfg."), nil
}

// redisClusterClient is the cluster client: the seed is the endpoint, every
// other address a node the cluster announced.
func (t *Target) redisClusterClient(a endpointAddr, set clientSettings, nodes brokerMap) *redis.ClusterClient {
	seed := a.String()
	return redis.NewClusterClient(&redis.ClusterOptions{
		Addrs:           []string{seed},
		Username:        set.username,
		Password:        set.password,
		DisableIdentity: true,
		DialTimeout:     dialTimeout,
		Dialer: func(ctx context.Context, _, addr string) (net.Conn, error) {
			conn, name, err := t.dialRedisNode(ctx, a, seed, addr, nodes)
			if err != nil {
				return nil, err
			}
			return set.wrapTLS(ctx, conn, name)
		},
	})
}

// dialRedisNode opens a connection to addr, the seed or a node, and says the
// name TLS checks there.
func (t *Target) dialRedisNode(
	ctx context.Context, a endpointAddr, seed, addr string, nodes brokerMap,
) (net.Conn, string, error) {
	if rt, mapped := nodes.route(addr); mapped {
		conn, err := t.dialForwarded(ctx, redisNodeForward+addr, func(ctx context.Context) (podTarget, error) {
			return t.brokerTarget(ctx, rt.namespace, net.JoinHostPort(rt.service, rt.port))
		})
		if err != nil {
			err = fmt.Errorf("redis node %s, mapped by redis.%s to %s: %w", addr, redisNodeMapKey, rt, err)
		}
		return conn, hostOf(addr), err
	}
	switch {
	case addr == seed:
		conn, err := t.dialEndpoint(ctx, redisForward, a)
		return conn, serverName(a), err
	case a.svc == nil:
		conn, err := dialTCP(ctx, addr)
		return conn, hostOf(addr), err
	default:
		conn, err := t.dialForwarded(ctx, redisNodeForward+addr, func(ctx context.Context) (podTarget, error) {
			return t.brokerTarget(ctx, a.svc.namespace, addr)
		})
		return conn, hostOf(addr), err
	}
}

// pingRedis is nil once the server answers PING, or for a cluster every
// shard's primary and replicas do.
func pingRedis(ctx context.Context, cl redis.UniversalClient) error {
	cc, ok := cl.(*redis.ClusterClient)
	if !ok {
		return cl.Ping(ctx).Err()
	}
	return cc.ForEachShard(ctx, func(ctx context.Context, c *redis.Client) error {
		if err := c.Ping(ctx).Err(); err != nil {
			return fmt.Errorf("%s: %w", c.Options().Addr, err)
		}
		return nil
	})
}

// scanRedis is every key matching pattern, each once: on each primary of a
// cluster, else on the server.
func scanRedis(ctx context.Context, cl redis.UniversalClient, pattern string) ([]string, error) {
	cc, ok := cl.(*redis.ClusterClient)
	if !ok {
		return scanNode(ctx, cl, pattern)
	}
	var mu sync.Mutex
	var keys []string
	err := cc.ForEachMaster(ctx, func(ctx context.Context, c *redis.Client) error {
		ks, err := scanNode(ctx, c, pattern)
		mu.Lock()
		defer mu.Unlock()
		keys = append(keys, ks...)
		return err
	})
	return keys, err
}

// scanNode walks SCAN on one server.
func scanNode(ctx context.Context, c redis.Cmdable, pattern string) ([]string, error) {
	var keys []string
	it := c.Scan(ctx, 0, pattern, 1000).Iterator()
	for k := range it.Vals(ctx) {
		keys = append(keys, k)
	}
	return keys, it.Err()
}
