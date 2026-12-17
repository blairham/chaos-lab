// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Command kafkaroundtrip-scenario is an example scenario plugin: it creates a
// topic of its own on the environment's Kafka, produces a record to it, finds
// that record by consuming, checks a record that was never produced is not
// found, and deletes the topic. It needs kafka-admin, which the kube Target
// offers only when every broker behind the descriptor's "kafka" endpoint
// answered, so it runs against Amazon MSK, a stand-in at the same names, or a
// broker in the cluster alike:
//
//	chaos-lab run -s KafkaRoundTrip \
//	  -attach -context kind-dev -namespace shop -endpoint kafka=shop/kafka:9092
//
// --set replication=3 on a cluster whose brokers require it (MSK's default
// minimum is 2 or 3). TLS and SASL/SCRAM go in the endpoints too:
// kafka.tls=true, kafka.username, kafka.password.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"strconv"
	"time"

	"github.com/blairham/chaos-lab/sdk/go/scenario"
)

type kafkaRoundTrip struct{}

func (kafkaRoundTrip) Name() string { return "KafkaRoundTrip" }

func (kafkaRoundTrip) Description() string {
	return "Create a topic, produce a record, find it by consuming, and delete the topic."
}

func (kafkaRoundTrip) Required() []scenario.Capability {
	return []scenario.Capability{scenario.KafkaAdmin}
}

// Parameters (--set key=value).
const (
	replicationParam = "replication" // the topic's replication factor; default 1
	timeoutParam     = "timeout"     // how long to wait for the record; default 30s
)

func (kafkaRoundTrip) Run(ctx context.Context, t *scenario.Target) scenario.Verdict {
	rf, err := strconv.Atoi(t.ParamOr(replicationParam, "1"))
	if err != nil {
		return t.Fail("--set %s: %v", replicationParam, err)
	}
	timeout, err := time.ParseDuration(t.ParamOr(timeoutParam, "30s"))
	if err != nil {
		return t.Fail("--set %s: %v", timeoutParam, err)
	}
	b := make([]byte, 6)
	_, _ = rand.Read(b) //nolint:errcheck // crypto/rand.Read never fails
	nonce := hex.EncodeToString(b)
	topic := "chaoslab-roundtrip-" + nonce

	t.Step("creating topic %s (replication %d)", topic, rf)
	if cerr := t.CreateTopics(ctx, 1, rf, topic); cerr != nil {
		return t.Fail("create %s: %v", topic, cerr)
	}
	defer func() {
		// The run's context may be over; the topic should still go.
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if derr := t.DeleteTopics(dctx, topic); derr != nil {
			t.Step("deleting %s: %v", topic, derr)
		}
	}()

	since := time.Now()
	value := `{"probe":"` + nonce + `"}`
	if perr := t.ProduceKafka(ctx, topic, nonce, []byte(value), map[string]string{"source": "chaos-lab"}); perr != nil {
		return t.Fail("produce to %s: %v", topic, perr)
	}
	t.Step("produced %s", value)
	found, err := t.ConsumeKafkaSince(ctx, topic, since, nonce, timeout)
	if err != nil {
		return t.Fail("consume %s: %v", topic, err)
	}
	if !found {
		return t.Fail("the record produced to %s was not consumed within %s", topic, timeout)
	}
	t.Step("consumed it back")
	// Evidence the consume filters: a value nobody produced is not found.
	if ghost, err := t.ConsumeKafkaSince(ctx, topic, since, "never-"+nonce, 2*time.Second); err != nil || ghost {
		return t.Fail("a record that was never produced: found %v, %v", ghost, err)
	}
	return t.Pass("produced to and consumed from %s, then deleted it", topic)
}

func main() { scenario.Serve(kafkaRoundTrip{}) }
