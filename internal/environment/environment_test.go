// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package environment

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/docker"
	"github.com/blairham/cluster-providers/runtime"
	"github.com/blairham/stack-spec/backends"
	"github.com/blairham/stack-spec/engine"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/blairham/chaos-lab/internal/host"
	"github.com/blairham/chaos-lab/pkg/chaos"
	"github.com/blairham/chaos-lab/sdk/go/stackrender"
)

// A teardown deletes only what this run's Up created: a cluster or host that
// was there before is never deleted, and add-ons are never uninstalled.
func TestTeardownRemovesOnlyWhatTheRunCreated(t *testing.T) {
	created, found := &cluster.Info{Created: true}, &cluster.Info{}
	for _, tc := range []struct {
		info, host *cluster.Info
		want       runtime.Down
	}{
		// A kept cluster loses the add-ons this run installed, and only
		// those; a deleted one takes them with it.
		{created, nil, runtime.Down{Delete: true}},
		{found, nil, runtime.Down{UninstallInstalled: true}},
		{nil, nil, runtime.Down{UninstallInstalled: true}},
		{created, found, runtime.Down{Delete: true}},
		{found, found, runtime.Down{UninstallInstalled: true}},
		{created, created, runtime.Down{Delete: true, DeleteHost: true}},
		{found, created, runtime.Down{UninstallInstalled: true, DeleteHost: true}},
	} {
		if got := downFor(tc.info, tc.host); got != tc.want {
			t.Errorf("downFor(created %v, host %v) = %+v, want %+v",
				tc.info != nil && tc.info.Created, tc.host != nil && tc.host.Created, got, tc.want)
		}
	}
}

// A docker backend promises what the docker Target can offer, for the gate
// before provisioning: the helper-based faults only while its privileged
// helpers are on; pause always, as the Engine API does it.
func TestDockerBackendPromisesTheDockerTargetsCapabilities(t *testing.T) {
	off := false
	for _, tc := range []struct {
		helpers *bool
		name    string
		want    bool
	}{{name: "default", want: true}, {name: "off", helpers: &off}} {
		t.Run(tc.name, func(t *testing.T) {
			res := &backends.Resolved{
				Provider: backends.Value[string]{Value: "docker"},
				Session:  backends.Value[backends.SessionKind]{Value: backends.SessionDocker},
				Blocks:   map[string]any{BlockName: &Block{Docker: DockerBlock{PrivilegedHelpers: tc.helpers}}},
			}
			p, err := NewProvider(nil, res)
			if err != nil {
				t.Fatal(err)
			}
			// The docker provider finds its daemon only by its own name:
			// chaos-lab's default never matches.
			if name := p.backend().Name; name != docker.DefaultName() {
				t.Errorf("a docker backend looks its daemon up as %q, want %q", name, docker.DefaultName())
			}
			info, err := p.Info(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(info.Capabilities, chaos.CapPause) {
				t.Errorf("capabilities %v lack pause", info.Capabilities)
			}
			for _, c := range []string{chaos.CapKillInPlace, chaos.CapNetworkPartition, chaos.CapCPUStress} {
				if got := slices.Contains(info.Capabilities, c); got != tc.want {
					t.Errorf("%s promised = %v, want %v (capabilities %v)", c, got, tc.want, info.Capabilities)
				}
			}
		})
	}
	res := &backends.Resolved{
		Provider: backends.Value[string]{Value: "kind"},
		Session:  backends.Value[backends.SessionKind]{Value: backends.SessionKubernetes},
	}
	p, err := NewProvider(nil, res)
	if err != nil {
		t.Fatalf("a Kubernetes backend: %v", err)
	}
	info, err := p.Info(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(info.Capabilities, chaos.CapPause) {
		t.Errorf("a Kubernetes backend promises pause: %v", info.Capabilities)
	}
}

// A docker component's selector is the engine's labels for the
// environment, its owner when it has one, and the service.
// An attach by name reads the stack files it is given, for the HTTP port
// and ready path the engine cannot report, before it opens anything.
func TestAttachReadsItsStackFiles(t *testing.T) {
	res := &backends.Resolved{
		Provider: backends.Value[string]{Value: "docker"},
		Session:  backends.Value[backends.SessionKind]{Value: backends.SessionDocker},
	}
	p, err := NewProvider(nil, res)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	p.WithAttach(engine.Ref{Name: "shop"}).WithAttachStack(dir, []string{filepath.Join(dir, "missing.yaml")})
	if _, err := p.Attach(t.Context()); err == nil || !strings.Contains(err.Error(), "missing.yaml") {
		t.Fatalf("attach with a stack file that is not there: %v, want an error naming it", err)
	}
}

func TestDockerSelector(t *testing.T) {
	got := dockerSelector(engine.Ref{Name: "run-1", Owner: Owner}, "web")
	want := map[string]string{composeLabelEnv: "run-1", composeLabelOwner: Owner, composeLabelSvc: "web"}
	if !maps.Equal(got, want) {
		t.Errorf("selector = %v, want %v", got, want)
	}
	if got := dockerSelector(engine.Ref{Name: "shop"}, "api"); len(got) != 2 {
		t.Errorf("an attached environment's selector = %v, want no owner", got)
	}
}

// The provider promises what the backend's add-ons can give, so the gate
// before provisioning skips a scenario no add-on could satisfy.
func TestInfoPromisesTheAddonsCapabilities(t *testing.T) {
	res := &backends.Resolved{
		Provider: backends.Value[string]{Value: "kind"},
		Backend:  backends.Value[string]{Value: "local"},
		Addons:   []backends.AddonValue{{Name: "chaosmesh"}, {Name: "prometheus"}, {Name: "other"}},
		Blocks:   map[string]any{BlockName: &Block{Cluster: "mine"}},
	}
	p, err := NewProvider(nil, res)
	if err != nil {
		t.Fatal(err)
	}
	info, err := p.Info(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := append(append([]string(nil), AddonCapabilities["chaosmesh"]...), chaos.CapContainerUsage)
	if !slices.Contains(want, chaos.CapNetworkPartition) {
		t.Fatalf("the chaosmesh add-on does not promise the faults the kube Target gives through it: %v", want)
	}
	if info.Name != "kind" || !reflect.DeepEqual(info.Capabilities, want) || !info.CanProvision || info.CanAttach {
		t.Fatalf("info = %+v, want kind provisioning with %v", info, want)
	}
	if p.Label() != "local" || p.block.Cluster != "mine" {
		t.Fatalf("label %q, cluster %q", p.Label(), p.block.Cluster)
	}
	if info, _ := p.WithAttach(engine.Ref{Name: "shop"}).Info(t.Context()); !info.CanAttach {
		t.Fatal("a provider with an attach name cannot attach")
	}
	if q, _ := NewProvider(nil, &backends.Resolved{Provider: res.Provider}); q.block.Cluster != DefaultCluster {
		t.Fatalf("no block: cluster %q, want %q", q.block.Cluster, DefaultCluster)
	}
	// An owner's Prometheus, named in the block, offers container usage
	// with no prometheus add-on.
	owned, err := NewProvider(nil, &backends.Resolved{
		Provider: res.Provider,
		Blocks:   map[string]any{BlockName: &Block{Prometheus: "monitoring/prometheus:80"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if info, _ := owned.Info(t.Context()); !reflect.DeepEqual(info.Capabilities, []string{chaos.CapContainerUsage}) {
		t.Fatalf("a block's Prometheus: capabilities %v, want container-usage", info.Capabilities)
	}
}

func TestMissingPluginsAreTheDefaultsAResolutionLacked(t *testing.T) {
	reg := backends.NewRegistry()
	err := errors.Join(
		&backends.UnknownError{Kind: backends.KindProvider, Name: "k3s"},
		fmt.Errorf("wrapped: %w", &backends.UnknownError{Kind: backends.KindAddon, Name: "chaosmesh"}),
		&backends.UnknownError{Kind: backends.KindEngine, Name: DefaultEngine},
		&backends.UnknownError{Kind: backends.KindProvider, Name: "nobody-ships-this"},
	)
	got := missingPlugins(reg, nil, err)
	want := []string{"cluster/provider/k3s", "cluster/addon/chaosmesh", "stack/engine/" + DefaultEngine}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("missing = %v, want %v", got, want)
	}
	res := &backends.Resolved{VCluster: backends.Value[bool]{Value: true}}
	if got := missingPlugins(reg, res, nil); !slices.Equal(got, []string{"cluster/provider/vcluster"}) {
		t.Fatalf("a vcluster backend without the layer: %v", got)
	}
}

func TestNamespaceOfTheEndpoints(t *testing.T) {
	ep := func(svc, u string) engine.Endpoint { return engine.Endpoint{Service: svc, URL: u} }
	ns, err := namespaceOf([]engine.Endpoint{
		ep("web", "tcp://web.run-1.svc:80"), ep("db", "tcp://db.run-1.svc:5432"), ep("x", "http://127.0.0.1:8080"),
	})
	if err != nil || ns != "run-1" {
		t.Fatalf("namespace %q, %v", ns, err)
	}
	if _, err := namespaceOf([]engine.Endpoint{ep("x", "http://127.0.0.1:8080")}); err == nil {
		t.Fatal("no in-cluster endpoint, no error")
	}
	if _, err := namespaceOf([]engine.Endpoint{
		ep("a", "tcp://a.one.svc:1"), ep("b", "tcp://b.two.svc:1"),
	}); err == nil || !strings.Contains(err.Error(), "spans namespaces") {
		t.Fatalf("two namespaces: %v", err)
	}
}

// A component is the pods of the controller the engine made for its service.
func TestComponentIsTheControllersPods(t *testing.T) {
	kc := fake.NewClientset(
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "run-1"},
			Spec: appsv1.DeploymentSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{
				"app.kubernetes.io/name": "web", "app.kubernetes.io/instance": "run-1",
			}}},
		},
		&appsv1.StatefulSet{
			ObjectMeta: metav1.ObjectMeta{Name: "kafka", Namespace: "run-1"},
			Spec:       appsv1.StatefulSetSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "kafka"}}},
		},
	)
	ref, err := component(t.Context(), kc, "run-1",
		engine.ServiceDescription{Name: "web", Objects: []string{"Service/web", "Deployment/web"}})
	if err != nil {
		t.Fatal(err)
	}
	if ref.WorkloadKind != "Deployment" || ref.WorkloadName != "web" || ref.Namespace != "run-1" ||
		ref.Selector["app.kubernetes.io/instance"] != "run-1" || len(ref.Selector) != 2 {
		t.Fatalf("web = %+v", ref)
	}
	ref, err = component(
		t.Context(),
		kc,
		"run-1",
		engine.ServiceDescription{Name: "kafka", Objects: []string{"StatefulSet/kafka"}},
	)
	if err != nil || ref.WorkloadKind != "StatefulSet" || ref.Selector["app"] != "kafka" {
		t.Fatalf("kafka = %+v, %v", ref, err)
	}
	if _, err := component(t.Context(), kc, "run-1",
		engine.ServiceDescription{Name: "job", Objects: []string{"Service/job"}}); err == nil {
		t.Fatal("a service with no controller has pods")
	}
}

func TestKafkaBootstrapIsEveryBrokersService(t *testing.T) {
	components := map[string]stackrender.Component{
		"kafka-1": {KafkaBroker: true}, "kafka": {KafkaBroker: true}, "web": {HTTPPort: 80},
	}
	got := kafkaBootstrap(components, []engine.Endpoint{
		{Service: "web", URL: "tcp://web.run-1.svc:80"},
		{Service: "kafka", URL: "tcp://kafka.run-1.svc:9092"},
		{Service: "kafka-1", URL: "tcp://kafka-1.run-1.svc:9092"},
	})
	if got != "run-1/kafka:9092,run-1/kafka-1:9092" {
		t.Fatalf("bootstrap = %q", got)
	}
	if got := kafkaBootstrap(map[string]stackrender.Component{"web": {}}, nil); got != "" {
		t.Fatalf("no broker: %q", got)
	}
}

// A stack file's HTTP readiness probe is what the host's HTTP primitives
// reach and poll.
func TestStackFileComponentsFromTheirProbes(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "stack.yaml"), []byte(`name: parity
services:
  web:
    image: nginx:1.27-alpine
    ports: [{name: http, container: 80}]
    readiness: {http: {port: http, path: /}}
  api:
    image: example.dev/api:1
    ports: [8080]
    readiness: {http: {port: "8080", path: /healthz}}
  db:
    image: redis:7.4
    readiness: {exec: [redis-cli, ping]}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	st, comps, err := render(t.Context(), &host.ProvisionRequest{
		RunID: "r", WorkDir: dir, EnvironmentFiles: []string{filepath.Join(dir, "stack.yaml")},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]stackrender.Component{
		"web": {HTTPPort: 80, ReadyPath: "/"},
		"api": {HTTPPort: 8080, ReadyPath: "/healthz"},
	}
	if len(st.Services) != 3 || !reflect.DeepEqual(comps, want) {
		t.Fatalf("services %d, components %+v, want %+v", len(st.Services), comps, want)
	}
	if _, _, err := render(t.Context(), &host.ProvisionRequest{
		RunID: "r", WorkDir: dir, EnvironmentFiles: []string{"/elsewhere/stack.yaml"},
	}); err == nil {
		t.Fatal("a stack file outside the work dir loaded")
	}
	if _, _, err := render(t.Context(), &host.ProvisionRequest{RunID: "r", WorkDir: dir}); err == nil ||
		!strings.Contains(err.Error(), "declares no environment") {
		t.Fatalf("no environment: %v", err)
	}
}

// The providers' state lives under XDG_STATE_HOME, else HOME, and never in
// a relative path.
func TestStateDir(t *testing.T) {
	for _, tc := range []struct {
		want string
		env  []string
	}{
		{env: []string{"HOME=/h", "XDG_STATE_HOME=/s"}, want: "/s/chaos-lab"},
		{env: []string{"HOME=/h"}, want: "/h/.local/state/chaos-lab"},
		{env: []string{"HOME=/h", "XDG_STATE_HOME=rel"}, want: "/h/.local/state/chaos-lab"},
		{env: []string{"XDG_STATE_HOME=/a", "XDG_STATE_HOME=/b"}, want: "/b/chaos-lab"},
	} {
		if got, err := StateDir(tc.env); err != nil || got != tc.want {
			t.Errorf("StateDir(%q) = %q, %v; want %q", tc.env, got, err, tc.want)
		}
	}
	if _, err := StateDir([]string{"HOME=rel"}); err == nil {
		t.Error("a relative HOME gave a state directory")
	}
}

func TestEnvSets(t *testing.T) {
	got := EnvSets(" cluster.workers=2;; addons.prometheus.namespace=mon ;")
	if !slices.Equal(got, []string{"cluster.workers=2", "addons.prometheus.namespace=mon"}) {
		t.Fatalf("sets = %q", got)
	}
}
