// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kubetarget

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// kafka.broker_map maps the names brokers advertise to the Services that
// answer for them, for a stand-in that advertises names only the cluster's
// DNS rewrites (an MSK stand-in at b-1.<cluster>...amazonaws.com):
//
//	<advertised host>[:<port>]=<namespace>/<service>[:<port>],...
//
// A broker address whose host is in the map, matched case-insensitively as
// DNS is, is reached through a port-forward to a Running pod of that Service,
// on the mapped port or else the advertised one, whether the bootstrap
// servers are direct or in the cluster. An entry with a port matches only
// that port, and wins over one without. TLS still checks the advertised name.

// brokerMapKey is the setting's key under the kafka endpoint.
const brokerMapKey = "broker_map"

// brokerRoute is where one advertised name is reached: the Service, and its
// port when the entry names one.
type brokerRoute struct {
	namespace string
	service   string
	port      string // "" is the advertised port
}

// brokerMap is the parsed kafka.broker_map, keyed by lowercase host, or
// lowercase host:port for an entry with a port.
type brokerMap map[string]brokerRoute

// parseBrokerMap reads kafka.broker_map. An empty value is an empty map; an
// entry that does not parse is an error naming it.
func parseBrokerMap(v string) (brokerMap, error) { return parseAddrMap("kafka."+brokerMapKey, v) }

// parseAddrMap reads a map of advertised addresses in broker_map's syntax,
// set as setting (kafka.broker_map, redis.node_map).
func parseAddrMap(setting, v string) (brokerMap, error) {
	m := brokerMap{}
	for entry := range strings.SplitSeq(v, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		key, rt, why := parseBrokerEntry(entry)
		if why == "" {
			if _, dup := m[key]; dup {
				why = "the advertised address is mapped twice"
			}
		}
		if why != "" {
			return nil, fmt.Errorf("%s entry %q: %s; want <advertised host>[:<port>]=<namespace>/<service>[:<port>]",
				setting, entry, why)
		}
		m[key] = rt
	}
	return m, nil
}

// parseBrokerEntry reads one entry: its map key and route, or why it does not
// parse.
func parseBrokerEntry(entry string) (string, brokerRoute, string) {
	from, to, ok := strings.Cut(entry, "=")
	from, to = strings.TrimSpace(from), strings.TrimSpace(to)
	if !ok || from == "" || to == "" {
		return "", brokerRoute{}, "no ="
	}
	key, why := brokerKey(from)
	if why != "" {
		return "", brokerRoute{}, why
	}
	ns, svc, ok := strings.Cut(to, "/")
	if !ok || ns == "" || svc == "" || strings.ContainsAny(svc, "/ ") {
		return "", brokerRoute{}, "the target is not <namespace>/<service>"
	}
	rt := brokerRoute{namespace: ns, service: svc}
	if s, p, ok := strings.Cut(svc, ":"); ok {
		if s == "" || p == "" {
			return "", brokerRoute{}, "the target's service or port is empty"
		}
		rt.service, rt.port = s, p
	}
	return key, rt, ""
}

// brokerKey is an advertised host or host:port as a map key: lowercase, as
// DNS matches names.
func brokerKey(from string) (string, string) {
	if h, p, err := net.SplitHostPort(from); err == nil {
		if _, perr := strconv.ParseUint(p, 10, 16); h == "" || perr != nil {
			return "", "the advertised address is not host:port"
		}
		return strings.ToLower(net.JoinHostPort(h, p)), ""
	}
	if strings.ContainsAny(from, ":/ ") {
		return "", "the advertised address is not a host or host:port"
	}
	return strings.ToLower(from), ""
}

// route is the Service an advertised host:port is mapped to, if any.
func (m brokerMap) route(hostport string) (serviceAddr, bool) {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		return serviceAddr{}, false
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	rt, ok := m[net.JoinHostPort(host, port)]
	if !ok {
		if rt, ok = m[host]; !ok {
			return serviceAddr{}, false
		}
	}
	a := serviceAddr(rt)
	if a.port == "" {
		a.port = port
	}
	return a, true
}

// mappedTarget resolves a mapped broker address to a Running pod of its
// Service; a Service missing or without a ready pod is Unavailable, naming the
// advertised address.
func (t *Target) mappedTarget(ctx context.Context, hostport string, a serviceAddr) (podTarget, error) {
	pt, err := t.serviceTarget(ctx, a)
	if err != nil {
		return podTarget{}, status.Errorf(codes.Unavailable, "broker address %q, mapped by kafka.%s to %s: %v",
			hostport, brokerMapKey, a, err)
	}
	return pt, nil
}
