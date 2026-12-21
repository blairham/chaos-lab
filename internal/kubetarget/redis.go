// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kubetarget

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"k8s.io/apimachinery/pkg/util/wait"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// The Redis primitives (capability redis) talk to the server at the
// descriptor's "redis" endpoint: host:port (an ElastiCache primary endpoint, a
// stand-in at the same name) or <namespace>/<service>:<port>, reached by
// port-forward. Beside it, in the same endpoints map:
//
//	redis.tls                       "true": dial TLS (ElastiCache in-transit encryption)
//	redis.tls_server_name           the name the certificate is checked against; default the
//	                                endpoint's host, or <service>.<namespace>.svc in the cluster
//	redis.tls_ca                    a PEM bundle, inline or a path; default the system roots
//	redis.tls_insecure_skip_verify  "true": do not check the certificate (a self-signed stand-in)
//	redis.username                  the ACL user (ElastiCache RBAC); default "default"
//	redis.password                  the AUTH token
//
// Any tls_* key turns TLS on. Cluster mode, with redis.cluster and
// redis.node_map, is in rediscluster.go.

// redisForward is the Redis port-forward's key in Target.forwards.
const redisForward = "\x00redis"

func init() {
	// go-redis prints every failed dial to stderr; a run's output is the
	// scenario's, and the error reaches the caller anyway.
	redis.SetLogger(redisLog{})
}

// redisLog sends go-redis's own log lines to slog at debug level.
type redisLog struct{}

func (redisLog) Printf(ctx context.Context, format string, v ...any) {
	slog.DebugContext(ctx, "redis: "+fmt.Sprintf(format, v...))
}

// brokerCheck bounds how long New waits for the Kafka and Redis endpoints to
// answer: a broker that is still starting gets that long.
const brokerCheck = 30 * time.Second

// errNoEndpoint is the reason a capability is not offered when the
// environment names no endpoint for it.
func errNoEndpoint(name string) error {
	return fmt.Errorf("the environment names no %s endpoint", name)
}

// dialEndpoint opens a TCP connection to a: directly, or through the
// port-forward cached under key.
func (t *Target) dialEndpoint(ctx context.Context, key string, a endpointAddr) (net.Conn, error) {
	if a.svc == nil {
		return dialTCP(ctx, a.direct)
	}
	return t.dialForwarded(ctx, key, func(ctx context.Context) (podTarget, error) {
		return t.serviceTarget(ctx, *a.svc)
	})
}

// serverName is the host a client means to reach at a, which TLS verifies.
func serverName(a endpointAddr) string {
	if a.svc != nil {
		return a.svc.service + "." + a.svc.namespace + ".svc"
	}
	return hostOf(a.direct)
}

// redisSource builds the Redis client and checks the server answers PING
// within brokerCheck. It is nil, with the reason, when there is no endpoint
// or it does not answer, and then redis is not advertised.
func (t *Target) redisSource(ctx context.Context) (redis.UniversalClient, error) {
	eps := t.env.GetEndpoints()
	ep := eps[chaos.EndpointRedis]
	if ep == "" {
		return nil, errNoEndpoint(chaos.EndpointRedis)
	}
	a, err := parseEndpointAddr(chaos.EndpointRedis, ep)
	if err != nil {
		return nil, err
	}
	set, err := parseSettings(eps, chaos.EndpointRedis, redisClusterKey, redisNodeMapKey)
	if err != nil {
		return nil, err
	}
	cluster, err := redisIsCluster(a, strings.TrimSpace(eps[chaos.EndpointRedis+"."+redisClusterKey]))
	if err != nil {
		return nil, err
	}
	nodes, err := parseAddrMap(chaos.EndpointRedis+"."+redisNodeMapKey, eps[chaos.EndpointRedis+"."+redisNodeMapKey])
	if err != nil {
		return nil, err
	}
	if len(nodes) > 0 && !cluster {
		return nil, fmt.Errorf("redis.%s is set but %s is not a cluster (set redis.%s)", redisNodeMapKey, a, redisClusterKey)
	}
	var cl redis.UniversalClient
	if cluster {
		cl = t.redisClusterClient(a, set, nodes)
	} else {
		cl = t.redisNodeClient(a, set)
	}
	var last error
	err = wait.PollUntilContextTimeout(ctx, time.Second, t.brokerCheck, true, func(ctx context.Context) (bool, error) {
		perr := pingRedis(ctx, cl)
		if perr != nil && ctx.Err() == nil {
			last = perr // the poll's own deadline is not the reason
		}
		// Refused credentials do not get better with waiting.
		if perr != nil && authRefused(perr) {
			return false, perr
		}
		return perr == nil, nil
	})
	if err != nil {
		_ = cl.Close() //nolint:errcheck // never used
		if last == nil {
			last = err
		}
		return nil, fmt.Errorf("redis at %s is not usable (waited up to %s for PING): %w", a, t.brokerCheck, last)
	}
	return cl, nil
}

// authRefused is a server that answered and refused the credentials (but not
// one still LOADING, which is also a server error).
func authRefused(err error) bool {
	var re redis.Error
	if !errors.As(err, &re) {
		return false
	}
	msg := re.Error()
	return strings.HasPrefix(msg, "WRONGPASS") || strings.HasPrefix(msg, "NOAUTH") || strings.HasPrefix(msg, "ERR AUTH")
}

// redisClient is the client, or FailedPrecondition saying why there is none.
func (t *Target) redisClient() (redis.UniversalClient, error) {
	if t.redis == nil {
		reason := t.redisErr
		if reason == nil {
			reason = errNoEndpoint(chaos.EndpointRedis)
		}
		return nil, status.Errorf(codes.FailedPrecondition, "no redis: %v", reason)
	}
	return t.redis, nil
}

// redisError maps a Redis client error to a status: a canceled run stays
// canceled, the rest is the server or the path to it being unavailable.
func redisError(ctx context.Context, op, key string, err error) error {
	if ctx.Err() != nil {
		return status.FromContextError(ctx.Err()).Err()
	}
	var re redis.Error
	if errors.As(err, &re) {
		// The server answered and refused: WRONGTYPE, NOAUTH, OOM.
		return status.Errorf(codes.FailedPrecondition, "redis %s %q: %v", op, key, err)
	}
	return status.Errorf(codes.Unavailable, "redis %s %q: %v", op, key, err)
}

// RedisSet sets a string key.
func (t *Target) RedisSet(ctx context.Context, kv *chaos.RedisKV) (*chaos.Empty, error) {
	cl, err := t.redisClient()
	if err != nil {
		return nil, err
	}
	if err := cl.Set(ctx, kv.GetKey(), kv.GetValue(), 0).Err(); err != nil {
		return nil, redisError(ctx, "set", kv.GetKey(), err)
	}
	return &chaos.Empty{}, nil
}

// RedisSAdd adds a member to a set: key is the set, value the member.
func (t *Target) RedisSAdd(ctx context.Context, kv *chaos.RedisKV) (*chaos.Empty, error) {
	cl, err := t.redisClient()
	if err != nil {
		return nil, err
	}
	if err := cl.SAdd(ctx, kv.GetKey(), kv.GetValue()).Err(); err != nil {
		return nil, redisError(ctx, "sadd", kv.GetKey(), err)
	}
	return &chaos.Empty{}, nil
}

// RedisScan returns the keys matching a glob, sorted, each once. It walks
// SCAN to the end rather than calling KEYS, which blocks the server, on every
// primary of a cluster.
func (t *Target) RedisScan(ctx context.Context, req *chaos.RedisPattern) (*chaos.RedisKeys, error) {
	cl, err := t.redisClient()
	if err != nil {
		return nil, err
	}
	pattern := req.GetPattern()
	if pattern == "" {
		pattern = "*"
	}
	keys, err := scanRedis(ctx, cl, pattern)
	if err != nil {
		return nil, redisError(ctx, "scan", pattern, err)
	}
	// SCAN may return a key more than once.
	slices.Sort(keys)
	keys = slices.Compact(keys)
	if keys == nil {
		keys = []string{}
	}
	return &chaos.RedisKeys{Keys: keys}, nil
}

// redisNodeClient is the client for a single server (cluster mode disabled):
// every connection goes to the endpoint.
func (t *Target) redisNodeClient(a endpointAddr, set clientSettings) *redis.Client {
	name := serverName(a)
	return redis.NewClient(&redis.Options{
		Addr:     a.String(),
		Username: set.username,
		Password: set.password,
		// No CLIENT SETINFO: older servers and stand-ins answer it with an error.
		DisableIdentity: true,
		DialTimeout:     dialTimeout,
		Dialer: func(ctx context.Context, _, _ string) (net.Conn, error) {
			conn, derr := t.dialEndpoint(ctx, redisForward, a)
			if derr != nil {
				return nil, derr
			}
			return set.wrapTLS(ctx, conn, name)
		},
	})
}
