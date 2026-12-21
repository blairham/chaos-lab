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

// TestIntegrationKafkaMSKIAM drives an MSK cluster with IAM access control
// (#48): kind-aws's stand-in, or real MSK. It needs one already running, so it
// is skipped unless CHAOS_LAB_IT_MSK_IAM holds the kafka endpoints to use,
// semicolon-separated key=value pairs without the "kafka." prefix and with
// "kafka" for the bootstrap, signing with a key that may create, write and read
// topics named it-iam-*. For a kind-aws services instance:
//
//	kafka=<b-1 name>:9098;broker_map=<b-1 name>=<ns>/msk-<cluster>-b-1,...;
//	tls_ca=<the instance CA's ca.crt path>;aws_access_key_id=...;aws_secret_access_key=...
//
// It runs both mechanisms, then the same key with the wrong secret, which the
// brokers must refuse.
func TestIntegrationKafkaMSKIAM(t *testing.T) {
	spec := os.Getenv("CHAOS_LAB_IT_MSK_IAM")
	if spec == "" {
		t.Skip("CHAOS_LAB_IT_MSK_IAM is not set")
	}
	base := map[string]string{}
	for _, kv := range strings.Split(spec, ";") {
		k, v, _ := strings.Cut(strings.TrimSpace(kv), "=")
		if k == "kafka" {
			base[k] = v
		} else if k != "" {
			base["kafka."+k] = v
		}
	}
	for _, mech := range []string{"AWS_MSK_IAM", "OAUTHBEARER"} {
		t.Run(mech, func(t *testing.T) {
			tg, _ := itEnv(t, nil, boxOnly, noPrometheus)
			eps := map[string]string{"kafka.sasl_mechanism": mech}
			for k, v := range base {
				eps[k] = v
			}
			if mech == "OAUTHBEARER" && eps["kafka.aws_region"] == "" {
				eps["kafka.aws_region"] = "us-east-1"
			}
			itBrokers(t, tg, eps)
			if tg.kafka == nil {
				t.Fatalf("kafka never answered: %v", tg.kafkaErr)
			}
			ctx := t.Context()
			topic := "it-iam-" + strings.ToLower(strings.ReplaceAll(mech, "_", "-"))
			if _, err := tg.CreateTopics(ctx, &chaos.CreateTopicsReq{Topics: []string{topic}, Partitions: 1}); err != nil {
				t.Fatal(err)
			}
			since := time.Now()
			if _, err := tg.ProduceKafka(
				ctx,
				&chaos.KafkaProduceReq{Topic: topic, Value: []byte(`{"id":"` + mech + `"}`)},
			); err != nil {
				t.Fatal(err)
			}
			found, err := tg.ConsumeKafkaSince(ctx, &chaos.KafkaConsumeReq{
				Topic: topic, SinceUnixNanos: since.UnixNano(), Substr: mech, TimeoutMs: 30_000,
			})
			if err != nil || !found.GetValue() {
				t.Fatalf("the produced record was not consumed: %v, %v", found, err)
			}
			if _, err := tg.DeleteTopics(ctx, &chaos.DeleteTopicsReq{Topics: []string{topic}}); err != nil {
				t.Fatal(err)
			}
			// The key is granted it-iam-* only: authorization, not just
			// authentication, reaches the brokers. Writing is the check, as a
			// stand-in may let the topic be made (localiam enforces data APIs).
			denied := "not-granted-" + strings.ToLower(strings.ReplaceAll(mech, "_", "-"))
			_, _ = tg.CreateTopics(ctx, &chaos.CreateTopicsReq{Topics: []string{denied}, Partitions: 1})
			t.Cleanup(func() { _, _ = tg.DeleteTopics(context.Background(), &chaos.DeleteTopicsReq{Topics: []string{denied}}) })
			if _, err := tg.ProduceKafka(ctx, &chaos.KafkaProduceReq{Topic: denied, Value: []byte("x")}); err == nil {
				t.Error("wrote to a topic the key is not granted")
			} else {
				t.Logf("denied as expected: %v", err)
			}
		})
	}
	t.Run("wrong secret", func(t *testing.T) {
		tg, _ := itEnv(t, nil, boxOnly, noPrometheus)
		eps := map[string]string{"kafka.sasl_mechanism": "AWS_MSK_IAM"}
		for k, v := range base {
			eps[k] = v
		}
		eps["kafka.aws_secret_access_key"] = "wrong"
		if tg.env.Endpoints == nil {
			tg.env.Endpoints = map[string]string{}
		}
		for k, v := range eps {
			tg.env.Endpoints[k] = v
		}
		tg.brokerCheck = 20 * time.Second
		tg.detectBrokers(t.Context())
		if tg.kafka != nil {
			t.Fatal("the brokers took a token signed with the wrong secret")
		}
		// Refused for its signature, not for anything before it (a TLS name, a
		// broker that is not up), which would pass this test with no IAM at all.
		if msg := strings.ToLower(fmt.Sprint(tg.kafkaErr)); !strings.Contains(msg, "sasl") &&
			!strings.Contains(msg, "authenticat") {
			t.Fatalf("refused, but not by authentication: %v", tg.kafkaErr)
		}
		t.Logf("refused as expected: %v", tg.kafkaErr)
	})
}

// boxOnly runs only the box pod itEnv waits for: the brokers are elsewhere.
func boxOnly(ctx context.Context, cs kubernetes.Interface, ns string) error {
	_, err := cs.CoreV1().Pods(ns).Create(ctx, boxPod("box", corev1.RestartPolicyAlways), metav1.CreateOptions{})
	return err
}
