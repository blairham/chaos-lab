// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Command provider is the "block" provider for the host-death test. Provision
// returns at once with an empty environment, unless
// CHAOSLAB_TEST_BLOCK_PROVISION is set: then it waits until it is canceled, so
// a host can be killed mid-Provision.
package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"

	"github.com/blairham/chaos-lab/sdk/go/provider"
)

type block struct{}

func (block) Info(context.Context) (*provider.Info, error) {
	return &provider.Info{Name: "block", CanProvision: true}, nil
}

func (block) Provision(ctx context.Context, req *provider.ProvisionRequest, _ provider.Progress) (*provider.Environment, error) {
	mark("provisioned-" + req.GetRunId())
	if os.Getenv("CHAOSLAB_TEST_PROVIDER_CHILD") != "" {
		// It outlives this process and holds its stdout and stderr open.
		child := exec.Command("sleep", "120") //nolint:noctx // outliving this process is the point
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		if err := child.Start(); err != nil {
			return nil, err
		}
	}
	if os.Getenv("CHAOSLAB_TEST_BLOCK_PROVISION") != "" {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return &provider.Environment{
		Namespace: "block", KubeContext: "fake", Kubeconfig: os.Getenv("CHAOSLAB_TEST_KUBECONFIG"),
	}, nil
}

func (block) Attach(context.Context, map[string]string) (*provider.Environment, error) {
	return nil, provider.ErrNotSupported
}

// Teardown marks that it ran, for which run, in which process.
func (block) Teardown(_ context.Context, req *provider.TeardownRequest, _ provider.Progress) error {
	mark("teardown-" + req.GetRunId())
	return nil
}

// Abandon marks that it ran: the host died holding this provider's runs.
func (block) Abandon(context.Context) { mark("abandoned") }

// mark creates $CHAOSLAB_TEST_MARKERS/<name>.<pid>, which the test waits for.
func mark(name string) {
	dir := os.Getenv("CHAOSLAB_TEST_MARKERS")
	//nolint:errcheck,gosec // the test fails on the missing marker
	_ = os.WriteFile(filepath.Join(dir, name+"."+strconv.Itoa(os.Getpid())), nil, 0o600)
}

func main() { provider.Serve(block{}) }
