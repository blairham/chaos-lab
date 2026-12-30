// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package kubetarget implements the chaos-lab Target service against plain
// Kubernetes, from an EnvironmentDescriptor alone.
//
// Whoever stood the environment up (kind-compose, a person with kubectl)
// tells the host only where it is: a kube context, a namespace, and for each
// component the label selector of its pods, the workload that owns them and
// the port it serves. Every primitive here is built from that, so the Target
// never needs to know how the environment was made.
package kubetarget

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// BuiltinCaps is what this Target implements on any cluster. An environment's
// own capabilities (EnvironmentDescriptor.capability_names) are added to it.
var BuiltinCaps = []string{
	chaos.CapInfraFault, chaos.CapPodScoped, chaos.CapExec, chaos.CapMetricsScrape,
}

// DetectedCaps are the capabilities New looks for in the environment: Info
// advertises each only when it is really there. A run attached to an
// environment nobody promised anything about waits for that answer.
var DetectedCaps = append([]string{chaos.CapChaosMesh, chaos.CapContainerUsage, chaos.CapKafkaAdmin, chaos.CapRedis},
	meshFaults...)

// answered are the capabilities Info offers only when this Target found what
// they need: an environment's own claim of one is ignored.
var answered = []string{chaos.CapContainerUsage, chaos.CapKafkaAdmin, chaos.CapRedis}

// defaultReadyPath is HttpReady's path when a component names none.
const defaultReadyPath = "/ready"

// crashLoopPoll is how often WaitForCrashLoop reads the component's pods.
const crashLoopPoll = time.Second

// Target is the Kubernetes-backed chaos.TargetServer.
type Target struct {
	chaos.UnimplementedTargetServer
	cs          kubernetes.Interface
	dyn         dynamic.Interface
	forward     forwardFunc
	nodeMetrics nodeMetricsFunc
	usage       usageFunc // nil: no source, container-usage not advertised
	prom        *prometheus
	promMatch   promMatch
	usageWhy    string // why container-usage is not offered
	// usageCheck bounds how long New waits for the environment's own
	// containers to show up in the usage source.
	usageCheck time.Duration
	usagePoll  time.Duration // how often within usageCheck
	// brokerCheck bounds how long New waits for the Kafka and Redis
	// endpoints to answer.
	brokerCheck  time.Duration
	redis        redis.UniversalClient // nil: no redis capability, for redisErr
	redisErr     error
	kafka        *kafkaClient // nil: no kafka-admin capability, for kafkaErr
	kafkaErr     error
	env          *chaos.EnvironmentDescriptor
	restCfg      *rest.Config
	forwards     map[string]*openForward
	exec         execFunc
	killPoll     time.Duration
	chaosTimeout time.Duration
	chaosPoll    time.Duration
	killTimeout  time.Duration
	mu           sync.Mutex
	chaosMesh    bool
	closed       bool
}

// usageCheck is how long New waits for a running container of the
// environment to appear in the usage source: a few scrapes of a Prometheus
// that scrapes every 30s.
const usageCheck = 90 * time.Second

// New builds a Target for env. env.KubeContext is required: the Target never
// falls back to the kubeconfig's current context, which on a laptop is often a
// different cluster than the one the environment is on.
func New(ctx context.Context, env *chaos.EnvironmentDescriptor) (*Target, error) {
	if env == nil {
		return nil, errors.New("kubetarget: no environment descriptor")
	}
	if env.GetKubeContext() == "" {
		return nil, errors.New("kubetarget: the environment names no kube context; refusing to use the current one")
	}
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	if p := env.GetKubeconfig(); p != "" {
		rules.ExplicitPath = p
	}
	cfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		rules, &clientcmd.ConfigOverrides{CurrentContext: env.GetKubeContext()},
	).ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("kubetarget: context %q: %w", env.GetKubeContext(), err)
	}
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("kubetarget: client for %q: %w", env.GetKubeContext(), err)
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("kubetarget: dynamic client for %q: %w", env.GetKubeContext(), err)
	}
	t := newWithClient(env, cs)
	t.restCfg = cfg
	t.forward = t.spdyForward
	t.nodeMetrics = kubeletResourceMetrics(cs)
	t.dyn = dyn
	t.chaosMesh = hasChaosMesh(ctx, cs)
	usage, err := t.usageSource(ctx)
	if err != nil {
		slog.InfoContext(ctx, "container usage is unavailable", "reason", err)
		t.usageWhy = err.Error()
	}
	t.usage = usage
	t.detectBrokers(ctx)
	return t, nil
}

// detectBrokers connects to the environment's Kafka and Redis, side by side,
// and keeps each client that answered. An endpoint that is named and does not
// answer is logged with the reason; one that is not named is not.
func (t *Target) detectBrokers(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Go(func() { t.redis, t.redisErr = t.redisSource(ctx) })
	wg.Go(func() { t.kafka, t.kafkaErr = t.kafkaSource(ctx) })
	wg.Wait()
	for name, err := range map[string]error{chaos.EndpointRedis: t.redisErr, chaos.EndpointKafka: t.kafkaErr} {
		if err != nil && t.env.GetEndpoints()[name] != "" {
			slog.InfoContext(ctx, name+" is unavailable", "reason", err)
		}
	}
}

func newWithClient(env *chaos.EnvironmentDescriptor, cs kubernetes.Interface) *Target {
	return &Target{
		env: env, cs: cs, forwards: map[string]*openForward{},
		killPoll: killPoll, killTimeout: killTimeout,
		chaosPoll: chaosPoll, chaosTimeout: chaosTimeout,
		usageCheck: usageCheck, usagePoll: 2 * time.Second, brokerCheck: brokerCheck,
	}
}

// Close closes the Kafka and Redis clients and stops every port-forward the
// Target opened.
func (t *Target) Close() {
	// Before taking the lock: a client's dialer may be waiting on it.
	if t.redis != nil {
		_ = t.redis.Close() //nolint:errcheck // nothing to do about it
	}
	if t.kafka != nil {
		t.kafka.cl.Close()
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closed = true
	for k, f := range t.forwards {
		f.stop()
		delete(t.forwards, k)
	}
}

// Info reports the Target's capabilities: the built-in ones, chaos-mesh when
// the cluster serves it, container-usage, kafka-admin and redis when their
// source answered, and the environment's.
func (t *Target) Info(context.Context, *chaos.Empty) (*chaos.TargetInfo, error) {
	extra := append([]string(nil), BuiltinCaps...)
	if t.chaosMesh {
		extra = append(extra, chaos.CapChaosMesh)
	}
	if t.usage != nil {
		extra = append(extra, chaos.CapContainerUsage)
	}
	if t.kafka != nil {
		extra = append(extra, chaos.CapKafkaAdmin)
	}
	if t.redis != nil {
		extra = append(extra, chaos.CapRedis)
	}
	for _, c := range t.env.GetCapabilityNames() {
		// Only a source that answered offers it, whatever the environment says.
		if !slices.Contains(answered, c) {
			extra = append(extra, c)
		}
	}
	why := map[string]string{}
	extra = t.faultCaps(extra, why)
	ti := chaos.NewTargetInfo("kube", t.env.GetLabel(), nil, extra)
	if t.usage == nil && t.usageWhy != "" {
		why[chaos.CapContainerUsage] = t.usageWhy
	}
	if t.kafka == nil && t.kafkaErr != nil {
		why[chaos.CapKafkaAdmin] = t.kafkaErr.Error()
	}
	if t.redis == nil && t.redisErr != nil {
		why[chaos.CapRedis] = t.redisErr.Error()
	}
	if len(why) > 0 {
		ti.Unavailable = why
	}
	return ti, nil
}

// component resolves a component name to its ref and namespace. An unknown
// name is InvalidArgument listing the known ones, so a typo in a scenario says
// what it should have been.
func (t *Target) component(name string) (*chaos.ComponentRef, string, error) {
	ref, ok := t.env.GetComponents()[name]
	if !ok || ref == nil {
		known := slices.Sorted(maps.Keys(t.env.GetComponents()))
		return nil, "", status.Errorf(codes.InvalidArgument,
			"unknown component %q; the environment describes: %s", name, strings.Join(known, ", "))
	}
	if len(ref.GetSelector()) == 0 {
		return nil, "", status.Errorf(codes.FailedPrecondition,
			"component %q has no pod selector in the environment descriptor", name)
	}
	ns := ref.GetNamespace()
	if ns == "" {
		ns = t.env.GetNamespace()
	}
	if ns == "" {
		return nil, "", status.Errorf(codes.FailedPrecondition,
			"component %q has no namespace, and the environment names none", name)
	}
	return ref, ns, nil
}

// pods lists a component's pods, sorted by name.
func (t *Target) pods(ctx context.Context, name string) ([]corev1.Pod, *chaos.ComponentRef, string, error) {
	ref, ns, err := t.component(name)
	if err != nil {
		return nil, nil, "", err
	}
	list, err := t.cs.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{
		LabelSelector: labels.SelectorFromSet(ref.GetSelector()).String(),
	})
	if err != nil {
		return nil, nil, "", fmt.Errorf("list pods of %s in %s: %w", name, ns, err)
	}
	pods := list.Items
	sort.Slice(pods, func(i, j int) bool { return pods[i].Name < pods[j].Name })
	return pods, ref, ns, nil
}

// member returns the named pod if it belongs to the component. The check keeps
// a generic primitive from reaching arbitrary pods in the namespace.
func (t *Target) member(ctx context.Context, comp, pod string) (*corev1.Pod, *chaos.ComponentRef, string, error) {
	pods, ref, ns, err := t.pods(ctx, comp)
	if err != nil {
		return nil, nil, "", err
	}
	for i := range pods {
		if pods[i].Name == pod {
			return &pods[i], ref, ns, nil
		}
	}
	return nil, nil, "", status.Errorf(codes.InvalidArgument, "pod %q is not an instance of component %q", pod, comp)
}

// ListPods names a component's pods in any phase: a crash-looping instance is
// still addressable for its logs.
func (t *Target) ListPods(ctx context.Context, req *chaos.Component) (*chaos.PodList, error) {
	pods, _, ns, err := t.pods(ctx, req.GetComponent())
	if err != nil {
		return nil, err
	}
	stuck := t.stuckReasons(ctx, ns, pods)
	names := make([]string, 0, len(pods))
	statuses := make([]*chaos.PodStatus, 0, len(pods))
	for i := range pods {
		p := &pods[i]
		names = append(names, p.Name)
		var restarts int32
		for _, cs := range p.Status.ContainerStatuses {
			restarts += cs.RestartCount
		}
		statuses = append(statuses, &chaos.PodStatus{
			Name: p.Name, Uid: string(p.UID), Restarts: restarts, Ready: podReady(p), Reason: stuck[p.Name],
		})
	}
	return &chaos.PodList{Pods: names, Statuses: statuses}, nil
}

// HardKill deletes every pod of the component with no grace period: the
// SIGKILL shape of an OOM kill or a lost node.
func (t *Target) HardKill(ctx context.Context, req *chaos.Component) (*chaos.Empty, error) {
	comp := req.GetComponent()
	pods, ref, ns, err := t.pods(ctx, comp)
	if err != nil || len(pods) == 0 {
		return &chaos.Empty{}, err
	}
	if t.chaosMesh {
		container, cerr := chooseContainer(&pods[0], comp, ref)
		if cerr != nil {
			return nil, cerr
		}
		return &chaos.Empty{}, t.containerKill(ctx, comp, pods, container, ns)
	}
	// Without Chaos Mesh a hard kill is a grace-0 delete, which is only a kill
	// when a controller replaces the pod. A bare pod (kind-compose on kind)
	// would be removed for good, so refuse before touching any.
	for i := range pods {
		if metav1.GetControllerOf(&pods[i]) == nil {
			return nil, status.Errorf(codes.FailedPrecondition,
				"pod %s of %q has no controller to replace it and the cluster has no Chaos Mesh: "+
					"a hard kill would remove it for good", pods[i].Name, comp)
		}
	}
	for _, p := range pods {
		if err := t.deletePod(ctx, ns, p.Name, false); err != nil {
			return nil, err
		}
	}
	return &chaos.Empty{}, nil
}

// DeletePod deletes one instance: graceful=false is a grace-0 SIGKILL,
// graceful=true the pod's own grace period (SIGTERM and drain).
func (t *Target) DeletePod(ctx context.Context, req *chaos.DeletePodReq) (*chaos.Empty, error) {
	_, _, ns, err := t.member(ctx, req.GetComponent(), req.GetPod())
	if err != nil {
		return nil, err
	}
	if err := t.deletePod(ctx, ns, req.GetPod(), req.GetGraceful()); err != nil {
		return nil, err
	}
	return &chaos.Empty{}, nil
}

func (t *Target) deletePod(ctx context.Context, ns, pod string, graceful bool) error {
	opts := metav1.DeleteOptions{}
	if !graceful {
		zero := int64(0)
		opts.GracePeriodSeconds = &zero
	}
	if err := t.cs.CoreV1().Pods(ns).Delete(ctx, pod, opts); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete pod %s/%s: %w", ns, pod, err)
	}
	return nil
}

// PodReady reports the pod's Ready condition: the platform's verdict on
// whether the instance is in rotation, which differs from the app's own
// readiness endpoint exactly when the probe is misconfigured.
func (t *Target) PodReady(ctx context.Context, req *chaos.PodRef) (*chaos.BoolReply, error) {
	pod, _, _, err := t.member(ctx, req.GetComponent(), req.GetPod())
	if err != nil {
		return nil, err
	}
	return &chaos.BoolReply{Value: podReady(pod)}, nil
}

func podReady(p *corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// GracefulStop scales the component to zero.
func (t *Target) GracefulStop(ctx context.Context, req *chaos.Component) (*chaos.Empty, error) {
	return &chaos.Empty{}, t.scale(ctx, req.GetComponent(), 0)
}

// Scale sets the component's replica count on its workload.
func (t *Target) Scale(ctx context.Context, req *chaos.ScaleReq) (*chaos.Empty, error) {
	if req.GetReplicas() < 0 {
		return nil, status.Errorf(codes.InvalidArgument, "replicas must be >= 0, got %d", req.GetReplicas())
	}
	return &chaos.Empty{}, t.scale(ctx, req.GetComponent(), req.GetReplicas())
}

func (t *Target) scale(ctx context.Context, comp string, replicas int32) error {
	ref, ns, err := t.component(comp)
	if err != nil {
		return err
	}
	name := ref.GetWorkloadName()
	if name == "" {
		return status.Errorf(codes.FailedPrecondition, "component %q names no workload to scale", comp)
	}
	patch := []byte(fmt.Sprintf(`{"spec":{"replicas":%d}}`, replicas))
	switch strings.ToLower(ref.GetWorkloadKind()) {
	case "deployment":
		_, err = t.cs.AppsV1().Deployments(ns).Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{})
	case "statefulset":
		_, err = t.cs.AppsV1().StatefulSets(ns).Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{})
	default:
		return status.Errorf(codes.FailedPrecondition,
			"component %q has workload kind %q; only Deployment and StatefulSet can be scaled", comp, ref.GetWorkloadKind())
	}
	if err != nil {
		return fmt.Errorf("scale %s %s/%s to %d: %w", ref.GetWorkloadKind(), ns, name, replicas, err)
	}
	return nil
}

// LogLinesSince returns the component's log lines since the given time, from
// every pod, or from LogReq.pod only. A pod whose logs cannot be read (gone,
// not started) contributes nothing rather than failing the read.
func (t *Target) LogLinesSince(ctx context.Context, req *chaos.LogReq) (*chaos.LogLines, error) {
	pods, ref, ns, err := t.pods(ctx, req.GetComponent())
	if err != nil {
		return nil, err
	}
	if want := req.GetPod(); want != "" {
		pods = slices.DeleteFunc(pods, func(p corev1.Pod) bool { return p.Name != want })
		if len(pods) == 0 {
			return nil, status.Errorf(codes.InvalidArgument,
				"pod %q is not an instance of component %q", want, req.GetComponent())
		}
	}
	since := metav1.NewTime(time.Unix(0, req.GetSinceUnixNanos()).UTC())
	lines := []string{}
	for i := range pods {
		container, cerr := chooseContainer(&pods[i], req.GetComponent(), ref)
		if cerr != nil {
			return nil, cerr
		}
		stream, err := t.cs.CoreV1().Pods(ns).GetLogs(pods[i].Name, &corev1.PodLogOptions{
			Container: container, SinceTime: &since,
		}).Stream(ctx)
		if err != nil {
			continue
		}
		data, rerr := io.ReadAll(stream)
		_ = stream.Close() //nolint:errcheck // a read-only log stream
		if rerr != nil {
			continue
		}
		for _, l := range strings.Split(string(data), "\n") {
			if strings.TrimSpace(l) != "" {
				lines = append(lines, l)
			}
		}
	}
	return &chaos.LogLines{Lines: lines}, nil
}

// chooseContainer picks the container a component's logs and exec address: the
// one the descriptor names, else the one named like the component, else the
// pod's only one. A multi-container pod with none of those is an error, not a
// guess: the wrong container is the wrong filesystem and the wrong logs.
func chooseContainer(p *corev1.Pod, comp string, ref *chaos.ComponentRef) (string, error) {
	if c := ref.GetContainer(); c != "" {
		for _, pc := range p.Spec.Containers {
			if pc.Name == c {
				return c, nil
			}
		}
		return "", status.Errorf(codes.FailedPrecondition,
			"pod %s of component %q has no container %q", p.Name, comp, c)
	}
	for _, pc := range p.Spec.Containers {
		if pc.Name == comp {
			return comp, nil
		}
	}
	if len(p.Spec.Containers) == 1 {
		return p.Spec.Containers[0].Name, nil
	}
	return "", status.Errorf(codes.FailedPrecondition,
		"pod %s of component %q has %d containers and none named %q; set the component's container in the descriptor",
		p.Name, comp, len(p.Spec.Containers), comp)
}

// WaitForCrashLoop reports whether any pod of the component enters
// CrashLoopBackOff before timeout_ms. It polls the cluster's own state.
func (t *Target) WaitForCrashLoop(ctx context.Context, req *chaos.CrashReq) (*chaos.BoolReply, error) {
	if _, _, err := t.component(req.GetComponent()); err != nil {
		return nil, err
	}
	timeout := time.Duration(req.GetTimeoutMs()) * time.Millisecond
	found := false
	err := wait.PollUntilContextTimeout(ctx, crashLoopPoll, timeout, true, func(ctx context.Context) (bool, error) {
		pods, _, _, err := t.pods(ctx, req.GetComponent())
		if err != nil {
			return false, err
		}
		for i := range pods {
			if crashLooping(&pods[i]) {
				found = true
				return true, nil
			}
		}
		return false, nil
	})
	if err != nil && !found && !wait.Interrupted(err) {
		return nil, err
	}
	if err != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return &chaos.BoolReply{Value: found}, nil
}

func crashLooping(p *corev1.Pod) bool {
	for _, cs := range p.Status.ContainerStatuses {
		if w := cs.State.Waiting; w != nil && w.Reason == "CrashLoopBackOff" {
			return true
		}
	}
	return false
}

// runningPod is the first Running, non-terminating pod of the component.
func runningPod(pods []corev1.Pod) *corev1.Pod {
	for i := range pods {
		if pods[i].Status.Phase == corev1.PodRunning && pods[i].DeletionTimestamp == nil {
			return &pods[i]
		}
	}
	return nil
}
