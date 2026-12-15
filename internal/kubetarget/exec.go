// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kubetarget

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/remotecommand"
	utilexec "k8s.io/client-go/util/exec"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// execFunc runs argv in one container and returns its result; a seam for
// tests. A non-zero exit is a result, not an error.
type execFunc func(ctx context.Context, ns, pod, container string, argv []string, stdin []byte) (*chaos.ExecReply, error)

// Exec runs argv in the chosen container of a Running pod of the component. A
// non-zero exit rides ExitCode with the output captured; only a setup or
// transport failure is an error.
func (t *Target) Exec(ctx context.Context, req *chaos.ExecReq) (*chaos.ExecReply, error) {
	if len(req.GetArgv()) == 0 {
		return nil, status.Error(codes.InvalidArgument, "exec: argv is required")
	}
	pods, ref, ns, err := t.pods(ctx, req.GetComponent())
	if err != nil {
		return nil, err
	}
	p := runningPod(pods)
	if p == nil {
		return nil, status.Errorf(codes.Unavailable, "component %q has no Running pod in %s", req.GetComponent(), ns)
	}
	container, err := chooseContainer(p, req.GetComponent(), ref)
	if err != nil {
		return nil, err
	}
	return t.runExec(ctx, ns, p.Name, container, req.GetArgv(), req.GetStdin())
}

// WipePaths removes paths in every Running pod of the component.
func (t *Target) WipePaths(ctx context.Context, req *chaos.WipeReq) (*chaos.Empty, error) {
	if len(req.GetPaths()) == 0 {
		return &chaos.Empty{}, nil
	}
	pods, ref, ns, err := t.pods(ctx, req.GetComponent())
	if err != nil {
		return nil, err
	}
	argv := append([]string{"rm", "-rf", "--"}, req.GetPaths()...)
	for i := range pods {
		p := &pods[i]
		if p.Status.Phase != corev1.PodRunning || p.DeletionTimestamp != nil {
			continue
		}
		container, err := chooseContainer(p, req.GetComponent(), ref)
		if err != nil {
			return nil, err
		}
		reply, err := t.runExec(ctx, ns, p.Name, container, argv, nil)
		if err != nil {
			return nil, err
		}
		if reply.GetExitCode() != 0 {
			return nil, fmt.Errorf("wipe %v in %s/%s: exit %d: %s",
				req.GetPaths(), p.Name, container, reply.GetExitCode(), strings.TrimSpace(string(reply.GetStderr())))
		}
	}
	return &chaos.Empty{}, nil
}

func (t *Target) runExec(
	ctx context.Context,
	ns, pod, container string,
	argv []string,
	stdin []byte,
) (*chaos.ExecReply, error) {
	if t.exec != nil {
		return t.exec(ctx, ns, pod, container, argv, stdin)
	}
	return t.spdyExec(ctx, ns, pod, container, argv, stdin)
}

// spdyExec runs argv over the pod exec subresource. It needs a real API
// server, so it is covered by an integration test, not the unit tests.
func (t *Target) spdyExec(
	ctx context.Context,
	ns, pod, container string,
	argv []string,
	stdin []byte,
) (*chaos.ExecReply, error) {
	if t.restCfg == nil {
		return nil, status.Error(codes.Unimplemented, "kubetarget: no REST config for exec")
	}
	u := t.cs.CoreV1().RESTClient().Post().
		Resource("pods").Namespace(ns).Name(pod).SubResource("exec").
		VersionedParams(&corev1.PodExecOptions{
			Container: container, Command: argv, Stdin: len(stdin) > 0, Stdout: true, Stderr: true,
		}, scheme.ParameterCodec).URL()
	ex, err := remotecommand.NewSPDYExecutor(t.restCfg, "POST", u)
	if err != nil {
		return nil, fmt.Errorf("exec in %s/%s: %w", pod, container, err)
	}
	var stdout, stderr bytes.Buffer
	opts := remotecommand.StreamOptions{Stdout: &stdout, Stderr: &stderr}
	if len(stdin) > 0 {
		opts.Stdin = bytes.NewReader(stdin)
	}
	err = ex.StreamWithContext(ctx, opts)
	reply := &chaos.ExecReply{Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}
	if err != nil {
		var ee utilexec.ExitError
		if errors.As(err, &ee) {
			reply.ExitCode = chaos.ExitCode(ee.ExitStatus())
			return reply, nil
		}
		return reply, fmt.Errorf("exec `%s` in %s/%s: %w", strings.Join(argv, " "), pod, container, err)
	}
	return reply, nil
}
