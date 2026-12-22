// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package rig_test

import (
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/blairham/chaos-lab/pkg/chaos"
	"github.com/blairham/chaos-lab/sdk/go/rig"
)

func spec(knobs map[string]string, components ...string) *chaos.RigSpec {
	return &chaos.RigSpec{Components: components, Knobs: knobs}
}

// render renders spec and reads the YAML back, as compose would.
func render(t *testing.T, s *chaos.RigSpec) (*rig.Project, map[string]any) {
	t.Helper()
	p, err := rig.Compose(s, rig.Options{BaseDir: "/work"})
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(p.YAML, &doc); err != nil {
		t.Fatalf("%v\n%s", err, p.YAML)
	}
	return p, doc
}

func svc(t *testing.T, doc map[string]any, name string) map[string]any {
	t.Helper()
	return obj(t, at(t, doc, "services", name))
}

// at walks v by map keys (string) and slice indexes (int), failing the test
// where the shape is not what the path expects.
func at(t *testing.T, v any, path ...any) any {
	t.Helper()
	for _, step := range path {
		switch k := step.(type) {
		case string:
			m, ok := v.(map[string]any)
			if !ok {
				t.Fatalf("at %q: %v is not a map", k, v)
			}
			v = m[k]
		case int:
			l, ok := v.([]any)
			if !ok || k >= len(l) {
				t.Fatalf("at [%d]: %v is not a list that long", k, v)
			}
			v = l[k]
		}
	}
	return v
}

func obj(t *testing.T, v any) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("%v is not a map", v)
	}
	return m
}

func list(t *testing.T, v any) []any {
	t.Helper()
	l, ok := v.([]any)
	if !ok {
		t.Fatalf("%v is not a list", v)
	}
	return l
}

func TestEveryComponentIsAServiceThatComesBack(t *testing.T) {
	p, doc := render(t, &chaos.RigSpec{
		Components: []string{"api", "cache", "migrate"},
		Knobs: map[string]string{
			"api.image":         "ghcr.io/x/api:1",
			"api.replicas":      "2",
			"api.http_port":     "8080",
			"api.ready_path":    "/healthz",
			"api.depends_on":    "cache:service_healthy,migrate:service_completed_successfully",
			"cache.image":       "redis:7.4",
			"cache.healthcheck": `{"test":["CMD","redis-cli","ping"],"interval":"2s","retries":5}`,
			"migrate.image":     "ghcr.io/x/migrate:1",
			"migrate.restart":   "no",
		},
		EnvOverrides: map[string]*chaos.EnvOverride{"api": {Env: map[string]string{"FEATURE": "on"}}},
	})
	api, cache, migrate := svc(t, doc, "api"), svc(t, doc, "cache"), svc(t, doc, "migrate")
	if api["restart"] != "always" || cache["restart"] != "always" || migrate["restart"] != "no" {
		t.Errorf(
			"restart: api %v, cache %v, migrate %v; want always unless the scenario says no",
			api["restart"],
			cache["restart"],
			migrate["restart"],
		)
	}
	if api["scale"] != float64(2) || at(t, api, "environment", "FEATURE") != "on" {
		t.Errorf("api = %v", api)
	}
	if at(t, api, "depends_on", "cache", "condition") != "service_healthy" ||
		at(t, api, "depends_on", "migrate", "condition") != "service_completed_successfully" {
		t.Errorf("depends_on = %v", api["depends_on"])
	}
	if ex := list(t, api["expose"]); len(ex) != 1 || ex[0] != "8080" || api["ports"] != nil {
		t.Errorf("api exposes %v, publishes %v; want 8080 exposed and nothing on a host port", ex, api["ports"])
	}
	if hc := obj(t, cache["healthcheck"]); hc["interval"] != "2s" || len(list(t, hc["test"])) != 3 {
		t.Errorf("healthcheck = %v", hc)
	}
	if c := p.Components["api"]; c.HTTPPort != 8080 || c.ReadyPath != "/healthz" {
		t.Errorf("api component = %+v", c)
	}
	if _, ok := p.Components["migrate"]; !ok || len(p.Components) != 3 {
		t.Errorf("components = %v, want one per declared component", p.Components)
	}
}

// Compose would expand $VAR in values; a scenario means them literally.
func TestDollarSignsReachTheContainerLiterally(t *testing.T) {
	p, _ := render(t, &chaos.RigSpec{
		Components:   []string{"web"},
		Knobs:        map[string]string{"web.image": "nginx", "web.command": `printf '%s' "$GREETING" > /tmp/x`},
		EnvOverrides: map[string]*chaos.EnvOverride{"web": {Env: map[string]string{"PRICE": "$5"}}},
	})
	y := string(p.YAML)
	if !strings.Contains(y, `"$$GREETING"`) || !strings.Contains(y, "$$5") ||
		strings.Contains(strings.ReplaceAll(y, "$$", ""), "$") {
		t.Errorf("every $ must be doubled for compose:\n%s", y)
	}
}

func TestCommandsAndPaths(t *testing.T) {
	_, doc := render(t, spec(map[string]string{
		"web.build": "services/web", "web.dockerfile": "Dockerfile.dev", "web.build_args": "A=1, B=two",
		"web.entrypoint": `["/app","serve"]`, "web.command": "echo hi && exec web",
		"web.volumes": "./config:/etc/web:ro,data:/var/lib/web,/abs:/abs", "web.cpu_limit": "500m", "web.cpu_request": "0.25",
	}, "web"))
	web := svc(t, doc, "web")
	b := obj(t, web["build"])
	if b["context"] != "/work/services/web" || b["dockerfile"] != "Dockerfile.dev" ||
		at(t, b, "args", "B") != "two" {
		t.Errorf("build = %v; want the context resolved against the base dir", b)
	}
	if ep := list(t, web["entrypoint"]); len(ep) != 2 || ep[1] != "serve" {
		t.Errorf("entrypoint = %v; a JSON array is the arguments themselves", ep)
	}
	if c := list(t, web["command"]); len(c) != 3 || c[0] != "/bin/sh" || c[2] != "echo hi && exec web" {
		t.Errorf("command = %v; a plain line runs in a shell", c)
	}
	vols := web["volumes"]
	first, second, third := obj(t, at(t, vols, 0)), obj(t, at(t, vols, 1)), obj(t, at(t, vols, 2))
	if first["type"] != "bind" || first["source"] != "/work/config" || first["read_only"] != true ||
		second["type"] != "volume" || second["source"] != "data" || third["source"] != "/abs" {
		t.Errorf("volumes = %v", vols)
	}
	if _, ok := obj(t, doc["volumes"])["data"]; !ok {
		t.Errorf("named volume data is not declared: %v", doc["volumes"])
	}
	res := at(t, web, "deploy", "resources")
	if at(t, res, "limits", "cpus") != "0.5" || at(t, res, "reservations", "cpus") != "0.25" {
		t.Errorf("resources = %v", res)
	}
}

func TestRefusals(t *testing.T) {
	cases := map[string]struct {
		spec *chaos.RigSpec
		want string
	}{
		"no components":      {spec(nil), "no components"},
		"duplicate":          {spec(map[string]string{"a.image": "x"}, "a", "a"), "declared twice"},
		"unsupported knob":   {spec(map[string]string{"a.image": "x", "a.tsl": "true"}, "a"), `"a.tsl" is not supported`},
		"knob of a stranger": {spec(map[string]string{"a.image": "x", "b.image": "y"}, "a"), `no component "b"`},
		"no dot":             {spec(map[string]string{"image": "x"}, "a"), "want <component>.<knob>"},
		"no image":           {spec(nil, "a"), "neither an image nor a build"},
		"both":               {spec(map[string]string{"a.image": "x", "a.build": "."}, "a"), "both an image and a build"},
		"dockerfile alone":   {spec(map[string]string{"a.image": "x", "a.dockerfile": "D"}, "a"), "without build"},
		"bad replicas":       {spec(map[string]string{"a.image": "x", "a.replicas": "two"}, "a"), "a.replicas"},
		"bad depends_on":     {spec(map[string]string{"a.image": "x", "a.depends_on": "b"}, "a"), `no component "b"`},
		"bad condition": {
			spec(map[string]string{"a.image": "x", "b.image": "y", "a.depends_on": "b:healthy"}, "a", "b"),
			`unknown condition "healthy"`,
		},
		"bad healthcheck": {
			spec(map[string]string{"a.image": "x", "a.healthcheck": `{"tests":["CMD"]}`}, "a"),
			"a.healthcheck",
		},
		"bad json command": {
			spec(map[string]string{"a.image": "x", "a.command": `["sh", 1]`}, "a"),
			"not a JSON array of strings",
		},
		"bad volume":     {spec(map[string]string{"a.image": "x", "a.volumes": "data"}, "a"), "want source:/target"},
		"bad mode":       {spec(map[string]string{"a.image": "x", "a.volumes": "d:/d:rx"}, "a"), `unknown mode "rx"`},
		"bad cpu":        {spec(map[string]string{"a.image": "x", "a.cpu_limit": "lots"}, "a"), "want CPUs"},
		"bad port":       {spec(map[string]string{"a.image": "x", "a.http_port": "70000"}, "a"), "want a port number"},
		"bad ready path": {spec(map[string]string{"a.image": "x", "a.ready_path": "ready"}, "a"), "starting with /"},
	}
	for name, c := range cases {
		_, err := rig.Compose(c.spec, rig.Options{BaseDir: "/work"})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want it to contain %q", name, err, c.want)
		}
	}
	if _, err := rig.Compose(spec(map[string]string{"a.image": "x"}, "a"), rig.Options{BaseDir: "work"}); err == nil {
		t.Error("a relative base dir was accepted")
	}
}

// A build secret is rendered as a reference and a top-level secret read from
// the environment: the variable's name is in the file, never a value.
func TestBuildSecretsReadTheEnvironment(t *testing.T) {
	_, doc := render(t, spec(map[string]string{
		"a.build": "a", "a.build_secrets": "gh_token=GH_TOKEN, npm=NPM_TOKEN",
		"b.build": "b", "b.build_secrets": "gh_token=GH_TOKEN",
		"c.image": "x",
	}, "a", "b", "c"))
	if s := list(t, at(t, svc(t, doc, "a"), "build", "secrets")); len(s) != 2 || s[0] != "gh_token" || s[1] != "npm" {
		t.Errorf("a's build secrets = %v", s)
	}
	if s := list(t, at(t, svc(t, doc, "b"), "build", "secrets")); len(s) != 1 || s[0] != "gh_token" {
		t.Errorf("b's build secrets = %v", s)
	}
	defs := obj(t, doc["secrets"])
	if at(t, defs, "gh_token", "environment") != "GH_TOKEN" || at(t, defs, "npm", "environment") != "NPM_TOKEN" ||
		len(defs) != 2 {
		t.Errorf("secrets = %v; want one entry per id, read from its variable", defs)
	}
	_, withNone := render(t, spec(map[string]string{"c.image": "x"}, "c"))
	if _, ok := withNone["secrets"]; ok {
		t.Error("a rig with no build secrets declared a top-level secrets section")
	}
}

func TestBuildSecretsRefusals(t *testing.T) {
	for name, c := range map[string]struct {
		knobs map[string]string
		want  string
	}{
		"no build":       {map[string]string{"a.image": "x", "a.build_secrets": "t=T"}, "without build"},
		"no variable":    {map[string]string{"a.build": ".", "a.build_secrets": "t"}, "want id=ENV_VAR"},
		"no id":          {map[string]string{"a.build": ".", "a.build_secrets": "=T"}, "want id=ENV_VAR"},
		"a value inline": {map[string]string{"a.build": ".", "a.build_secrets": "t=not a name"}, "want id=ENV_VAR"},
		"two variables": {
			map[string]string{"a.build": ".", "a.build_secrets": "t=A", "b.build": ".", "b.build_secrets": "t=B"},
			`secret "t" is already read from`,
		},
	} {
		comps := []string{"a"}
		if _, ok := c.knobs["b.build"]; ok {
			comps = append(comps, "b")
		}
		_, err := rig.Compose(spec(c.knobs, comps...), rig.Options{BaseDir: "/work"})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want it to contain %q", name, err, c.want)
		}
	}
}

// An empty knob is unset, as in the rigs scenarios build up from presets.
func TestEmptyKnobIsUnset(t *testing.T) {
	_, doc := render(t, spec(map[string]string{"a.image": "x", "a.replicas": ""}, "a"))
	if _, ok := svc(t, doc, "a")["scale"]; ok {
		t.Error("an empty replicas knob set scale")
	}
}

// Rendering is deterministic: the same spec gives the same bytes.
func TestRenderingIsStable(t *testing.T) {
	s := spec(map[string]string{"a.image": "x", "b.image": "y", "a.depends_on": "b", "a.volumes": "d:/d,e:/e"}, "a", "b")
	first, _ := render(t, s)
	for range 20 {
		if again, _ := render(t, s); string(again.YAML) != string(first.YAML) {
			t.Fatalf("rendering changed between runs:\n%s\n---\n%s", first.YAML, again.YAML)
		}
	}
}

// extra_ports adds the other ports a component serves beside its HTTP one,
// whichever order the knobs are applied in.
func TestExtraPortsAreExposedBesideTheHTTPPort(t *testing.T) {
	_, doc := render(t, spec(map[string]string{
		"sim.image": "x", "sim.http_port": "8080", "sim.extra_ports": "10341, 10340,8080",
	}, "sim"))
	got := list(t, svc(t, doc, "sim")["expose"])
	want := []any{"10341", "10340", "8080"}
	if len(got) != len(want) {
		t.Fatalf("expose = %v, want %v (each port once)", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("expose = %v, want %v", got, want)
		}
	}
	if _, err := rig.Compose(spec(map[string]string{"a.image": "x", "a.extra_ports": "10341,tcp"}, "a"),
		rig.Options{BaseDir: "/work"}); err == nil || !strings.Contains(err.Error(), "a.extra_ports") {
		t.Errorf("a bad extra port: %v", err)
	}
}
