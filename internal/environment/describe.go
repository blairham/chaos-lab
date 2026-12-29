// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package environment

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/blairham/cluster-providers/runtime"
	"github.com/blairham/stack-spec/engine"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/blairham/chaos-lab/pkg/chaos"
	"github.com/blairham/chaos-lab/sdk/go/stackrender"
)

// describeInput is what a descriptor is built from.
type describeInput struct {
	env        *runtime.Env
	eng        engine.Engine
	components map[string]stackrender.Component
	ref        engine.Ref
	dir        string
	label      string
	prometheus string
}

// describe builds the descriptor of an environment an engine brought up: the
// session's kubeconfig (written into in.dir) and its context; the namespace
// the engine's endpoints are in; per service, the pods of the controller the
// engine made for it; the add-ons' endpoints; and what the rendered Stack
// said that the stack model cannot.
func describe(ctx context.Context, in describeInput) (*chaos.EnvironmentDescriptor, error) {
	kubeconfig, err := in.env.Session.Kubeconfig(ctx)
	if err != nil {
		return nil, err
	}
	cfg, err := clientcmd.Load(kubeconfig)
	if err != nil {
		return nil, fmt.Errorf("the session's kubeconfig: %w", err)
	}
	if cfg.CurrentContext == "" {
		return nil, errors.New("the session's kubeconfig names no context")
	}
	path := filepath.Join(in.dir, "kubeconfig")
	if werr := os.WriteFile(path, kubeconfig, 0o600); werr != nil {
		return nil, werr
	}
	rest, err := clientcmd.RESTConfigFromKubeConfig(kubeconfig)
	if err != nil {
		return nil, err
	}
	kc, err := kubernetes.NewForConfig(rest)
	if err != nil {
		return nil, err
	}

	endpoints, err := in.eng.Endpoints(ctx, in.env.Session, in.ref)
	if err != nil {
		return nil, fmt.Errorf("the environment's endpoints: %w", err)
	}
	ns, err := namespaceOf(endpoints)
	if err != nil {
		return nil, err
	}
	desc, err := in.eng.Describe(ctx, in.env.Session, in.ref)
	if err != nil {
		return nil, fmt.Errorf("describe the environment: %w", err)
	}

	env := &chaos.EnvironmentDescriptor{
		KubeContext: cfg.CurrentContext,
		Kubeconfig:  path,
		Namespace:   ns,
		Label:       in.label,
		Components:  map[string]*chaos.ComponentRef{},
		Endpoints:   map[string]string{},
	}
	for _, svc := range desc.Services {
		ref, err := component(ctx, kc, ns, svc)
		if err != nil {
			return nil, err
		}
		if c, ok := in.components[svc.Name]; ok {
			ref.HttpPort, ref.ReadyPath, ref.HttpTls = c.HTTPPort, c.ReadyPath, c.TLS
		}
		env.Components[svc.Name] = ref
	}
	if brokers := kafkaBootstrap(in.components, endpoints); brokers != "" {
		env.Endpoints["kafka"] = brokers
		env.CapabilityNames = append(env.CapabilityNames, chaos.CapKafkaAdmin)
	}
	if in.prometheus != "" {
		env.Endpoints["prometheus"] = in.prometheus
	} else if st := in.env.Addons["prometheus"]; st != nil && len(st.Endpoints) > 0 {
		e := st.Endpoints[0]
		env.Endpoints["prometheus"] = e.Namespace + "/" + e.Service + ":" + strconv.Itoa(e.Port)
	}
	return env, nil
}

// namespaceOf is the namespace the engine's in-cluster endpoints name
// (tcp://<service>.<namespace>.svc:<port>), which must be one.
func namespaceOf(endpoints []engine.Endpoint) (string, error) {
	var found []string
	for _, e := range endpoints {
		if _, ns, ok := serviceOf(e.URL); ok && !slices.Contains(found, ns) {
			found = append(found, ns)
		}
	}
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		return "", errors.New("the engine reported no in-cluster endpoint, so the environment's namespace " +
			"is unknown: give at least one service a port")
	default:
		return "", fmt.Errorf("the environment spans namespaces %v; chaos-lab drives one", found)
	}
}

// serviceOf splits an in-cluster endpoint URL into its Service and
// namespace.
func serviceOf(raw string) (svc, ns string, ok bool) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", "", false
	}
	parts := strings.Split(u.Hostname(), ".")
	if len(parts) < 3 || parts[2] != "svc" {
		return "", "", false
	}
	return parts[0], parts[1], true
}

// component is a service's pods: the selector of the Deployment or
// StatefulSet the engine made for it, which Scale and GracefulStop act on.
func component(
	ctx context.Context, kc kubernetes.Interface, ns string, svc engine.ServiceDescription,
) (*chaos.ComponentRef, error) {
	for _, o := range svc.Objects {
		kind, name, ok := strings.Cut(o, "/")
		if !ok {
			continue
		}
		var sel *metav1.LabelSelector
		switch kind {
		case "Deployment":
			d, err := kc.AppsV1().Deployments(ns).Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				return nil, fmt.Errorf("service %s: %w", svc.Name, err)
			}
			sel = d.Spec.Selector
		case "StatefulSet":
			s, err := kc.AppsV1().StatefulSets(ns).Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				return nil, fmt.Errorf("service %s: %w", svc.Name, err)
			}
			sel = s.Spec.Selector
		default:
			continue
		}
		if sel == nil || len(sel.MatchLabels) == 0 || len(sel.MatchExpressions) > 0 {
			return nil, fmt.Errorf("service %s: %s %s has no plain label selector", svc.Name, kind, name)
		}
		return &chaos.ComponentRef{
			Selector: sel.MatchLabels, Namespace: ns, WorkloadKind: kind, WorkloadName: name,
		}, nil
	}
	return nil, fmt.Errorf("service %s: the engine made no Deployment or StatefulSet for it (%v)",
		svc.Name, svc.Objects)
}

// kafkaBootstrap is the kafka endpoint: each broker's Service, by its first
// port, as <namespace>/<service>:<port>, comma-separated.
func kafkaBootstrap(components map[string]stackrender.Component, endpoints []engine.Endpoint) string {
	var brokers []string
	for name, c := range components {
		if c.KafkaBroker {
			brokers = append(brokers, name)
		}
	}
	slices.Sort(brokers)
	var out []string
	for _, b := range brokers {
		for _, e := range endpoints {
			if e.Service != b {
				continue
			}
			if svc, ns, ok := serviceOf(e.URL); ok {
				u, _ := url.Parse(e.URL) //nolint:errcheck // serviceOf parsed it
				out = append(out, ns+"/"+svc+":"+u.Port())
				break
			}
		}
	}
	return strings.Join(out, ",")
}
