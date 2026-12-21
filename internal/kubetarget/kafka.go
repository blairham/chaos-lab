// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kubetarget

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/sasl/plain"
	"github.com/twmb/franz-go/pkg/sasl/scram"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// The Kafka primitives (capability kafka-admin) talk to the brokers at the
// descriptor's "kafka" endpoint: comma-separated bootstrap servers, each
// host:port (Amazon MSK's, or a stand-in at the same names) or, all of them,
// <namespace>/<service>:<port>, reached by port-forward. Beside it:
//
//	kafka.tls                       "true": dial TLS (MSK's TLS and SASL/SCRAM listeners)
//	kafka.tls_server_name           the name every broker's certificate is checked against;
//	                                default the name the broker advertises
//	kafka.tls_ca                    a PEM bundle, inline or a path; default the system roots
//	kafka.tls_insecure_skip_verify  "true": do not check certificates (a self-signed stand-in)
//	kafka.username, kafka.password  SASL credentials
//	kafka.sasl_mechanism            SCRAM-SHA-512 (the default, MSK's), SCRAM-SHA-256, PLAIN, or
//	                                MSK's IAM: AWS_MSK_IAM or OAUTHBEARER, with kafka.aws_* (kafkaiam.go)
//	kafka.broker_map                advertised name=<namespace>/<service>[:<port>],... (brokermap.go)
//
// Any tls_* key turns TLS on, and so does an IAM mechanism.
//
// A Kafka client dials the bootstrap server only to learn the brokers, then
// dials each broker at the address it advertises. Inside a cluster that is a
// name like kafka-0.kafka-headless.<ns>.svc.cluster.local, which does not
// resolve on the machine running chaos-lab. So with an in-cluster bootstrap,
// every address a broker advertises is resolved through the API server and
// reached through a port-forward of its own:
//
//   - a pod IP: the Running pod in the bootstrap's namespace with that IP;
//   - <pod>.<service>.<ns>.svc[.cluster.local] (a StatefulSet's pods): the pod;
//   - <service>.<ns>[.svc[.cluster.local]] or <service>: a Running pod of the Service;
//   - <pod>.<service>: the pod, in the bootstrap's namespace.
//
// TLS still checks the advertised name, not 127.0.0.1. A broker that
// advertises anything else (localhost, an external name) cannot be reached
// this way, unless kafka.broker_map names the Service that answers for it
// (brokermap.go); the endpoint then never answers and kafka-admin is not
// offered, with the address in the reason. With a direct bootstrap the
// advertised names are dialed as they are, as any client in the same network
// would, again except those kafka.broker_map names.

// kafkaForward prefixes a broker's port-forward key in Target.forwards; the
// advertised address follows it.
const kafkaForward = "\x00kafka\x00"

// kafkaProduceTimeout bounds one produce or admin call: franz-go retries a
// broker it cannot reach for much longer.
const kafkaProduceTimeout = 15 * time.Second

// defaultConsumeTimeout is ConsumeKafkaSince's timeout when the request sets
// none.
const defaultConsumeTimeout = 8 * time.Second

// kafkaClient is the Target's Kafka connection.
type kafkaClient struct {
	dialErr error
	cl      *kgo.Client
	brokers brokerMap
	ns      string
	opts    []kgo.Opt
	seeds   []string
	dialMu  sync.Mutex
	direct  bool
}

func (kc *kafkaClient) dialFailed(host string, err error) {
	kc.dialMu.Lock()
	defer kc.dialMu.Unlock()
	kc.dialErr = fmt.Errorf("dial %s: %w", host, err)
}

func (kc *kafkaClient) lastDialErr() error {
	kc.dialMu.Lock()
	defer kc.dialMu.Unlock()
	return kc.dialErr
}

// kafkaSource builds the Kafka client and checks that every broker the
// cluster advertises answers within brokerCheck. It is nil, with the reason,
// when there is no endpoint or a broker does not answer, and then
// kafka-admin is not advertised.
func (t *Target) kafkaSource(ctx context.Context) (*kafkaClient, error) {
	eps := t.env.GetEndpoints()
	ep := eps[chaos.EndpointKafka]
	if ep == "" {
		return nil, errNoEndpoint(chaos.EndpointKafka)
	}
	set, err := parseSettings(eps, chaos.EndpointKafka, kafkaKeys...)
	if err != nil {
		return nil, err
	}
	brokers, err := parseBrokerMap(eps[chaos.EndpointKafka+"."+brokerMapKey])
	if err != nil {
		return nil, err
	}
	mech, err := saslMechanism(ctx, &set, eps)
	if err != nil {
		return nil, err
	}
	kc, err := t.kafkaSeeds(ctx, ep)
	if err != nil {
		return nil, err
	}
	kc.brokers = brokers
	kc.opts = append([]kgo.Opt{
		kgo.SeedBrokers(kc.seeds...),
		kgo.Dialer(func(ctx context.Context, _, host string) (net.Conn, error) { return kc.dial(ctx, t, set, host) }),
	}, mech...)
	if kc.cl, err = kgo.NewClient(kc.opts...); err != nil {
		return nil, fmt.Errorf("kafka client: %w", err)
	}
	if werr := kc.waitReady(ctx, t.brokerCheck); werr != nil {
		kc.cl.Close()
		return nil, fmt.Errorf("kafka at %s is not usable (waited up to %s for every broker): %w", ep, t.brokerCheck, werr)
	}
	return kc, nil
}

// kafkaSeeds parses the endpoint's bootstrap servers: all host:port, or all
// in the cluster.
func (t *Target) kafkaSeeds(ctx context.Context, ep string) (*kafkaClient, error) {
	kc := &kafkaClient{}
	for i, s := range strings.Split(ep, ",") {
		a, err := parseEndpointAddr(chaos.EndpointKafka, s)
		if err != nil {
			return nil, err
		}
		if i == 0 {
			kc.direct = a.svc == nil
		} else if kc.direct != (a.svc == nil) {
			return nil, fmt.Errorf("kafka endpoint %q: mixes host:port and in-cluster servers", ep)
		}
		if kc.direct {
			kc.seeds = append(kc.seeds, a.direct)
			continue
		}
		if kc.ns == "" {
			kc.ns = a.svc.namespace
		}
		seed, err := t.serviceSeed(ctx, *a.svc)
		if err != nil {
			return nil, err
		}
		kc.seeds = append(kc.seeds, seed)
	}
	return kc, nil
}

// dial connects to a broker: as it is, or through the cluster, then TLS.
func (kc *kafkaClient) dial(ctx context.Context, t *Target, set clientSettings, host string) (net.Conn, error) {
	var conn net.Conn
	var err error
	if a, mapped := kc.brokers.route(host); mapped {
		conn, err = t.dialForwarded(ctx, kafkaForward+host, func(ctx context.Context) (podTarget, error) {
			return t.mappedTarget(ctx, host, a)
		})
	} else if kc.direct {
		conn, err = dialTCP(ctx, host)
	} else {
		conn, err = t.dialBroker(ctx, kc.ns, host)
	}
	if err == nil {
		conn, err = set.wrapTLS(ctx, conn, hostOf(host))
	}
	if err != nil && ctx.Err() == nil {
		kc.dialFailed(host, err)
	}
	return conn, err
}

// waitReady waits up to limit for every broker to answer, and says why not.
func (kc *kafkaClient) waitReady(ctx context.Context, limit time.Duration) error {
	var last error
	perr := wait.PollUntilContextTimeout(ctx, time.Second, limit, true, func(ctx context.Context) (bool, error) {
		err := kc.allBrokersAnswer(ctx)
		if err != nil && ctx.Err() == nil {
			last = err // the poll's own deadline is not the reason
		}
		// Refused credentials do not get better with waiting.
		if errors.Is(err, kerr.SaslAuthenticationFailed) {
			return false, err
		}
		return err == nil, nil
	})
	if perr == nil {
		return nil
	}
	if last == nil {
		last = perr
	}
	if derr := kc.lastDialErr(); derr != nil && !strings.Contains(last.Error(), errors.Unwrap(derr).Error()) {
		last = fmt.Errorf("%w (last failed dial: %w)", last, derr)
	}
	return last
}

// allBrokersAnswer asks every broker the metadata names for its API
// versions, so a broker whose advertised address cannot be reached is found
// when the Target starts, not mid-scenario.
func (kc *kafkaClient) allBrokersAnswer(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, dialTimeout+5*time.Second)
	defer cancel()
	vs, err := kadm.NewClient(kc.cl).ApiVersions(ctx)
	if err != nil {
		return err
	}
	if len(vs) == 0 {
		return errors.New("the metadata names no brokers")
	}
	var errs []error
	vs.Each(func(v kadm.BrokerApiVersions) {
		if v.Err != nil {
			errs = append(errs, fmt.Errorf("broker %d: %w", v.NodeID, v.Err))
		}
	})
	return errors.Join(errs...)
}

// saslMechanism is the SASL option the settings ask for: none without a
// user, unless the mechanism is one of MSK's IAM ones (kafkaiam.go), which
// also turns TLS on.
func saslMechanism(ctx context.Context, set *clientSettings, eps map[string]string) ([]kgo.Opt, error) {
	mechanism := strings.ToUpper(strings.TrimSpace(eps[chaos.EndpointKafka+".sasl_mechanism"]))
	if iamMechanism(mechanism) {
		return kafkaIAM(ctx, set, mechanism, eps)
	}
	if set.username == "" {
		if mechanism != "" {
			return nil, errors.New("kafka.sasl_mechanism is set but kafka.username is not")
		}
		return []kgo.Opt{}, nil
	}
	sc := scram.Auth{User: set.username, Pass: set.password}
	switch mechanism {
	case "", "SCRAM-SHA-512":
		return []kgo.Opt{kgo.SASL(sc.AsSha512Mechanism())}, nil
	case "SCRAM-SHA-256":
		return []kgo.Opt{kgo.SASL(sc.AsSha256Mechanism())}, nil
	case "PLAIN":
		return []kgo.Opt{kgo.SASL(plain.Auth{User: set.username, Pass: set.password}.AsMechanism())}, nil
	default:
		return nil, fmt.Errorf(
			"kafka.sasl_mechanism %q: want SCRAM-SHA-512, SCRAM-SHA-256, PLAIN, AWS_MSK_IAM or OAUTHBEARER",
			mechanism,
		)
	}
}

// serviceSeed is the bootstrap address an in-cluster server is dialed at:
// its Service's DNS name and numeric port, which dialBroker resolves like any
// address a broker advertises.
func (t *Target) serviceSeed(ctx context.Context, a serviceAddr) (string, error) {
	port := a.port
	if _, err := strconv.Atoi(port); err != nil {
		svc, gerr := t.cs.CoreV1().Services(a.namespace).Get(ctx, a.service, metav1.GetOptions{})
		if gerr != nil {
			return "", fmt.Errorf("kafka service %s: %w", a, gerr)
		}
		i := slices.IndexFunc(svc.Spec.Ports, func(p corev1.ServicePort) bool { return p.Name == a.port })
		if i < 0 {
			return "", fmt.Errorf("kafka service %s: no port named %s", a, a.port)
		}
		port = strconv.Itoa(int(svc.Spec.Ports[i].Port))
	}
	return net.JoinHostPort(a.service+"."+a.namespace+".svc", port), nil
}

// dialBroker dials a broker's advertised address through a port-forward to
// the pod it names. ns is where unqualified names and pod IPs are looked up.
func (t *Target) dialBroker(ctx context.Context, ns, hostport string) (net.Conn, error) {
	return t.dialForwarded(ctx, kafkaForward+hostport, func(ctx context.Context) (podTarget, error) {
		return t.brokerTarget(ctx, ns, hostport)
	})
}

// brokerTarget resolves an advertised broker address to a pod and port; the
// package comment above lists the shapes.
func (t *Target) brokerTarget(ctx context.Context, ns, hostport string) (podTarget, error) {
	host, p, err := net.SplitHostPort(hostport)
	port, perr := strconv.Atoi(p)
	if err != nil || perr != nil {
		return podTarget{}, status.Errorf(codes.FailedPrecondition, "broker address %q: not host:port", hostport)
	}
	unreachable := func(why error) error {
		return status.Errorf(codes.Unavailable,
			"broker address %q, as the cluster advertises it, names nothing reachable through the cluster from here "+
				"(want a pod IP or <pod>.<service>.<namespace>.svc; set the broker's advertised listener, "+
				"or give the kafka endpoint as host:port): %v", hostport, why)
	}
	pod := func(ns, name string) (podTarget, error) {
		pd, err := t.namedPod(ctx, ns, name)
		switch {
		case err != nil:
			return podTarget{}, err
		case pd == nil:
			return podTarget{}, unreachable(fmt.Errorf("no Running pod %s/%s", ns, name))
		}
		return podTarget{namespace: ns, pod: pd.Name, uid: pd.UID, port: port}, nil
	}
	service := func(ns, name string) (podTarget, error) {
		return t.serviceTarget(ctx, serviceAddr{namespace: ns, service: name, port: p})
	}
	if net.ParseIP(host) != nil {
		pods, err := t.cs.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{})
		if err != nil {
			return podTarget{}, status.Errorf(codes.Unavailable, "pods in %s: %v", ns, err)
		}
		items := slices.DeleteFunc(pods.Items, func(pd corev1.Pod) bool { return !hasIP(&pd, host) })
		if pd := runningPod(items); pd != nil {
			return podTarget{namespace: ns, pod: pd.Name, uid: pd.UID, port: port}, nil
		}
		return podTarget{}, unreachable(fmt.Errorf("no Running pod in %s has IP %s", ns, host))
	}
	name := strings.TrimSuffix(strings.TrimSuffix(host, "."), ".cluster.local")
	name = strings.TrimSuffix(name, ".svc")
	parts := strings.Split(name, ".")
	switch len(parts) {
	case 1: // <service>, else <pod>, in the bootstrap's namespace
		if pt, err := service(ns, parts[0]); err == nil {
			return pt, nil
		}
		return pod(ns, parts[0])
	case 2: // <service>.<namespace>, else <pod>.<subdomain>
		if pt, err := service(parts[1], parts[0]); err == nil {
			return pt, nil
		}
		return pod(ns, parts[0])
	case 3: // <pod>.<subdomain>.<namespace>
		return pod(parts[2], parts[0])
	default:
		return podTarget{}, unreachable(errors.New("not a cluster DNS name"))
	}
}

func hasIP(p *corev1.Pod, ip string) bool {
	if p.Status.PodIP == ip {
		return true
	}
	return slices.ContainsFunc(p.Status.PodIPs, func(x corev1.PodIP) bool { return x.IP == ip })
}

// kafkaConn is the Kafka connection, or FailedPrecondition saying why there
// is none.
func (t *Target) kafkaConn() (*kafkaClient, error) {
	if t.kafka == nil {
		reason := t.kafkaErr
		if reason == nil {
			reason = errNoEndpoint(chaos.EndpointKafka)
		}
		return nil, status.Errorf(codes.FailedPrecondition, "no kafka: %v", reason)
	}
	return t.kafka, nil
}

// kafkaError maps a Kafka client error to a status: a canceled run stays
// canceled, a broker's refusal (an unknown topic, no authorization) is
// FailedPrecondition, and the rest is the brokers being unreachable.
func kafkaError(ctx context.Context, what string, err error) error {
	if ctx.Err() != nil {
		return status.FromContextError(ctx.Err()).Err()
	}
	var ke *kerr.Error
	if errors.As(err, &ke) {
		return status.Errorf(codes.FailedPrecondition, "%s: %v", what, err)
	}
	return status.Errorf(codes.Unavailable, "%s: %v", what, err)
}

// KafkaBootstrap returns bootstrap servers this host reaches, for a scenario
// that drives its own client. With a direct endpoint they are the endpoint's.
// With an in-cluster one they are local port-forwards, and a client that
// follows the metadata to the brokers' advertised names will not reach them
// from here; this Target's own primitives resolve those names, a scenario's
// client does not. The TLS and SASL settings are not part of the reply.
func (t *Target) KafkaBootstrap(ctx context.Context, _ *chaos.Empty) (*chaos.StringReply, error) {
	kc, err := t.kafkaConn()
	if err != nil {
		return nil, err
	}
	addrs := make([]string, 0, len(kc.seeds))
	for _, s := range kc.seeds {
		a, mapped := kc.brokers.route(s)
		if kc.direct && !mapped {
			addrs = append(addrs, s)
			continue
		}
		addr, err := t.liveForward(ctx, kafkaForward+s, func(ctx context.Context) (podTarget, error) {
			if mapped {
				return t.mappedTarget(ctx, s, a)
			}
			return t.brokerTarget(ctx, kc.ns, s)
		})
		if err != nil {
			return nil, err
		}
		addrs = append(addrs, addr)
	}
	return &chaos.StringReply{Value: strings.Join(addrs, ",")}, nil
}

// ProduceKafka produces one record and returns once the broker acknowledged
// it.
func (t *Target) ProduceKafka(ctx context.Context, req *chaos.KafkaProduceReq) (*chaos.Empty, error) {
	kc, err := t.kafkaConn()
	if err != nil {
		return nil, err
	}
	if req.GetTopic() == "" {
		return nil, status.Error(codes.InvalidArgument, "produce: no topic")
	}
	rec := &kgo.Record{Topic: req.GetTopic(), Key: []byte(req.GetKey()), Value: req.GetValue()}
	for k, v := range req.GetHeaders() {
		rec.Headers = append(rec.Headers, kgo.RecordHeader{Key: k, Value: []byte(v)})
	}
	pctx, cancel := context.WithTimeout(ctx, kafkaProduceTimeout)
	defer cancel()
	if err := kc.cl.ProduceSync(pctx, rec).FirstErr(); err != nil {
		return nil, kafkaError(ctx, fmt.Sprintf("produce to %q", req.GetTopic()), err)
	}
	return &chaos.Empty{}, nil
}

// CreateTopics creates topics; one that already exists is not an error.
func (t *Target) CreateTopics(ctx context.Context, req *chaos.CreateTopicsReq) (*chaos.Empty, error) {
	kc, err := t.kafkaConn()
	if err != nil {
		return nil, err
	}
	if len(req.GetTopics()) == 0 {
		return &chaos.Empty{}, nil
	}
	parts := req.GetPartitions()
	if parts <= 0 {
		parts = 1
	}
	// Checked here, not only in the SDKs: any client reaches this, the wire
	// carries an int32 and Kafka takes an int16, and a wrapped negative value
	// would read as "unset" below.
	if rf := req.GetReplicationFactor(); rf > math.MaxInt16 {
		return nil, status.Errorf(codes.InvalidArgument,
			"replication_factor %d exceeds the Kafka maximum %d", rf, math.MaxInt16)
	}
	rf := int16(req.GetReplicationFactor()) //nolint:gosec // bounded just above
	if rf <= 0 {
		rf = -1 // the broker's default.replication.factor, so topics get the cluster's replication
	}
	cctx, cancel := context.WithTimeout(ctx, kafkaProduceTimeout)
	defer cancel()
	resp, err := kadm.NewClient(kc.cl).CreateTopics(cctx, parts, rf, nil, req.GetTopics()...)
	if err != nil {
		return nil, kafkaError(ctx, "create topics", err)
	}
	for _, r := range resp.Sorted() {
		if r.Err != nil && !errors.Is(r.Err, kerr.TopicAlreadyExists) {
			return nil, status.Errorf(codes.FailedPrecondition, "create topic %q: %v", r.Topic, r.Err)
		}
	}
	return &chaos.Empty{}, nil
}

// DeleteTopics deletes topics; one that does not exist is not an error.
func (t *Target) DeleteTopics(ctx context.Context, req *chaos.DeleteTopicsReq) (*chaos.Empty, error) {
	kc, err := t.kafkaConn()
	if err != nil {
		return nil, err
	}
	if len(req.GetTopics()) == 0 {
		return &chaos.Empty{}, nil
	}
	dctx, cancel := context.WithTimeout(ctx, kafkaProduceTimeout)
	defer cancel()
	resp, err := kadm.NewClient(kc.cl).DeleteTopics(dctx, req.GetTopics()...)
	if err != nil {
		return nil, kafkaError(ctx, "delete topics", err)
	}
	for _, r := range resp.Sorted() {
		if r.Err != nil && !errors.Is(r.Err, kerr.UnknownTopicOrPartition) {
			return nil, status.Errorf(codes.FailedPrecondition, "delete topic %q: %v", r.Topic, r.Err)
		}
	}
	return &chaos.Empty{}, nil
}

// ConsumeKafkaSince reports whether a record timestamped at or after since,
// whose value contains substr, arrives on the topic within timeout_ms. It
// reads every partition from since's offsets with no consumer group, so it
// commits nothing and leaves no group behind on the brokers.
func (t *Target) ConsumeKafkaSince(ctx context.Context, req *chaos.KafkaConsumeReq) (*chaos.BoolReply, error) {
	kc, err := t.kafkaConn()
	if err != nil {
		return nil, err
	}
	if req.GetTopic() == "" {
		return nil, status.Error(codes.InvalidArgument, "consume: no topic")
	}
	since := time.Unix(0, req.GetSinceUnixNanos())
	timeout := time.Duration(req.GetTimeoutMs()) * time.Millisecond
	if timeout <= 0 {
		timeout = defaultConsumeTimeout
	}
	cl, err := kgo.NewClient(append(slices.Clone(kc.opts),
		kgo.ConsumeTopics(req.GetTopic()),
		kgo.ConsumeResetOffset(kgo.NewOffset().AfterMilli(since.UnixMilli())),
	)...)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "kafka consumer: %v", err)
	}
	defer cl.Close()
	substr := []byte(req.GetSubstr())
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for cctx.Err() == nil {
		found := false
		cl.PollFetches(cctx).EachRecord(func(r *kgo.Record) {
			// Kafka timestamps are milliseconds: compare at that grain, or
			// a record produced in since's own millisecond is missed.
			if r.Timestamp.UnixMilli() >= since.UnixMilli() && bytes.Contains(r.Value, substr) {
				found = true
			}
		})
		if found {
			return &chaos.BoolReply{Value: true}, nil
		}
	}
	if ctx.Err() != nil {
		return nil, status.FromContextError(ctx.Err()).Err()
	}
	return &chaos.BoolReply{Value: false}, nil
}
