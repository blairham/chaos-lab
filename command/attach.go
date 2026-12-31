// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"google.golang.org/protobuf/encoding/protojson"
	"sigs.k8s.io/yaml"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// AttachOptions describe an environment someone else stood up, for the
// built-in attach provider.
type AttachOptions struct {
	Environment string   `long:"environment"`
	Context     string   `long:"context"`
	Kubeconfig  string   `long:"kubeconfig"`
	Namespace   string   `long:"namespace"`
	Prometheus  string   `long:"prometheus"`
	Endpoints   []string `long:"endpoint"`
	Components  []string `long:"component"`
	Ports       []string `long:"port"`
	Workloads   []string `long:"workload"`
	Caps        []string `long:"capability"`
	AttachName  string   `long:"attach-name"`
	AttachOwner string   `long:"attach-owner"`
	Attach      bool     `long:"attach"`
	Kubelet     bool     `long:"kubelet-usage"`
}

// described says the attach options describe the environment themselves,
// rather than naming one on a backend.
func (o AttachOptions) described() bool { return o.AttachName == "" }

const attachOptionsUsage = `
  -attach
    Run against an environment that already exists. With -attach-name, the
    backend's engine describes it (the backend's cluster must exist);
    without, the options below do. Nothing is created, installed or torn
    down.

  -attach-name=<name>
    The name the environment was brought up under on the backend's cluster
    (the stack's project name). With -attach.

  -attach-owner=<owner>
    The owner the environment was brought up for, when the engine records
    one: an environment a -keep run left is chaos-lab's. With -attach-name.

  -environment=<path>
    An EnvironmentDescriptor as YAML or JSON (the proto's JSON field names):
    kubeContext, namespace, components: {<name>: {selector: {...},
    httpPort: 8080, workloadKind: Deployment, workloadName: api}}, ...
    The options below override what it sets.

  -context=<name>
    The kube context. Required: the current context is never used.

  -kubeconfig=<path>
    The kubeconfig file. Defaults to kubectl's loading rules.

  -namespace=<name>
    The namespace of every component that does not name its own.

  -component=<name>=<label>=<value>[,<label>=<value>...]
    A component and the label selector of its pods. Repeatable.

  -port=<name>=<port>
    The container port HTTP primitives reach on a component.

  -workload=<name>=<Deployment|StatefulSet>/<object>
    The controller Scale and GracefulStop act on for a component.

  -prometheus=<namespace>/<service>:<port> | <url>
    The Prometheus that container CPU and memory are read from: a Service in
    the cluster, reached by port-forward, or a URL this machine reaches. It
    must scrape the kubelets' cAdvisor metrics. Without it, scenarios that
    need container-usage are skipped.

  -endpoint=<key>=<value>
    An entry of the environment's endpoints. Repeatable. kafka=<servers> and
    redis=<address> are what the Kafka and Redis primitives reach: host:port,
    or <namespace>/<service>:<port> by port-forward (kafka takes a
    comma-separated list). Their TLS and credentials go beside them:
    kafka.tls=true, kafka.username=..., redis.password=... (see the kube
    Target's documentation for every key). Prefer -environment for a
    password: a flag is visible to other users of this machine.

  -kubelet-usage
    Without -prometheus, read container CPU and memory from each node's
    kubelet. Needs get on nodes/proxy, which can run commands in any pod: for
    a throwaway cluster, not a shared one.

  -capability=<name>
    A capability the environment adds. Repeatable.
`

// descriptor builds the attach provider's environment: the file, then flags.
func (o AttachOptions) descriptor() (*chaos.EnvironmentDescriptor, error) {
	env, err := loadEnvironment(o.Environment)
	if err != nil {
		return nil, err
	}
	if o.Context != "" {
		env.KubeContext = o.Context
	}
	if o.Kubeconfig != "" {
		env.Kubeconfig = o.Kubeconfig
	}
	if o.Namespace != "" {
		env.Namespace = o.Namespace
	}
	if o.Prometheus != "" {
		if env.Endpoints == nil {
			env.Endpoints = map[string]string{}
		}
		env.Endpoints[chaos.EndpointPrometheus] = o.Prometheus
	}
	for _, e := range o.Endpoints {
		k, v, ok := strings.Cut(e, "=")
		if !ok || k == "" || v == "" {
			return nil, fmt.Errorf("-endpoint %q: want <key>=<value>", e)
		}
		if env.Endpoints == nil {
			env.Endpoints = map[string]string{}
		}
		env.Endpoints[k] = v
	}
	env.KubeletUsage = env.GetKubeletUsage() || o.Kubelet
	env.CapabilityNames = append(env.CapabilityNames, o.Caps...)
	if aerr := o.applyComponents(env); aerr != nil {
		return nil, aerr
	}
	if env.GetKubeContext() == "" {
		return nil, errors.New("attach: a kube context is required (-context, or kubeContext in -environment)")
	}
	for name, r := range env.GetComponents() {
		if len(r.GetSelector()) == 0 {
			return nil, fmt.Errorf("attach: component %q has no selector (-component %s=<label>=<value>)", name, name)
		}
	}
	if env.Label == "" {
		env.Label = env.KubeContext
	}
	return env, nil
}

// loadEnvironment reads an -environment file, YAML or JSON; no path is an
// empty descriptor.
func loadEnvironment(path string) (*chaos.EnvironmentDescriptor, error) {
	env := &chaos.EnvironmentDescriptor{}
	if path == "" {
		return env, nil
	}
	raw, err := os.ReadFile(path) //nolint:gosec // the -environment file the user named
	if err != nil {
		return nil, err
	}
	js, err := yaml.YAMLToJSON(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if uerr := protojson.Unmarshal(js, env); uerr != nil {
		return nil, fmt.Errorf("%s: %w", path, uerr)
	}
	return env, nil
}

// applyComponents adds the -component, -port and -workload flags to env's
// components.
func (o AttachOptions) applyComponents(env *chaos.EnvironmentDescriptor) error {
	if env.Components == nil {
		env.Components = map[string]*chaos.ComponentRef{}
	}
	for _, c := range o.Components {
		name, sel, ok := strings.Cut(c, "=")
		if !ok || name == "" {
			return fmt.Errorf("-component %q: want <name>=<label>=<value>[,...]", c)
		}
		labels, err := selector(sel)
		if err != nil {
			return fmt.Errorf("-component %q: %w", c, err)
		}
		componentRef(env, name).Selector = labels
	}
	for _, p := range o.Ports {
		name, n, err := namedPort(p)
		if err != nil {
			return err
		}
		componentRef(env, name).HttpPort = n
	}
	for _, w := range o.Workloads {
		name, kind, wname, err := namedWorkload(w)
		if err != nil {
			return err
		}
		r := componentRef(env, name)
		r.WorkloadKind, r.WorkloadName = kind, wname
	}
	return nil
}

// componentRef is env's component name, added if it is not there yet.
func componentRef(env *chaos.EnvironmentDescriptor, name string) *chaos.ComponentRef {
	r := env.Components[name]
	if r == nil {
		r = &chaos.ComponentRef{}
		env.Components[name] = r
	}
	return r
}

// namedPort parses a -port flag: <name>=<port>.
func namedPort(p string) (string, int32, error) {
	name, port, ok := strings.Cut(p, "=")
	n, err := strconv.ParseInt(port, 10, 32)
	if !ok || name == "" || err != nil || n <= 0 || n > 65535 {
		return "", 0, fmt.Errorf("-port %q: want <name>=<port>", p)
	}
	return name, int32(n), nil
}

// namedWorkload parses a -workload flag: <name>=<Deployment|StatefulSet>/<object>.
func namedWorkload(w string) (name, kind, object string, err error) {
	name, obj, ok := strings.Cut(w, "=")
	kind, object, ok2 := strings.Cut(obj, "/")
	kind = canonicalKind(kind)
	if !ok || !ok2 || name == "" || object == "" || kind == "" {
		return "", "", "", fmt.Errorf("-workload %q: want <name>=<Deployment|StatefulSet>/<object>", w)
	}
	return name, kind, object, nil
}

func selector(s string) (map[string]string, error) {
	out := map[string]string{}
	for _, part := range strings.Split(s, ",") {
		k, v, ok := strings.Cut(part, "=")
		if !ok || k == "" {
			return nil, fmt.Errorf("selector term %q: want <label>=<value>", part)
		}
		out[k] = v
	}
	return out, nil
}

func canonicalKind(k string) string {
	switch strings.ToLower(k) {
	case "deployment", "deploy":
		return "Deployment"
	case "statefulset", "sts":
		return "StatefulSet"
	}
	return ""
}
