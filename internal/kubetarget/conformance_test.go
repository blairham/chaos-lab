// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package kubetarget

import (
	"context"
	"os"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes"

	"github.com/blairham/chaos-lab/internal/targettest"
	"github.com/blairham/chaos-lab/pkg/chaos"
)

// deployment is a Deployment of one replica of tmpl.
func deployment(tmpl *corev1.Pod) *appsv1.Deployment {
	one := int32(1)
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: tmpl.Name},
		Spec: appsv1.DeploymentSpec{
			Replicas: &one,
			Selector: &metav1.LabelSelector{MatchLabels: tmpl.Labels},
			Template: corev1.PodTemplateSpec{ObjectMeta: tmpl.ObjectMeta, Spec: tmpl.Spec},
		},
	}
}

// TestIntegrationConformance runs the conformance suite against the kube
// Target. CHAOS_LAB_IT_CHAOS_MESH says which mode the cluster is in (1: Chaos
// Mesh installed and running), so an install that failed cannot pass as the
// other mode.
func TestIntegrationConformance(t *testing.T) {
	tg, _ := itEnv(t, map[string]*chaos.ComponentRef{
		"ctl":  {Selector: map[string]string{"app": "ctl"}, WorkloadKind: "Deployment", WorkloadName: "ctl"},
		"bare": {Selector: map[string]string{"app": "bare"}},
		"peer": {Selector: map[string]string{"app": "peer"}, WorkloadKind: "Deployment", WorkloadName: "peer"},
	}, func(ctx context.Context, cs kubernetes.Interface, ns string) error {
		if _, err := cs.AppsV1().Deployments(ns).Create(ctx,
			deployment(boxPod("ctl", corev1.RestartPolicyAlways)), metav1.CreateOptions{}); err != nil {
			return err
		}
		peer := boxPod("peer", corev1.RestartPolicyAlways)
		peer.Spec.Containers[0].Command = []string{"httpd", "-f", "-p", "8080", "-h", "/etc"}
		if _, err := cs.AppsV1().Deployments(ns).Create(ctx, deployment(peer), metav1.CreateOptions{}); err != nil {
			return err
		}
		if _, err := cs.CoreV1().Services(ns).Create(ctx, &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: "peer"},
			Spec: corev1.ServiceSpec{
				Selector: peer.Labels,
				Ports:    []corev1.ServicePort{{Name: "http", Port: 8080, TargetPort: intstr.FromInt32(8080)}},
			},
		}, metav1.CreateOptions{}); err != nil {
			return err
		}
		_, err := cs.CoreV1().Pods(ns).Create(ctx, boxPod("bare", corev1.RestartPolicyAlways), metav1.CreateOptions{})
		return err
	})
	want := os.Getenv("CHAOS_LAB_IT_CHAOS_MESH") == "1"
	if tg.chaosMesh != want {
		t.Fatalf("the Target detects Chaos Mesh: %v; CHAOS_LAB_IT_CHAOS_MESH says %v", tg.chaosMesh, want)
	}
	targettest.Run(t, targettest.Fixture{
		Target: tg, Controlled: "ctl", Bare: "bare", Peer: "peer", PeerURL: "http://peer:8080/passwd",
	})
}
