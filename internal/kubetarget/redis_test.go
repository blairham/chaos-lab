// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kubetarget

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"reflect"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"google.golang.org/grpc/codes"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// portForwarder is a fakeForwarder that also records the remote ports.
type portForwarder struct {
	ports []int
	fakeForwarder
}

func (f *portForwarder) forward(ctx context.Context, ns, pod string, port int) (string, func(), error) {
	f.mu.Lock()
	f.ports = append(f.ports, port)
	f.mu.Unlock()
	return f.fakeForwarder.forward(ctx, ns, pod, port)
}

// brokerFake is a fake Target over endpoints, with a short brokerCheck so a
// server that never answers fails fast.
func brokerFake(t *testing.T, eps map[string]string, objs ...runtime.Object) *Target {
	t.Helper()
	e := env(map[string]*chaos.ComponentRef{"api": apiRef()})
	e.Endpoints = eps
	tg, _ := newFake(e, objs...)
	tg.brokerCheck = 2 * time.Second
	t.Cleanup(tg.Close)
	return tg
}

// testTLS is a fresh self-signed certificate for 127.0.0.1, as a server
// config, and its PEM, which is the CA a client must trust.
func testTLS(t *testing.T) (*tls.Config, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, DNSNames: []string{"kafka-0.kafka.data.svc"},
		IsCA: true, BasicConstraintsValid: true,
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert := tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	return &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}, string(ca)
}

func caps(t *testing.T, tg *Target) []string {
	t.Helper()
	ti, err := tg.Info(t.Context(), &chaos.Empty{})
	if err != nil {
		t.Fatal(err)
	}
	return chaos.TargetCapabilityNames(ti)
}

func TestRedisPrimitives(t *testing.T) {
	m := miniredis.RunT(t)
	m.RequireAuth("s3cret")
	tg := brokerFake(t, map[string]string{"redis": m.Addr(), "redis.password": "s3cret"})
	tg.detectBrokers(t.Context())
	if !contains(caps(t, tg), chaos.CapRedis) {
		t.Fatalf("redis not advertised: %v", tg.redisErr)
	}
	ctx := t.Context()
	if _, err := tg.RedisSet(ctx, &chaos.RedisKV{Key: "cfg:a", Value: "1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := tg.RedisSAdd(ctx, &chaos.RedisKV{Key: "cfg:set", Value: "x"}); err != nil {
		t.Fatal(err)
	}
	if v, _ := m.Get("cfg:a"); v != "1" {
		t.Errorf("cfg:a = %q on the server", v)
	}
	if got, _ := m.Members("cfg:set"); !reflect.DeepEqual(got, []string{"x"}) {
		t.Errorf("cfg:set = %v on the server", got)
	}
	m.Set("other", "y")
	got, err := tg.RedisScan(ctx, &chaos.RedisPattern{Pattern: "cfg:*"})
	if err != nil || !reflect.DeepEqual(got.GetKeys(), []string{"cfg:a", "cfg:set"}) {
		t.Errorf("scan cfg:* = %v, %v", got.GetKeys(), err)
	}
	// SET on a set is the server refusing, not the server being away.
	if _, err := tg.RedisSAdd(ctx, &chaos.RedisKV{Key: "cfg:a", Value: "x"}); code(err) != codes.FailedPrecondition {
		t.Errorf("SADD on a string: %v, want FailedPrecondition", err)
	}
}

// redis is advertised exactly when the server answered PING, whatever the
// environment claims.
func TestRedisAdvertisedOnlyWhenItAnswers(t *testing.T) {
	m := miniredis.RunT(t)
	m.RequireAuth("s3cret")
	for name, eps := range map[string]map[string]string{
		"no endpoint":    {},
		"wrong password": {"redis": m.Addr(), "redis.password": "nope"},
		"nothing there":  {"redis": "127.0.0.1:1"},
		"misspelled key": {"redis": m.Addr(), "redis.pasword": "s3cret"},
	} {
		t.Run(name, func(t *testing.T) {
			tg := brokerFake(t, eps)
			tg.env.CapabilityNames = append(tg.env.CapabilityNames, chaos.CapRedis)
			tg.detectBrokers(t.Context())
			if contains(caps(t, tg), chaos.CapRedis) {
				t.Fatal("redis advertised")
			}
			_, err := tg.RedisSet(t.Context(), &chaos.RedisKV{Key: "k", Value: "v"})
			if code(err) != codes.FailedPrecondition {
				t.Errorf("RedisSet: %v, want FailedPrecondition with the reason", err)
			}
		})
	}
}

func TestRedisTLS(t *testing.T) {
	cfg, ca := testTLS(t)
	m, err := miniredis.RunTLS(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	_, otherCA := testTLS(t)
	for name, tc := range map[string]struct {
		eps  map[string]string
		want bool
	}{
		"trusted CA":     {map[string]string{"redis.tls_ca": ca}, true},
		"tls, system CA": {map[string]string{"redis.tls": "true"}, false},
		"other CA":       {map[string]string{"redis.tls_ca": otherCA}, false},
		"wrong name":     {map[string]string{"redis.tls_ca": ca, "redis.tls_server_name": "redis.example"}, false},
		"skip verify":    {map[string]string{"redis.tls_insecure_skip_verify": "true"}, true},
		"plaintext":      {map[string]string{}, false},
	} {
		t.Run(name, func(t *testing.T) {
			tc.eps["redis"] = m.Addr()
			tg := brokerFake(t, tc.eps)
			tg.brokerCheck = time.Second
			tg.detectBrokers(t.Context())
			if got := tg.redis != nil; got != tc.want {
				t.Fatalf("connected = %v (%v), want %v", got, tg.redisErr, tc.want)
			}
		})
	}
}

func redisService() *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "redis", Namespace: "data"},
		Spec: corev1.ServiceSpec{
			Selector: map[string]string{"app": "redis"},
			Ports:    []corev1.ServicePort{{Name: "redis", Port: 6379, TargetPort: intstr.FromInt32(6380)}},
		},
	}
}

func redisPod(name string, uid types.UID) *corev1.Pod {
	p := pod(name, "data", map[string]string{"app": "redis"}, corev1.PodRunning, "redis")
	p.UID = uid
	return p
}

// An in-cluster endpoint is reached through a forward to a pod behind the
// Service, on the pod's port.
func TestRedisInCluster(t *testing.T) {
	m := miniredis.RunT(t)
	tg := brokerFake(t, map[string]string{"redis": "data/redis:redis"}, redisService(), redisPod("redis-0", "u0"))
	fw := &portForwarder{fakeForwarder: fakeForwarder{addr: m.Addr()}}
	tg.forward = fw.forward
	tg.detectBrokers(t.Context())
	if tg.redis == nil {
		t.Fatal(tg.redisErr)
	}
	if _, err := tg.RedisSet(t.Context(), &chaos.RedisKV{Key: "k", Value: "v"}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(fw.calls, []string{"redis-0"}) || !reflect.DeepEqual(fw.ports, []int{6380}) {
		t.Errorf("forwards %v on ports %v; want one to redis-0:6380", fw.calls, fw.ports)
	}
}

// A cached forward is used while its pod is the same pod, and replaced once
// the pod is gone or replaced under the same name: dialing a dead forward
// succeeds locally, so only the pod can say.
func TestLiveForwardFollowsThePod(t *testing.T) {
	tg := brokerFake(t, nil, redisService(), redisPod("redis-0", "u0"))
	fw := &portForwarder{fakeForwarder: fakeForwarder{addr: "127.0.0.1:1"}}
	tg.forward = fw.forward
	resolve := func() {
		t.Helper()
		if _, err := tg.liveForward(t.Context(), redisForward, func(ctx context.Context) (podTarget, error) {
			return tg.serviceTarget(ctx, serviceAddr{namespace: "data", service: "redis", port: "6379"})
		}); err != nil {
			t.Fatal(err)
		}
	}
	resolve()
	resolve()
	if len(fw.calls) != 1 {
		t.Fatalf("forwards %v; want one, reused", fw.calls)
	}
	pods := tg.cs.CoreV1().Pods("data")
	if err := pods.Delete(t.Context(), "redis-0", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := pods.Create(t.Context(), redisPod("redis-0", "u1"), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	resolve()
	if len(fw.calls) != 2 {
		t.Fatalf("forwards %v; want a new one to the replaced pod", fw.calls)
	}
}

// flakyForwarder's first forward is already dead, as client-go's is after a
// failed connection; later ones go to addr.
type flakyForwarder struct {
	fakeForwarder
}

func (f *flakyForwarder) forward(ctx context.Context, ns, pod string, port int) (string, func(), error) {
	f.mu.Lock()
	f.dead = map[string]bool{pod: len(f.calls) == 0}
	f.mu.Unlock()
	return f.fakeForwarder.forward(ctx, ns, pod, port)
}

// A forward that died while its pod lives is replaced on the next dial.
func TestDeadForwardIsReplacedOnDial(t *testing.T) {
	m := miniredis.RunT(t)
	tg := brokerFake(t, map[string]string{"redis": "data/redis:6379"}, redisService(), redisPod("redis-0", "u0"))
	fw := &flakyForwarder{fakeForwarder{addr: m.Addr()}}
	tg.forward = fw.forward
	tg.detectBrokers(t.Context())
	if tg.redis == nil {
		t.Fatalf("redis never answered through a replaced forward: %v", tg.redisErr)
	}
	if len(fw.calls) != 2 {
		t.Errorf("forwards %v; want the dead one, then one more", fw.calls)
	}
}

func TestParseSettings(t *testing.T) {
	s, err := parseSettings(
		map[string]string{"redis": "x:1", "redis.tls_server_name": "r.example", "redis.password": "p"},
		"redis",
	)
	if err != nil || s.tls == nil || s.tls.ServerName != "r.example" || s.password != "p" {
		t.Errorf("tls_server_name alone: %+v, %v; want TLS on, checked against r.example", s, err)
	}
	if s, err := parseSettings(map[string]string{"redis": "x:1"}, "redis"); err != nil || s.tls != nil {
		t.Errorf("no settings: %+v, %v; want plaintext", s, err)
	}
	for _, bad := range []map[string]string{
		{"redis.tls": "yes please"},
		{"redis.tsl": "true"},
		{"redis.tls_ca": "/no/such/ca.pem"},
		{"redis.tls_ca": "-----BEGIN nothing"},
	} {
		if _, err := parseSettings(bad, "redis"); err == nil {
			t.Errorf("%v: no error", bad)
		}
	}
}
