// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Command scenario is a Go scenario plugin for the host-death test. It serves
// one scenario named after its binary ("running-scenario" serves "running"),
// whose Run marks that it started and then waits for its context.
package main

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/blairham/chaos-lab/sdk/go/scenario"
)

type block struct{ name string }

func (b block) Name() string                    { return b.name }
func (block) Description() string               { return "waits until canceled" }
func (block) Required() []scenario.Capability { return nil }

func (b block) Run(ctx context.Context, t *scenario.Target) scenario.Verdict {
	mark("running-" + b.name)
	<-ctx.Done()
	return t.Fail("canceled")
}

// mark creates $CHAOSLAB_TEST_MARKERS/<name>.<pid>, which the test waits for.
func mark(name string) {
	dir := os.Getenv("CHAOSLAB_TEST_MARKERS")
	//nolint:errcheck,gosec // the test fails on the missing marker
	_ = os.WriteFile(filepath.Join(dir, name+"."+strconv.Itoa(os.Getpid())), nil, 0o600)
}

func main() {
	name := strings.TrimSuffix(filepath.Base(os.Args[0]), "-scenario")
	scenario.Serve(block{name: name})
}
