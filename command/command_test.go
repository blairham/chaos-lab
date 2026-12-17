// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"text/tabwriter"

	"github.com/hashicorp/cli"

	"github.com/blairham/chaos-lab/internal/runstore"
	"github.com/blairham/chaos-lab/pkg/chaos"
)

// Every option a command parses must be in its help, or nobody can find it.
func TestEveryOptionIsInItsCommandsHelp(t *testing.T) {
	cases := []struct {
		cmd  cli.Command
		opts any
	}{
		{&RunCommand{}, RunOptions{}},
		{&ListCommand{}, PluginOptions{}},
		{&ProvidersCommand{}, PluginOptions{}},
		{&HistoryCommand{}, HistoryOptions{}},
		{&ModesCommand{}, ModesOptions{}},
	}
	for _, tc := range cases {
		help := tc.cmd.Help()
		for _, long := range longNames(reflect.TypeOf(tc.opts)) {
			if !strings.Contains(help, "-"+long+"=") && !strings.Contains(help, "-"+long+"\n") {
				t.Errorf("%T: option -%s is not in the help", tc.cmd, long)
			}
		}
	}
}

func longNames(t reflect.Type) []string {
	var out []string
	for i := range t.NumField() {
		f := t.Field(i)
		if f.Anonymous {
			out = append(out, longNames(f.Type)...)
			continue
		}
		if l := f.Tag.Get("long"); l != "" {
			out = append(out, l)
		}
	}
	return out
}

func TestExitCode(t *testing.T) {
	cases := []struct {
		s          chaos.Status
		failOnSkip bool
		want       int
	}{
		{chaos.Status_STATUS_PASS, false, 0},
		{chaos.Status_STATUS_PASS, true, 0},
		{chaos.Status_STATUS_SKIP, false, 0},
		{chaos.Status_STATUS_SKIP, true, 2},
		{chaos.Status_STATUS_FAIL, false, 1},
		{chaos.Status(42), false, 1}, // a status this build does not know is never a pass
	}
	for _, tc := range cases {
		if got := exitCode(tc.s, tc.failOnSkip); got != tc.want {
			t.Errorf("exitCode(%v, %t) = %d, want %d", tc.s, tc.failOnSkip, got, tc.want)
		}
	}
}

func TestAttachDescriptorFromFlags(t *testing.T) {
	env, err := AttachOptions{
		Context:    "kind-dev",
		Namespace:  "shop",
		Components: []string{"api=app=api,tier=web", "db=app=postgres"},
		Ports:      []string{"api=8080"},
		Workloads:  []string{"api=deploy/api", "db=sts/postgres"},
		Caps:       []string{"kafka-admin"},
		Prometheus: "monitoring/prometheus:9090",
		Endpoints:  []string{"kafka=data/kafka:9092", "redis.tls=true"},
		Kubelet:    true,
	}.descriptor()
	if err != nil {
		t.Fatalf("descriptor: %v", err)
	}
	api := env.GetComponents()["api"]
	if env.GetKubeContext() != "kind-dev" || env.GetNamespace() != "shop" || env.GetLabel() != "kind-dev" {
		t.Fatalf("context/namespace/label = %q/%q/%q", env.GetKubeContext(), env.GetNamespace(), env.GetLabel())
	}
	if !reflect.DeepEqual(api.GetSelector(), map[string]string{"app": "api", "tier": "web"}) ||
		api.GetHttpPort() != 8080 || api.GetWorkloadKind() != "Deployment" || api.GetWorkloadName() != "api" {
		t.Fatalf("api = %v", api)
	}
	if db := env.GetComponents()["db"]; db.GetWorkloadKind() != "StatefulSet" || db.GetWorkloadName() != "postgres" {
		t.Fatalf("db = %v", db)
	}
	if env.GetEndpoints()["prometheus"] != "monitoring/prometheus:9090" || !env.GetKubeletUsage() {
		t.Errorf("usage source = %v, kubelet %t", env.GetEndpoints(), env.GetKubeletUsage())
	}
	if env.GetEndpoints()["kafka"] != "data/kafka:9092" || env.GetEndpoints()["redis.tls"] != "true" {
		t.Errorf("endpoints = %v", env.GetEndpoints())
	}
	if !reflect.DeepEqual(env.GetCapabilityNames(), []string{"kafka-admin"}) {
		t.Fatalf("caps = %v", env.GetCapabilityNames())
	}
	if _, err := (AttachOptions{Context: "c", Endpoints: []string{"kafka"}}).descriptor(); err == nil {
		t.Error("-endpoint with no value: no error")
	}
}

// The file is read first and flags override it, so a checked-in descriptor can
// be pointed at another cluster without editing it.
func TestAttachDescriptorFileThenFlags(t *testing.T) {
	path := filepath.Join(t.TempDir(), "env.yaml")
	yml := `kubeContext: kind-a
namespace: shop
components:
  api:
    selector: {app: api}
    httpPort: 8080
`
	if err := os.WriteFile(path, []byte(yml), 0o600); err != nil {
		t.Fatal(err)
	}
	env, err := AttachOptions{Environment: path, Context: "kind-b"}.descriptor()
	if err != nil {
		t.Fatalf("descriptor: %v", err)
	}
	if env.GetKubeContext() != "kind-b" || env.GetNamespace() != "shop" ||
		env.GetComponents()["api"].GetHttpPort() != 8080 {
		t.Fatalf("env = %v", env)
	}
}

// The current context is never a fallback: a run against whatever kubectl
// happens to point at could fault a cluster nobody meant to touch.
func TestAttachRequiresAContext(t *testing.T) {
	_, err := AttachOptions{Components: []string{"api=app=api"}}.descriptor()
	if err == nil || !strings.Contains(err.Error(), "kube context is required") {
		t.Fatalf("err = %v, want a missing-context error", err)
	}
}

func TestAttachRejectsMalformedOptions(t *testing.T) {
	for _, o := range []AttachOptions{
		{Context: "c", Components: []string{"api"}},
		{Context: "c", Components: []string{"api=app"}},
		{Context: "c", Ports: []string{"api=http"}},
		{Context: "c", Ports: []string{"api=70000"}},
		{Context: "c", Workloads: []string{"api=daemonset/x"}},
		{Context: "c", Workloads: []string{"api=deploy"}},
		{Context: "c", Ports: []string{"api=8080"}}, // a component with a port but no selector
	} {
		if _, err := o.descriptor(); err == nil {
			t.Errorf("%+v: no error", o)
		}
	}
}

func TestKeyValues(t *testing.T) {
	got, err := keyValues("-set", []string{"a=1", "b=", "c=x=y"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, map[string]string{"a": "1", "b": "", "c": "x=y"}) {
		t.Fatalf("got %v", got)
	}
	if _, err := keyValues("-set", []string{"novalue"}); err == nil {
		t.Fatal("no error for an option without =")
	}
}

// The help spells long options with one dash. Without the rewrite go-flags
// reads -attach as the short options -a -t -t -a -c -h.
func TestSingleDashLongOptionsParse(t *testing.T) {
	var opts RunOptions
	rest, err := parse(&opts, []string{
		"-s", "S", "-attach", "-context=kind-x", "-component", "api=app=api", "--set", "k=v", "--", "-literal",
	})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if opts.Scenario != "S" || !opts.Attach || opts.Context != "kind-x" ||
		len(opts.Components) != 1 || len(opts.Set) != 1 {
		t.Fatalf("opts = %+v", opts)
	}
	if len(rest) != 1 || rest[0] != "-literal" {
		t.Fatalf("rest = %q, want everything after -- untouched", rest)
	}
	var short RunOptions
	if _, err := parse(&short, []string{"-s=S"}); err != nil || short.Scenario != "S" {
		t.Fatalf("-s=S: err %v, scenario %q", err, short.Scenario)
	}
}

func TestHistoryCoverage(t *testing.T) {
	recs := []runstore.Record{ // newest first
		{Scenario: "A", Status: "PASS", Provider: "kind-compose", TargetKind: "kube"},
		{Scenario: "A", Status: "SKIP", Provider: "kind-compose", TargetKind: "kube"},
		{Scenario: "A", Status: "SKIP", Provider: "example"},
		{Scenario: "B", Status: "SKIP", Provider: "kind-compose", TargetKind: "kube"},
		{Scenario: "B", Status: "SKIP", Target: "attach:kind-dev"}, // written before backends
	}
	var out strings.Builder
	w := tabwriter.NewWriter(&out, 0, 4, 1, ' ', 0)
	if code := writeCoverage(w, recs, runstore.Record.Backend, "BACKEND"); code != 2 {
		t.Errorf("exit = %d, want 2: B was skipped everywhere", code)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"A example=SKIP kind-compose/kube=PASS",
		"B attach:kind-dev=SKIP kind-compose/kube=SKIP skipped on every backend",
	} {
		if !strings.Contains(strings.Join(strings.Fields(out.String()), " "), want) {
			t.Errorf("coverage lacks %q:\n%s", want, out.String())
		}
	}
	if code := writeCoverage(io.Discard, recs[:3], runstore.Record.Backend, "BACKEND"); code != 0 {
		t.Errorf("exit = %d with A passing somewhere, want 0", code)
	}
}
