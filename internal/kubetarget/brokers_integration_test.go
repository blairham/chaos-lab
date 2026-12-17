// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package kubetarget

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// The Kafka and Redis primitives against a real broker and server in the
// cluster, each reached as a real run reaches one: an in-cluster endpoint,
// port-forwarded.

const (
	itRedisImage    = "redis:7.4-alpine"
	itKafkaImage    = "apache/kafka:3.9.1"
	itRedisPassword = "it-secret"
)

// noPrometheus leaves the usage source out: these tests do not read it.
func noPrometheus(d *chaos.EnvironmentDescriptor) { delete(d.Endpoints, chaos.EndpointPrometheus) }

// itBrokers points tg at eps, as the environment would have named them, and
// connects, giving a broker that is still starting a few minutes.
func itBrokers(t *testing.T, tg *Target, eps map[string]string) {
	t.Helper()
	if tg.env.Endpoints == nil {
		tg.env.Endpoints = map[string]string{}
	}
	for k, v := range eps {
		tg.env.Endpoints[k] = v
	}
	tg.brokerCheck = 3 * time.Minute
	tg.detectBrokers(t.Context())
}

func TestIntegrationRedis(t *testing.T) {
	tg, ns := itEnv(t, nil, func(ctx context.Context, cs kubernetes.Interface, ns string) error {
		lbl := map[string]string{"app": "redis"}
		if _, err := cs.AppsV1().Deployments(ns).Create(ctx, &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "redis"},
			Spec: appsv1.DeploymentSpec{
				Selector: &metav1.LabelSelector{MatchLabels: lbl},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: lbl},
					Spec: corev1.PodSpec{Containers: []corev1.Container{{
						Name: "redis", Image: itRedisImage, Args: []string{"--requirepass", itRedisPassword},
						Ports: []corev1.ContainerPort{{Name: "redis", ContainerPort: 6379}},
					}}},
				},
			},
		}, metav1.CreateOptions{}); err != nil {
			return err
		}
		// The Service's port is named and maps to the container's by name, so
		// both lookups are exercised.
		_, err := cs.CoreV1().Services(ns).Create(ctx, &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: "redis"},
			Spec: corev1.ServiceSpec{Selector: lbl, Ports: []corev1.ServicePort{
				{Name: "client", Port: 16379, TargetPort: intstr.FromString("redis")},
			}},
		}, metav1.CreateOptions{})
		return err
	}, noPrometheus)
	ctx := t.Context()

	itBrokers(t, tg, map[string]string{"redis": ns + "/redis:client", "redis.password": itRedisPassword})
	if tg.redis == nil {
		t.Fatalf("redis never answered: %v", tg.redisErr)
	}
	info, _ := tg.Info(ctx, &chaos.Empty{})
	if !contains(chaos.TargetCapabilityNames(info), chaos.CapRedis) {
		t.Fatalf("redis answered and is not advertised: %v", info.GetCapabilityNames())
	}
	if _, err := tg.RedisSet(ctx, &chaos.RedisKV{Key: "it:a", Value: "1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := tg.RedisSAdd(ctx, &chaos.RedisKV{Key: "it:set", Value: "m"}); err != nil {
		t.Fatal(err)
	}
	got, err := tg.RedisScan(ctx, &chaos.RedisPattern{Pattern: "it:*"})
	if err != nil || !reflect.DeepEqual(got.GetKeys(), []string{"it:a", "it:set"}) {
		t.Fatalf("scan = %v, %v", got.GetKeys(), err)
	}
	// The server's pod is replaced: once the old one is gone, the forward to
	// it is dead, and the next connection goes to the new pod. (While the old
	// pod terminates it still serves, and a pooled connection still reaches it.)
	pods, err := tg.cs.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: "app=redis"})
	if err != nil || len(pods.Items) != 1 {
		t.Fatalf("redis pods: %v, %v", pods, err)
	}
	old := pods.Items[0]
	zero := int64(0)
	if err := tg.cs.CoreV1().Pods(ns).Delete(ctx, old.Name, metav1.DeleteOptions{GracePeriodSeconds: &zero}); err != nil {
		t.Fatal(err)
	}
	err = wait.PollUntilContextTimeout(ctx, time.Second, 2*time.Minute, true, func(ctx context.Context) (bool, error) {
		_, gerr := tg.cs.CoreV1().Pods(ns).Get(ctx, old.Name, metav1.GetOptions{})
		return apierrors.IsNotFound(gerr), nil
	})
	if err != nil {
		t.Fatalf("the old redis pod never went: %v", err)
	}
	var last error
	err = wait.PollUntilContextTimeout(ctx, time.Second, 3*time.Minute, true, func(ctx context.Context) (bool, error) {
		_, last = tg.RedisSet(ctx, &chaos.RedisKV{Key: "it:after", Value: "1"})
		return last == nil, nil
	})
	if err != nil {
		t.Fatalf("redis never came back through a new forward: %v", last)
	}
	// A new server, with no data: what the scenario reads is the server's.
	if got, err := tg.RedisScan(ctx, &chaos.RedisPattern{Pattern: "it:*"}); err != nil ||
		!reflect.DeepEqual(got.GetKeys(), []string{"it:after"}) {
		t.Errorf("after the replacement, scan = %v, %v; want only it:after", got.GetKeys(), err)
	}

	// The wrong password is a server that does not answer: no capability.
	_ = tg.redis.Close() //nolint:errcheck // replaced below
	tg.env.Endpoints["redis.password"] = "wrong"
	tg.brokerCheck = 5 * time.Second
	tg.detectBrokers(ctx)
	if tg.redis != nil {
		t.Fatal("redis answered with the wrong password")
	}
	if info, _ := tg.Info(ctx, &chaos.Empty{}); contains(chaos.TargetCapabilityNames(info), chaos.CapRedis) {
		t.Error("redis advertised with the wrong password")
	}
	t.Logf("with the wrong password: %v", tg.redisErr)
}

// itKafka is a single KRaft broker as a StatefulSet behind a headless
// Service, advertising its pod's DNS name, as a broker in a cluster does. That
// name does not resolve where the test runs, so this is the case the Target's
// broker resolution exists for.
func itKafka(ctx context.Context, cs kubernetes.Interface, ns string) error {
	lbl := map[string]string{"app": "kafka"}
	if _, err := cs.CoreV1().Services(ns).Create(ctx, &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "kafka"},
		Spec: corev1.ServiceSpec{
			ClusterIP: corev1.ClusterIPNone, Selector: lbl, PublishNotReadyAddresses: true,
			Ports: []corev1.ServicePort{{Name: "client", Port: 9092}},
		},
	}, metav1.CreateOptions{}); err != nil {
		return err
	}
	env := map[string]string{
		"CLUSTER_ID":                                     "4L6g3nShT-eMCtK--X86sw",
		"KAFKA_NODE_ID":                                  "1",
		"KAFKA_PROCESS_ROLES":                            "broker,controller",
		"KAFKA_LISTENERS":                                "PLAINTEXT://:9092,CONTROLLER://:9093",
		"KAFKA_ADVERTISED_LISTENERS":                     "PLAINTEXT://kafka-0.kafka." + ns + ".svc.cluster.local:9092",
		"KAFKA_CONTROLLER_LISTENER_NAMES":                "CONTROLLER",
		"KAFKA_LISTENER_SECURITY_PROTOCOL_MAP":           "CONTROLLER:PLAINTEXT,PLAINTEXT:PLAINTEXT",
		"KAFKA_CONTROLLER_QUORUM_VOTERS":                 "1@localhost:9093",
		"KAFKA_OFFSETS_TOPIC_REPLICATION_FACTOR":         "1",
		"KAFKA_TRANSACTION_STATE_LOG_REPLICATION_FACTOR": "1",
		"KAFKA_TRANSACTION_STATE_LOG_MIN_ISR":            "1",
		"KAFKA_GROUP_INITIAL_REBALANCE_DELAY_MS":         "0",
		"KAFKA_HEAP_OPTS":                                "-Xmx512m -Xms256m",
	}
	var vars []corev1.EnvVar
	for k, v := range env {
		vars = append(vars, corev1.EnvVar{Name: k, Value: v})
	}
	no := false
	_, err := cs.AppsV1().StatefulSets(ns).Create(ctx, &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Name: "kafka"},
		Spec: appsv1.StatefulSetSpec{
			ServiceName: "kafka",
			Selector:    &metav1.LabelSelector{MatchLabels: lbl},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: lbl},
				Spec: corev1.PodSpec{
					// Service links would put KAFKA_PORT=tcp://... in the
					// environment, which the image reads as broker config.
					EnableServiceLinks: &no,
					Containers: []corev1.Container{{
						Name: "kafka", Image: itKafkaImage, Env: vars,
						Ports: []corev1.ContainerPort{{Name: "client", ContainerPort: 9092}},
					}},
				},
			},
		},
	}, metav1.CreateOptions{})
	return err
}

func TestIntegrationKafka(t *testing.T) {
	tg, ns := itEnv(t, nil, itKafka, noPrometheus)
	ctx := t.Context()
	itBrokers(t, tg, map[string]string{"kafka": ns + "/kafka:client"})
	if tg.kafka == nil {
		t.Fatalf("kafka never answered: %v", tg.kafkaErr)
	}
	info, _ := tg.Info(ctx, &chaos.Empty{})
	if !contains(chaos.TargetCapabilityNames(info), chaos.CapKafkaAdmin) {
		t.Fatalf("kafka answered and kafka-admin is not advertised: %v", info.GetCapabilityNames())
	}
	// The broker's advertised name was resolved to its pod and forwarded.
	advertised := kafkaForward + "kafka-0.kafka." + ns + ".svc.cluster.local:9092"
	tg.mu.Lock()
	_, ok := tg.forwards[advertised]
	tg.mu.Unlock()
	if !ok {
		t.Errorf("no forward for the advertised broker %q", strings.TrimPrefix(advertised, kafkaForward))
	}

	topic := "it-orders"
	if _, err := tg.CreateTopics(ctx, &chaos.CreateTopicsReq{Topics: []string{topic}, Partitions: 2}); err != nil {
		t.Fatal(err)
	}
	since := time.Now()
	if _, err := tg.ProduceKafka(
		ctx,
		&chaos.KafkaProduceReq{Topic: topic, Key: "k", Value: []byte(`{"id":"it-1"}`)},
	); err != nil {
		t.Fatal(err)
	}
	found, err := tg.ConsumeKafkaSince(ctx, &chaos.KafkaConsumeReq{
		Topic: topic, SinceUnixNanos: since.UnixNano(), Substr: `"it-1"`, TimeoutMs: 30_000,
	})
	if err != nil || !found.GetValue() {
		t.Fatalf("the produced record was not consumed: %v, %v", found, err)
	}
	ghost, err := tg.ConsumeKafkaSince(ctx, &chaos.KafkaConsumeReq{
		Topic: topic, SinceUnixNanos: since.UnixNano(), Substr: `"it-2"`, TimeoutMs: 2_000,
	})
	if err != nil || ghost.GetValue() {
		t.Errorf("a record never produced: %v, %v", ghost, err)
	}
	bs, err := tg.KafkaBootstrap(ctx, &chaos.Empty{})
	if err != nil || !strings.HasPrefix(bs.GetValue(), "127.0.0.1:") {
		t.Errorf("bootstrap = %q, %v; want a local forward", bs.GetValue(), err)
	}
	if _, err := tg.DeleteTopics(ctx, &chaos.DeleteTopicsReq{Topics: []string{topic}}); err != nil {
		t.Fatal(err)
	}
}
