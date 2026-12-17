// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kubetarget

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// An endpoint in the descriptor is either an address this host dials as it is
// (host:port, or for Prometheus a URL), or a Service inside the cluster,
// <namespace>/<service>:<port>, reached by port-forward to one of its Running
// pods. The forward goes through the API server and the kubelet, so the runner
// needs rights only in that namespace (get on services, list on pods, create
// on pods/portforward) and no network path to the pod.

// serviceAddr is an in-cluster endpoint: <namespace>/<service>:<port>, the
// port being the Service's, by number or by name.
type serviceAddr struct {
	namespace string
	service   string
	port      string
}

func (a serviceAddr) String() string { return a.namespace + "/" + a.service + ":" + a.port }

// parseServiceAddr reads <namespace>/<service>:<port>. ok is false for any
// other shape, which may still be a host:port.
func parseServiceAddr(s string) (a serviceAddr, ok bool) {
	ns, rest, ok := strings.Cut(s, "/")
	svc, port, ok2 := strings.Cut(rest, ":")
	if !ok || !ok2 || ns == "" || svc == "" || port == "" || strings.ContainsAny(rest, "/ ") {
		return serviceAddr{}, false
	}
	return serviceAddr{namespace: ns, service: svc, port: port}, true
}

// endpointAddr is one dialable address from the descriptor: direct, or a
// Service in the cluster.
type endpointAddr struct {
	svc    *serviceAddr
	direct string // host:port
}

func (a endpointAddr) String() string {
	if a.svc != nil {
		return a.svc.String()
	}
	return a.direct
}

// parseEndpointAddr reads host:port or <namespace>/<service>:<port>.
func parseEndpointAddr(name, s string) (endpointAddr, error) {
	s = strings.TrimSpace(s)
	if a, ok := parseServiceAddr(s); ok {
		return endpointAddr{svc: &a}, nil
	}
	host, port, err := net.SplitHostPort(s)
	if err != nil || host == "" || port == "" || strings.Contains(s, "/") {
		return endpointAddr{}, fmt.Errorf("%s endpoint %q: want host:port or <namespace>/<service>:<port>", name, s)
	}
	return endpointAddr{direct: s}, nil
}

// podTarget is the pod and container port a forward is opened to.
type podTarget struct {
	namespace string
	pod       string
	uid       types.UID
	port      int
}

// serviceTarget resolves a Service to a Running pod behind it and the pod's
// port.
func (t *Target) serviceTarget(ctx context.Context, a serviceAddr) (podTarget, error) {
	svc, err := t.cs.CoreV1().Services(a.namespace).Get(ctx, a.service, metav1.GetOptions{})
	if err != nil {
		return podTarget{}, status.Errorf(codes.Unavailable, "service %s/%s: %v", a.namespace, a.service, err)
	}
	if len(svc.Spec.Selector) == 0 {
		return podTarget{}, status.Errorf(codes.FailedPrecondition, "service %s/%s selects no pods", a.namespace, a.service)
	}
	pods, err := t.cs.CoreV1().Pods(a.namespace).List(ctx, metav1.ListOptions{
		LabelSelector: labels.SelectorFromSet(svc.Spec.Selector).String(),
	})
	if err != nil {
		return podTarget{}, status.Errorf(codes.Unavailable, "pods of service %s/%s: %v", a.namespace, a.service, err)
	}
	pod := runningPod(pods.Items)
	if pod == nil {
		return podTarget{}, status.Errorf(codes.Unavailable, "service %s/%s has no Running pod", a.namespace, a.service)
	}
	port, err := podPort(svc, pod, a.port)
	if err != nil {
		return podTarget{}, err
	}
	return podTarget{namespace: a.namespace, pod: pod.Name, uid: pod.UID, port: port}, nil
}

// namedPod is the Running pod called name in ns, listed rather than got, so
// the same rights that find a Service's pods find it.
func (t *Target) namedPod(ctx context.Context, ns, name string) (*corev1.Pod, error) {
	pods, err := t.cs.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{
		FieldSelector: fields.OneTermEqualSelector("metadata.name", name).String(),
	})
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "pod %s/%s: %v", ns, name, err)
	}
	// A fake clientset ignores field selectors, and filtering again costs nothing.
	items := slices.DeleteFunc(pods.Items, func(p corev1.Pod) bool { return p.Name != name })
	return runningPod(items), nil
}

// liveForward is the forward cached under key, if its pod is still the one it
// was opened to and still Running; otherwise a new one to what resolve names.
// A TCP client cannot tell a dead forward from a live one by dialing it (the
// local listener accepts either way), so the pod is checked instead.
func (t *Target) liveForward(
	ctx context.Context,
	key string,
	resolve func(context.Context) (podTarget, error),
) (string, error) {
	t.mu.Lock()
	f, ok := t.forwards[key]
	t.mu.Unlock()
	if ok {
		if f.namespace == "" {
			return f.addr, nil
		}
		p, err := t.namedPod(ctx, f.namespace, f.pod)
		if err == nil && p != nil && p.UID == f.uid {
			return f.addr, nil
		}
		t.dropForward(key)
	}
	pt, err := resolve(ctx)
	if err != nil {
		return "", err
	}
	addr, stop, err := t.openForward(ctx, pt.namespace, pt.pod, pt.port)
	if err != nil {
		return "", err
	}
	return t.keepForward(key, &openForward{namespace: pt.namespace, pod: pt.pod, uid: pt.uid, addr: addr, stop: stop})
}

// dialForwarded connects through the forward liveForward gives for key. A
// forward can end while its pod lives on: client-go's forwarder stops for good
// after one failed connection (a broker not listening yet), and its local
// port then refuses. So a refused dial replaces the forward once.
func (t *Target) dialForwarded(
	ctx context.Context,
	key string,
	resolve func(context.Context) (podTarget, error),
) (net.Conn, error) {
	for retried := false; ; retried = true {
		addr, err := t.liveForward(ctx, key, resolve)
		if err != nil {
			return nil, err
		}
		conn, err := dialTCP(ctx, addr)
		if err == nil || retried || ctx.Err() != nil {
			return conn, err
		}
		t.dropForward(key)
	}
}

// podPort resolves a Service's port (by number or name) to the pod's.
func podPort(svc *corev1.Service, pod *corev1.Pod, port string) (int, error) {
	for _, sp := range svc.Spec.Ports {
		if sp.Name != port && strconv.Itoa(int(sp.Port)) != port {
			continue
		}
		if sp.TargetPort.Type == intstr.Int {
			if sp.TargetPort.IntVal == 0 {
				return int(sp.Port), nil
			}
			return int(sp.TargetPort.IntVal), nil
		}
		for _, c := range pod.Spec.Containers {
			for _, cp := range c.Ports {
				if cp.Name == sp.TargetPort.StrVal {
					return int(cp.ContainerPort), nil
				}
			}
		}
	}
	return 0, status.Errorf(codes.FailedPrecondition, "service %s/%s: no port %s", svc.Namespace, svc.Name, port)
}

// dialTimeout bounds one TCP connect and TLS handshake to a broker or server.
const dialTimeout = 10 * time.Second

// clientSettings are how a Kafka or Redis client authenticates: TLS, and a
// user name and password (Redis AUTH, Kafka SASL).
type clientSettings struct {
	tls      *tls.Config // nil: plaintext
	username string
	password string
}

// settingKeys are the endpoints keys an endpoint called name may carry beside
// its address, as name + "." + key.
var settingKeys = []string{"tls", "tls_server_name", "tls_ca", "tls_insecure_skip_verify", "username", "password"}

// parseSettings reads name's settings from the endpoints map. A key under
// name's prefix that it does not know is an error, so a misspelled setting
// is not silently a plaintext, unauthenticated client.
func parseSettings(eps map[string]string, name string, extra ...string) (clientSettings, error) {
	known := append(slices.Clone(settingKeys), extra...)
	var s clientSettings
	get := func(k string) string { return strings.TrimSpace(eps[name+"."+k]) }
	for k := range eps {
		if rest, ok := strings.CutPrefix(k, name+"."); ok && !slices.Contains(known, rest) {
			return s, fmt.Errorf("endpoints key %q: unknown; %s takes %s", k, name, strings.Join(known, ", "))
		}
	}
	on, err := boolSetting(name, "tls", get("tls"))
	if err != nil {
		return s, err
	}
	insecure, err := boolSetting(name, "tls_insecure_skip_verify", get("tls_insecure_skip_verify"))
	if err != nil {
		return s, err
	}
	serverName, ca := get("tls_server_name"), get("tls_ca")
	if on || insecure || serverName != "" || ca != "" {
		cfg := &tls.Config{
			MinVersion:         tls.VersionTLS12,
			ServerName:         serverName,
			InsecureSkipVerify: insecure,
		} //nolint:gosec // opt-in, for stand-ins with self-signed certificates
		if ca != "" {
			pool, cerr := caPool(ca)
			if cerr != nil {
				return s, fmt.Errorf("%s.tls_ca: %w", name, cerr)
			}
			cfg.RootCAs = pool
		}
		s.tls = cfg
	}
	s.username, s.password = get("username"), eps[name+".password"]
	if s.password != "" && s.username == "" && name == "kafka" {
		return s, fmt.Errorf("%s.password is set but %s.username is not", name, name)
	}
	return s, nil
}

func boolSetting(name, key, v string) (bool, error) {
	if v == "" {
		return false, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("%s.%s %q: want true or false", name, key, v)
	}
	return b, nil
}

// caPool reads a PEM bundle given inline or as a path.
func caPool(v string) (*x509.CertPool, error) {
	pem := []byte(v)
	if !strings.HasPrefix(v, "-----BEGIN") {
		b, err := os.ReadFile(v) //nolint:gosec // a CA file the environment names
		if err != nil {
			return nil, err
		}
		pem = b
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("no PEM certificate in %.40q", v)
	}
	return pool, nil
}

// wrapTLS starts TLS on conn when the settings ask for it. The name verified
// is the configured tls_server_name, else serverName: the host the client
// meant to reach, never the 127.0.0.1 of a port-forward.
func (s clientSettings) wrapTLS(ctx context.Context, conn net.Conn, serverName string) (net.Conn, error) {
	if s.tls == nil {
		return conn, nil
	}
	cfg := s.tls.Clone()
	if cfg.ServerName == "" {
		cfg.ServerName = serverName
	}
	tc := tls.Client(conn, cfg)
	hctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	if err := tc.HandshakeContext(hctx); err != nil {
		_ = conn.Close() //nolint:errcheck // the handshake's error is the one to report
		return nil, fmt.Errorf("tls handshake with %s: %w", cfg.ServerName, err)
	}
	return tc, nil
}

// dialTCP connects to addr within dialTimeout.
func dialTCP(ctx context.Context, addr string) (net.Conn, error) {
	d := net.Dialer{Timeout: dialTimeout}
	return d.DialContext(ctx, "tcp", addr)
}

// hostOf is addr's host, or addr when it has no port.
func hostOf(addr string) string {
	if h, _, err := net.SplitHostPort(addr); err == nil {
		return h
	}
	return addr
}
