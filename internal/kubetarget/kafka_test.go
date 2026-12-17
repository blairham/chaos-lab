// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kubetarget

import (
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kfake"
	"google.golang.org/grpc/codes"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

func kafkaCluster(t *testing.T, opts ...kfake.Opt) *kfake.Cluster {
	t.Helper()
	c, err := kfake.NewCluster(opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

// kafkaTarget is a fake Target whose Kafka answered, or the test fails.
func kafkaTarget(t *testing.T, eps map[string]string) *Target {
	t.Helper()
	tg := brokerFake(t, eps)
	tg.detectBrokers(t.Context())
	if tg.kafka == nil {
		t.Fatal(tg.kafkaErr)
	}
	return tg
}

func topics(t *testing.T, tg *Target) map[string]bool {
	t.Helper()
	td, err := kadm.NewClient(tg.kafka.cl).ListTopics(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, n := range td.Names() {
		out[n] = true
	}
	return out
}

func TestKafkaPrimitives(t *testing.T) {
	c := kafkaCluster(t, kfake.NumBrokers(3))
	seeds := strings.Join(c.ListenAddrs(), ",")
	tg := kafkaTarget(t, map[string]string{"kafka": seeds})
	if !contains(caps(t, tg), chaos.CapKafkaAdmin) {
		t.Fatal("kafka-admin not advertised")
	}
	ctx := t.Context()
	if _, err := tg.CreateTopics(ctx, &chaos.CreateTopicsReq{Topics: []string{"orders"}, Partitions: 3}); err != nil {
		t.Fatal(err)
	}
	if _, err := tg.CreateTopics(ctx, &chaos.CreateTopicsReq{Topics: []string{"orders"}, Partitions: 3}); err != nil {
		t.Errorf("creating an existing topic: %v", err)
	}
	if !topics(t, tg)["orders"] {
		t.Fatal("orders was not created")
	}
	before := time.Now()
	if _, err := tg.ProduceKafka(ctx, &chaos.KafkaProduceReq{
		Topic: "orders", Key: "k", Value: []byte(`{"id":"o-1"}`), Headers: map[string]string{"h": "v"},
	}); err != nil {
		t.Fatal(err)
	}
	consume := func(since time.Time, substr string, timeout time.Duration) bool {
		t.Helper()
		r, err := tg.ConsumeKafkaSince(ctx, &chaos.KafkaConsumeReq{
			Topic: "orders", SinceUnixNanos: since.UnixNano(), Substr: substr, TimeoutMs: timeout.Milliseconds(),
		})
		if err != nil {
			t.Fatal(err)
		}
		return r.GetValue()
	}
	if !consume(before, `"o-1"`, 10*time.Second) {
		t.Error("the produced record was not found")
	}
	if consume(before, `"o-2"`, 500*time.Millisecond) {
		t.Error("a record that was never produced was found")
	}
	if consume(time.Now().Add(time.Hour), `"o-1"`, 500*time.Millisecond) {
		t.Error("a record older than since was found")
	}
	r, err := tg.KafkaBootstrap(ctx, &chaos.Empty{})
	if err != nil || r.GetValue() != seeds {
		t.Errorf("bootstrap = %q, %v; want %q", r.GetValue(), err, seeds)
	}
	if _, err := tg.DeleteTopics(ctx, &chaos.DeleteTopicsReq{Topics: []string{"orders", "never-was"}}); err != nil {
		t.Fatal(err)
	}
	if topics(t, tg)["orders"] {
		t.Error("orders was not deleted")
	}
	// The broker refusing is not the broker being away.
	if _, err := tg.ProduceKafka(
		ctx,
		&chaos.KafkaProduceReq{Topic: "never-was", Value: []byte("v")},
	); code(
		err,
	) != codes.FailedPrecondition {
		t.Errorf("produce to a topic that is not there: %v, want FailedPrecondition", err)
	}
	if _, err := tg.CreateTopics(
		ctx,
		&chaos.CreateTopicsReq{Topics: []string{"x"}, ReplicationFactor: 1 << 20},
	); code(
		err,
	) != codes.InvalidArgument {
		t.Errorf("replication factor past int16: %v, want InvalidArgument", err)
	}
}

func TestKafkaSASLAndTLS(t *testing.T) {
	cfg, ca := testTLS(t)
	c := kafkaCluster(
		t,
		kfake.EnableSASL(),
		kfake.Superuser("SCRAM-SHA-512", "chaos", "s3cret"),
		kfake.TLS(cfg),
		kfake.SeedTopics(1, "t"),
	)
	seeds := strings.Join(c.ListenAddrs(), ",")
	good := map[string]string{"kafka": seeds, "kafka.tls_ca": ca, "kafka.username": "chaos", "kafka.password": "s3cret"}
	tg := kafkaTarget(t, good)
	if _, err := tg.ProduceKafka(t.Context(), &chaos.KafkaProduceReq{Topic: "t", Value: []byte("v")}); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]map[string]string{
		"wrong password": {"kafka.password": "nope"},
		"wrong scram":    {"kafka.sasl_mechanism": "SCRAM-SHA-256"},
		"no tls":         {"kafka.tls_ca": ""},
		"unknown key":    {"kafka.sasl_mech": "PLAIN"},
	} {
		t.Run(name, func(t *testing.T) {
			eps := map[string]string{}
			for k, v := range good {
				eps[k] = v
			}
			for k, v := range change {
				if v == "" {
					delete(eps, k)
				} else {
					eps[k] = v
				}
			}
			tg := brokerFake(t, eps)
			tg.detectBrokers(t.Context())
			if tg.kafka != nil || contains(caps(t, tg), chaos.CapKafkaAdmin) {
				t.Fatal("kafka-admin advertised")
			}
			if _, err := tg.ProduceKafka(
				t.Context(),
				&chaos.KafkaProduceReq{Topic: "t"},
			); code(
				err,
			) != codes.FailedPrecondition {
				t.Errorf("produce: %v, want FailedPrecondition", err)
			}
		})
	}
}

func kafkaService() *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "kafka", Namespace: "data"},
		Spec: corev1.ServiceSpec{
			Selector: map[string]string{"app": "kafka"},
			Ports:    []corev1.ServicePort{{Name: "client", Port: 9092, TargetPort: intstr.FromInt32(9092)}},
		},
	}
}

func kafkaPod(name, ip string) *corev1.Pod {
	p := pod(name, "data", map[string]string{"app": "kafka"}, corev1.PodRunning, "kafka")
	p.Status.PodIP = ip
	return p
}

// An in-cluster bootstrap is a forward to the Service's pod; the address the
// broker then advertises (kfake's 127.0.0.1, standing in for a pod IP) is
// resolved to its pod and forwarded too. With no pod at that IP, the broker
// cannot be reached, and the reason names the advertised address.
func TestKafkaInClusterFollowsAdvertisedBrokers(t *testing.T) {
	c := kafkaCluster(t, kfake.NumBrokers(1), kfake.SeedTopics(1, "t"))
	_, port, _ := net.SplitHostPort(c.ListenAddrs()[0])
	eps := map[string]string{"kafka": "data/kafka:client"}

	tg := brokerFake(t, eps, kafkaService(), kafkaPod("kafka-0", "127.0.0.1"))
	fw := &portForwarder{fakeForwarder: fakeForwarder{addr: c.ListenAddrs()[0]}}
	tg.forward = fw.forward
	tg.detectBrokers(t.Context())
	if tg.kafka == nil {
		t.Fatal(tg.kafkaErr)
	}
	if _, err := tg.ProduceKafka(t.Context(), &chaos.KafkaProduceReq{Topic: "t", Value: []byte("v")}); err != nil {
		t.Fatal(err)
	}
	// One forward for the bootstrap Service, one for the advertised broker.
	if len(fw.calls) != 2 || strconv.Itoa(fw.ports[1]) != port {
		t.Errorf("forwards %v on %v; want the bootstrap's and the broker's, on its advertised port", fw.calls, fw.ports)
	}
	r, err := tg.KafkaBootstrap(t.Context(), &chaos.Empty{})
	if err != nil || !strings.HasPrefix(r.GetValue(), "127.0.0.1:") {
		t.Errorf("bootstrap = %q, %v; want the local forward", r.GetValue(), err)
	}

	tg = brokerFake(t, eps, kafkaService(), kafkaPod("kafka-0", "10.0.0.9"))
	tg.forward = (&fakeForwarder{addr: c.ListenAddrs()[0]}).forward
	tg.detectBrokers(t.Context())
	if tg.kafka != nil {
		t.Fatal("kafka answered with its advertised broker unreachable")
	}
	if !strings.Contains(tg.kafkaErr.Error(), c.ListenAddrs()[0]) {
		t.Errorf("reason %q does not name the advertised address %s", tg.kafkaErr, c.ListenAddrs()[0])
	}
}

// Every shape a broker inside a cluster advertises resolves to the pod that
// serves it, and anything else is Unavailable, naming the address.
func TestBrokerTarget(t *testing.T) {
	headless := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "kafka-headless", Namespace: "data"},
		Spec:       corev1.ServiceSpec{Selector: map[string]string{"app": "kafka"}},
	}
	tg := brokerFake(t, nil, kafkaService(), headless, kafkaPod("kafka-0", "10.0.0.1"), kafkaPod("kafka-1", "10.0.0.2"))
	for addr, want := range map[string]string{
		"kafka-1.kafka-headless.data.svc.cluster.local:9094": "kafka-1:9094",
		"kafka-1.kafka-headless.data.svc:9094":               "kafka-1:9094",
		"kafka-1.kafka-headless:9094":                        "kafka-1:9094",
		"10.0.0.2:9092":                                      "kafka-1:9092",
		"kafka.data.svc.cluster.local:9092":                  "kafka-0:9092",
		"kafka.data:9092":                                    "kafka-0:9092",
		"kafka:9092":                                         "kafka-0:9092",
	} {
		pt, err := tg.brokerTarget(t.Context(), "data", addr)
		if got := pt.pod + ":" + strconv.Itoa(pt.port); err != nil || got != want || pt.namespace != "data" {
			t.Errorf("%s = %s in %q, %v; want %s", addr, got, pt.namespace, err, want)
		}
	}
	for _, addr := range []string{"localhost:9092", "10.9.9.9:9092", "b-1.msk.example.amazonaws.com:9096", "kafka-7.kafka-headless.data.svc:9092"} {
		if pt, err := tg.brokerTarget(
			t.Context(),
			"data",
			addr,
		); code(err) != codes.Unavailable ||
			!strings.Contains(err.Error(), addr) {
			t.Errorf("%s = %+v, %v; want Unavailable naming it", addr, pt, err)
		}
	}
}

// kafka.broker_map: an AWS-shaped bootstrap name that resolves nowhere, and
// the address the broker advertises (kfake's 127.0.0.1, standing in for a
// broker name only the cluster's DNS rewrites), are both reached through a
// forward to the Service the map names, on its port. Without the map the
// same endpoint never answers.
func TestKafkaBrokerMapReachesAdvertisedNames(t *testing.T) {
	c := kafkaCluster(t, kfake.NumBrokers(1), kfake.SeedTopics(1, "t"))
	const msk = "b-1.orders.abc123.c2.kafka.us-east-1.amazonaws.com:9096"
	eps := map[string]string{
		"kafka":            msk,
		"kafka.broker_map": "B-1.Orders.abc123.c2.kafka.us-east-1.amazonaws.com=data/kafka:client, 127.0.0.1=data/kafka:9092",
	}
	tg := brokerFake(t, eps, kafkaService(), kafkaPod("kafka-0", "10.0.0.1"))
	fw := &portForwarder{fakeForwarder: fakeForwarder{addr: c.ListenAddrs()[0]}}
	tg.forward = fw.forward
	tg.detectBrokers(t.Context())
	if tg.kafka == nil {
		t.Fatal(tg.kafkaErr)
	}
	if _, err := tg.ProduceKafka(t.Context(), &chaos.KafkaProduceReq{Topic: "t", Value: []byte("v")}); err != nil {
		t.Fatal(err)
	}
	// The seed's forward and the advertised broker's, both to the mapped
	// Service's pod on its port.
	if len(fw.calls) != 2 || fw.ports[0] != 9092 || fw.ports[1] != 9092 {
		t.Errorf("forwards %v on %v; want the seed's and the broker's, both on 9092", fw.calls, fw.ports)
	}
	r, err := tg.KafkaBootstrap(t.Context(), &chaos.Empty{})
	if err != nil || r.GetValue() != c.ListenAddrs()[0] {
		t.Errorf("bootstrap = %q, %v; want the seed's local forward %s", r.GetValue(), err, c.ListenAddrs()[0])
	}

	delete(eps, "kafka.broker_map")
	tg = brokerFake(t, eps, kafkaService(), kafkaPod("kafka-0", "10.0.0.1"))
	tg.forward = (&fakeForwarder{addr: c.ListenAddrs()[0]}).forward
	tg.detectBrokers(t.Context())
	if tg.kafka != nil {
		t.Fatal("kafka answered at an unmapped name that resolves nowhere")
	}
}

func TestParseBrokerMap(t *testing.T) {
	m, err := parseBrokerMap(
		"b-1.x.example.com=ns/msk-b-1, b-2.x.example.com:9094=ns/msk-b-2:tls, b-2.x.example.com=ns/other",
	)
	if err != nil {
		t.Fatal(err)
	}
	for addr, want := range map[string]string{
		"b-1.x.example.com:9096":  "ns/msk-b-1:9096", // the advertised port
		"B-1.X.Example.COM.:9094": "ns/msk-b-1:9094", // case and a trailing dot
		"b-2.x.example.com:9094":  "ns/msk-b-2:tls",  // host:port wins
		"b-2.x.example.com:9092":  "ns/other:9092",
	} {
		if a, ok := m.route(addr); !ok || a.String() != want {
			t.Errorf("route(%s) = %s, %v; want %s", addr, a, ok, want)
		}
	}
	if a, ok := m.route("b-3.x.example.com:9096"); ok {
		t.Errorf("an unmapped name routed to %s", a)
	}
	for _, bad := range []string{
		"b-1.x", "b-1.x=", "=ns/svc", "b-1.x=svc", "b-1.x=ns/", "b-1.x=ns/svc:", "b-1.x:abc=ns/svc",
		"b-1.x=ns/a,B-1.X=ns/b", "ns/x=ns/svc",
	} {
		if _, err := parseBrokerMap(bad); err == nil || !strings.Contains(err.Error(), "kafka.broker_map") {
			t.Errorf("parseBrokerMap(%q) = %v; want an error naming the setting", bad, err)
		}
	}
	if m, err := parseBrokerMap(""); err != nil || len(m) != 0 {
		t.Errorf("empty = %v, %v", m, err)
	}
}
