// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stackrender_test

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/blairham/stack-spec/stack"

	"github.com/blairham/chaos-lab/pkg/chaos"
	"github.com/blairham/chaos-lab/sdk/go/stackrender"
)

func spec(knobs map[string]string, components ...string) *chaos.Stack {
	return &chaos.Stack{Components: components, Knobs: knobs}
}

func opts(t *testing.T) stackrender.Options {
	t.Helper()
	return stackrender.Options{BaseDir: t.TempDir(), Name: "run-1"}
}

func render(t *testing.T, s *chaos.Stack) *stackrender.Result {
	t.Helper()
	r, err := stackrender.Render(s, opts(t))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// renderErr renders s and returns the error text, failing when there is none.
func renderErr(t *testing.T, s *chaos.Stack) string {
	t.Helper()
	_, err := stackrender.Render(s, opts(t))
	if err == nil {
		t.Fatalf("rendered %v without an error", s)
	}
	return err.Error()
}

func wantErr(t *testing.T, s *chaos.Stack, want string) {
	t.Helper()
	if got := renderErr(t, s); !strings.Contains(got, want) {
		t.Errorf("err = %q, want it to contain %q", got, want)
	}
}

func svc(t *testing.T, r *stackrender.Result, name string) stack.Service {
	t.Helper()
	s, ok := r.Stack.Services[name]
	if !ok {
		t.Fatalf("no service %q in %v", name, r.Stack.Services)
	}
	return s
}

func TestStackIsNamedAndHasAServicePerComponent(t *testing.T) {
	r := render(t, &chaos.Stack{
		Components: []string{"api", "cache"},
		Knobs:      map[string]string{"api.image": "ghcr.io/x/api:1", "cache.image": "redis:7.4"},
		EnvOverrides: map[string]*chaos.EnvOverride{
			"api":      {Env: map[string]string{"FEATURE": "on"}},
			"stranger": {Env: map[string]string{"IGNORED": "1"}},
		},
	})
	if r.Stack.Name != "run-1" || len(r.Stack.Services) != 2 || len(r.Components) != 2 {
		t.Fatalf("stack %q with %v, components %v", r.Stack.Name, r.Stack.Services, r.Components)
	}
	if got := svc(t, r, "api"); got.Image != "ghcr.io/x/api:1" ||
		!reflect.DeepEqual(got.Environment, map[string]string{"FEATURE": "on"}) {
		t.Errorf("api = %+v", got)
	}
	if got := svc(t, r, "cache").Environment; got != nil {
		t.Errorf("cache environment = %v, want none", got)
	}
}

func TestBuild(t *testing.T) {
	o := opts(t)
	r, err := stackrender.Render(spec(map[string]string{
		"web.build": "services/web", "web.dockerfile": "Dockerfile.dev", "web.build_args": "A=1, B=two",
		"abs.build": filepath.Join(o.BaseDir, "services", "abs"),
	}, "web", "abs"), o)
	if err != nil {
		t.Fatal(err)
	}
	want := &stack.Build{
		Context:    "services/web",
		Dockerfile: "Dockerfile.dev",
		Args:       map[string]string{"A": "1", "B": "two"},
	}
	if got := r.Stack.Services["web"].Build; !reflect.DeepEqual(got, want) {
		t.Errorf("build = %+v, want %+v", got, want)
	}
	if got := r.Stack.Services["abs"].Build.Context; got != "services/abs" {
		t.Errorf("an absolute context under the base dir = %q, want it relative to the root", got)
	}
}

func TestCommands(t *testing.T) {
	r := render(t, spec(map[string]string{
		"web.image": "x", "web.entrypoint": `["/app","serve"]`, "web.command": "echo hi && exec web",
	}, "web"))
	web := svc(t, r, "web")
	if !reflect.DeepEqual(web.Entrypoint, &stack.Command{Args: []string{"/app", "serve"}}) {
		t.Errorf("entrypoint = %+v; a JSON array is the arguments themselves", web.Entrypoint)
	}
	if !reflect.DeepEqual(web.Command, &stack.Command{Shell: "echo hi && exec web"}) {
		t.Errorf("command = %+v; a plain line runs in a shell", web.Command)
	}
}

func TestReplicas(t *testing.T) {
	r := render(t, spec(map[string]string{"a.image": "x", "a.replicas": "2"}, "a"))
	if got := svc(t, r, "a").Replicas; got == nil || *got != 2 {
		t.Errorf("replicas = %v", got)
	}
}

func TestDependsOn(t *testing.T) {
	r := render(t, spec(map[string]string{
		"api.image":         "x",
		"api.depends_on":    "cache:service_healthy,migrate:service_completed_successfully,web:service_started,log",
		"cache.image":       "redis",
		"cache.healthcheck": `{"test":["CMD","redis-cli","ping"]}`,
		"migrate.image":     "m", "web.image": "w", "log.image": "l",
	}, "api", "cache", "migrate", "web", "log"))
	want := map[string]stack.Dependency{
		"cache":   {Condition: stack.Ready},
		"migrate": {Condition: stack.Completed},
		"web":     {Condition: stack.Started},
		"log":     {Condition: stack.Started},
	}
	if got := svc(t, r, "api").DependsOn; !reflect.DeepEqual(got, want) {
		t.Errorf("depends_on = %v, want %v", got, want)
	}
}

func TestHealthcheckIsReadiness(t *testing.T) {
	r := render(t, spec(map[string]string{
		"cache.image":       "redis",
		"cache.healthcheck": `{"test":["CMD","redis-cli","ping"],"interval":"2s","timeout":"1s","retries":5,"start_period":"30s"}`,
		"db.image":          "pg",
		"db.healthcheck":    `{"test":["CMD-SHELL","pg_isready -U $USER"]}`,
	}, "cache", "db"))
	want := &stack.Readiness{
		Exec: []string{"redis-cli", "ping"}, Interval: 2 * time.Second, Timeout: time.Second,
		Retries: 5, StartPeriod: 30 * time.Second,
	}
	if got := svc(t, r, "cache").Readiness; !reflect.DeepEqual(got, want) {
		t.Errorf("cache readiness = %+v, want %+v", got, want)
	}
	want = &stack.Readiness{Exec: []string{"/bin/sh", "-c", "pg_isready -U $USER"}}
	if got := svc(t, r, "db").Readiness; !reflect.DeepEqual(got, want) {
		t.Errorf("db readiness = %+v, want %+v", got, want)
	}
}

func TestVolumes(t *testing.T) {
	o := opts(t)
	r, err := stackrender.Render(spec(map[string]string{
		"web.image":   "x",
		"web.volumes": "./config:/etc/web:ro,data:/var/lib/web,sub/dir:/s:rw," + filepath.Join(o.BaseDir, "abs") + ":/abs",
	}, "web"), o)
	if err != nil {
		t.Fatal(err)
	}
	want := []stack.Volume{
		{Type: stack.VolumeBind, Source: "config", Target: "/etc/web", ReadOnly: true},
		{Type: stack.VolumeNamed, Source: "data", Target: "/var/lib/web"},
		{Type: stack.VolumeBind, Source: "sub/dir", Target: "/s"},
		{Type: stack.VolumeBind, Source: "abs", Target: "/abs"},
	}
	if got := r.Stack.Services["web"].Volumes; !reflect.DeepEqual(got, want) {
		t.Errorf("volumes = %+v, want %+v", got, want)
	}
}

func TestResources(t *testing.T) {
	r := render(t, spec(map[string]string{"a.image": "x", "a.cpu_limit": "500m", "a.cpu_request": "0.25"}, "a"))
	want := &stack.Resources{CPULimit: "500m", CPURequest: "0.25"}
	if got := svc(t, r, "a").Resources; !reflect.DeepEqual(got, want) {
		t.Errorf("resources = %+v, want %+v", got, want)
	}
}

// http_port is a port named http, extra_ports more ports, each once; none is
// published on the host.
func TestPorts(t *testing.T) {
	r := render(t, spec(map[string]string{
		"sim.image": "x", "sim.http_port": "8080", "sim.extra_ports": "10341, 10340,8080",
		"bare.image": "x", "bare.extra_ports": "9000",
	}, "sim", "bare"))
	want := []stack.Port{{Name: "http", Container: 8080}, {Container: 10341}, {Container: 10340}}
	if got := svc(t, r, "sim").Ports; !reflect.DeepEqual(got, want) {
		t.Errorf("sim ports = %+v, want %+v", got, want)
	}
	if got := svc(t, r, "bare").Ports; !reflect.DeepEqual(got, []stack.Port{{Container: 9000}}) {
		t.Errorf("bare ports = %+v", got)
	}
	if c := r.Components["sim"]; c.HTTPPort != 8080 {
		t.Errorf("sim component = %+v", c)
	}
	if c := r.Components["bare"]; c.HTTPPort != 0 {
		t.Errorf("bare component = %+v; extra ports are not the HTTP port", c)
	}
}

func TestReadyPathIsTheHostsOnly(t *testing.T) {
	r := render(t, spec(map[string]string{"a.image": "x", "a.http_port": "80", "a.ready_path": "/healthz"}, "a"))
	if c := r.Components["a"]; c.ReadyPath != "/healthz" {
		t.Errorf("component = %+v", c)
	}
	if got := svc(t, r, "a").Readiness; got != nil {
		t.Errorf("ready_path set the service's readiness: %+v", got)
	}
}

func TestReadinessHTTPPath(t *testing.T) {
	r := render(t, spec(map[string]string{
		"web.image": "x", "web.http_port": "8080", "web.readiness_http_path": "/ready",
		"api.image": "x", "api.depends_on": "web:service_healthy",
	}, "web", "api"))
	want := &stack.Readiness{HTTP: &stack.HTTPProbe{Port: "http", Path: "/ready"}}
	if got := svc(t, r, "web").Readiness; !reflect.DeepEqual(got, want) {
		t.Errorf("readiness = %+v, want %+v", got, want)
	}
	if r.Components["web"].ReadyPath != "" {
		t.Error("readiness_http_path set the host's ready_path")
	}
}

func TestTLSAlone(t *testing.T) {
	r := render(t, spec(map[string]string{
		"api.image": "x", "api.http_port": "8443", "api.tls": "true",
		"web.image": "x", "web.http_port": "8080",
	}, "api", "web"))
	if !r.Components["api"].TLS || r.Components["web"].TLS {
		t.Errorf("TLS = %v, %v; want only api", r.Components["api"].TLS, r.Components["web"].TLS)
	}
}

// A three-broker KRaft quorum is three components: kafka is a broker of its
// own accord, the other two by kafka_broker, and they come back in order; a
// component can opt out.
func TestKafkaBrokers(t *testing.T) {
	r := render(t, spec(map[string]string{
		"kafka.image": "apache/kafka:3.9.1", "kafka-1.image": "apache/kafka:3.9.1", "kafka-2.image": "apache/kafka:3.9.1",
		"kafka-1.kafka_broker": "true", "kafka-2.kafka_broker": "true", "api.image": "x",
	}, "kafka-2", "api", "kafka", "kafka-1"))
	if got := r.KafkaBrokers(); !reflect.DeepEqual(got, []string{"kafka", "kafka-1", "kafka-2"}) {
		t.Errorf("brokers = %v", got)
	}
	r = render(t, spec(map[string]string{"kafka.image": "x", "kafka.kafka_broker": "false"}, "kafka"))
	if got := r.KafkaBrokers(); len(got) != 0 {
		t.Errorf("an opted-out kafka is a broker: %v", got)
	}
}

func TestRestartAlwaysIsTheDefault(t *testing.T) {
	for _, v := range []string{"", "always"} {
		r := render(t, spec(map[string]string{"a.image": "x", "a.restart": v}, "a"))
		if got := svc(t, r, "a"); got.Image != "x" {
			t.Errorf("restart %q: %+v", v, got)
		}
	}
}

// An empty knob is unset, as in the stacks scenarios build up from presets.
func TestEmptyKnobIsUnset(t *testing.T) {
	r := render(t, spec(map[string]string{"a.image": "x", "a.replicas": ""}, "a"))
	if svc(t, r, "a").Replicas != nil {
		t.Error("an empty replicas knob set replicas")
	}
}

// The three things the model cannot say yet are refused, each naming its
// stack-spec issue. Each case fails if its refusal is removed.
func TestModelGapRefusals(t *testing.T) {
	t.Run("build_secrets", func(t *testing.T) {
		got := renderErr(t, spec(map[string]string{"a.build": ".", "a.build_secrets": "t=T"}, "a"))
		want := `stackrender: knob "a.build_secrets" is not supported: the stack model has no build secrets yet ` +
			"(https://github.com/blairham/stack-spec/issues/48)"
		if got != want {
			t.Errorf("err = %q\nwant  %q", got, want)
		}
	})
	t.Run("restart", func(t *testing.T) {
		for _, v := range []string{"no", "on-failure", "unless-stopped"} {
			got := renderErr(t, spec(map[string]string{"a.image": "x", "a.restart": v}, "a"))
			want := `stackrender: a.restart: "` + v + `": only always is supported, the default on every engine; ` +
				"the stack model has no one-shot services yet (https://github.com/blairham/stack-spec/issues/50)"
			if got != want {
				t.Errorf("err = %q\nwant  %q", got, want)
			}
		}
	})
	t.Run("tls with readiness_http_path", func(t *testing.T) {
		got := renderErr(t, spec(map[string]string{
			"a.image": "x", "a.http_port": "8443", "a.readiness_http_path": "/readyz", "a.tls": "true",
		}, "a"))
		want := "stackrender: a.readiness_http_path: refused beside tls: the stack model's HTTP probe has no scheme, " +
			"so it would ask an HTTPS port in plain HTTP (https://github.com/blairham/stack-spec/issues/49)"
		if got != want {
			t.Errorf("err = %q\nwant  %q", got, want)
		}
	})
}

func TestRigsRefusedKnobs(t *testing.T) {
	wantErr(t, spec(map[string]string{"a.image": "x", "a.stateful_replicas": "3"}, "a"),
		`knob "a.stateful_replicas" is not supported: declare one component per broker`)
	wantErr(t, spec(map[string]string{"a.image": "x", "a.publish_not_ready": "true"}, "a"),
		`knob "a.publish_not_ready" is not supported: every backend already resolves a container before it is ready`)
}

func TestRefusals(t *testing.T) {
	for name, c := range map[string]struct {
		spec *chaos.Stack
		want string
	}{
		"no components":    {spec(nil), "no components"},
		"duplicate":        {spec(map[string]string{"a.image": "x"}, "a", "a"), "declared twice"},
		"unsupported knob": {spec(map[string]string{"a.image": "x", "a.tsl": "true"}, "a"), `knob "a.tsl" is not supported (supported: `},
		"knob of a stranger": {
			spec(map[string]string{"a.image": "x", "b.image": "y"}, "a"),
			`knob "b.image": the scenario declares no component "b"`,
		},
		"no dot":           {spec(map[string]string{"image": "x"}, "a"), "want <component>.<knob>"},
		"no image":         {spec(nil, "a"), `component "a" has neither an image nor a build knob`},
		"both":             {spec(map[string]string{"a.image": "x", "a.build": "."}, "a"), "both an image and a build"},
		"dockerfile alone": {spec(map[string]string{"a.image": "x", "a.dockerfile": "D"}, "a"), "without build"},
		"bad replicas":     {spec(map[string]string{"a.image": "x", "a.replicas": "two"}, "a"), `a.replicas: "two"`},
		"bad depends_on": {
			spec(map[string]string{"a.image": "x", "a.depends_on": "b"}, "a"),
			`a.depends_on: the scenario declares no component "b"`,
		},
		"bad condition": {
			spec(map[string]string{"a.image": "x", "b.image": "y", "a.depends_on": "b:healthy"}, "a", "b"),
			`a.depends_on: unknown condition "healthy"`,
		},
		"healthy without readiness": {
			spec(map[string]string{"a.image": "x", "b.image": "y", "a.depends_on": "b:service_healthy"}, "a", "b"),
			`needs service "b" to declare readiness`,
		},
		"bad healthcheck json": {
			spec(map[string]string{"a.image": "x", "a.healthcheck": `{"tests":["CMD"]}`}, "a"),
			"a.healthcheck: want compose's healthcheck as JSON",
		},
		"healthcheck NONE": {
			spec(map[string]string{"a.image": "x", "a.healthcheck": `{"test":["NONE"]}`}, "a"),
			`a.healthcheck: test ["NONE"]: want ["CMD", args...] or ["CMD-SHELL", line]`,
		},
		"healthcheck bare CMD": {
			spec(map[string]string{"a.image": "x", "a.healthcheck": `{"test":["CMD"]}`}, "a"),
			`a.healthcheck: test ["CMD"]`,
		},
		"healthcheck shell with two": {
			spec(map[string]string{"a.image": "x", "a.healthcheck": `{"test":["CMD-SHELL","a","b"]}`}, "a"),
			`a.healthcheck: test ["CMD-SHELL" "a" "b"]`,
		},
		"healthcheck bad interval": {
			spec(map[string]string{"a.image": "x", "a.healthcheck": `{"test":["CMD","x"],"interval":"soon"}`}, "a"),
			`a.healthcheck: interval "soon"`,
		},
		"healthcheck beside readiness_http_path": {
			spec(map[string]string{
				"a.image": "x", "a.http_port": "80", "a.readiness_http_path": "/r",
				"a.healthcheck": `{"test":["CMD","x"]}`,
			}, "a"),
			"refused beside healthcheck",
		},
		"bad json command": {
			spec(map[string]string{"a.image": "x", "a.command": `["sh", 1]`}, "a"),
			"not a JSON array of strings",
		},
		"bad volume":         {spec(map[string]string{"a.image": "x", "a.volumes": "data"}, "a"), "want source:/target"},
		"bad mode":           {spec(map[string]string{"a.image": "x", "a.volumes": "d:/d:rx"}, "a"), `unknown mode "rx"`},
		"bind outside root":  {spec(map[string]string{"a.image": "x", "a.volumes": "/etc/x:/x"}, "a"), "is outside the base directory"},
		"bind leaving root":  {spec(map[string]string{"a.image": "x", "a.volumes": "../x:/x"}, "a"), "is outside the base directory"},
		"home bind":          {spec(map[string]string{"a.image": "x", "a.volumes": "~/x:/x"}, "a"), "want a path under the base directory"},
		"remote context":     {spec(map[string]string{"a.build": "https://example.com/r.git"}, "a"), "want a path under the base directory"},
		"bad cpu":            {spec(map[string]string{"a.image": "x", "a.cpu_limit": "lots"}, "a"), "a.cpu_limit: \"lots\": want CPUs"},
		"exponent cpu":       {spec(map[string]string{"a.image": "x", "a.cpu_limit": "1e3"}, "a"), "want CPUs"},
		"request over limit": {spec(map[string]string{"a.image": "x", "a.cpu_limit": "0.5", "a.cpu_request": "1"}, "a"), "is above limit"},
		"bad port":           {spec(map[string]string{"a.image": "x", "a.http_port": "70000"}, "a"), "a.http_port: \"70000\": want a port number"},
		"bad extra port":     {spec(map[string]string{"a.image": "x", "a.extra_ports": "10341,tcp"}, "a"), "a.extra_ports"},
		"bad ready path":     {spec(map[string]string{"a.image": "x", "a.ready_path": "ready"}, "a"), "starting with /"},
		"readiness without port": {
			spec(map[string]string{"a.image": "x", "a.readiness_http_path": "/r"}, "a"),
			"readiness_http_path needs http_port",
		},
		"bad readiness path": {
			spec(map[string]string{"a.image": "x", "a.http_port": "80", "a.readiness_http_path": "r"}, "a"),
			"want a path starting",
		},
		"bad tls":          {spec(map[string]string{"a.image": "x", "a.tls": "yes please"}, "a"), "a.tls"},
		"bad kafka_broker": {spec(map[string]string{"a.image": "x", "a.kafka_broker": "sure"}, "a"), "a.kafka_broker"},
		"invalid name":     {spec(map[string]string{"A_b.image": "x"}, "A_b"), "is not a valid service name"},
		"bad env name": {
			&chaos.Stack{
				Components:   []string{"a"},
				Knobs:        map[string]string{"a.image": "x"},
				EnvOverrides: map[string]*chaos.EnvOverride{"a": {Env: map[string]string{"1BAD": "x"}}},
			},
			"is not a valid environment variable name",
		},
	} {
		t.Run(name, func(t *testing.T) { wantErr(t, c.spec, c.want) })
	}
}

func TestOptionsAreRequired(t *testing.T) {
	s := spec(map[string]string{"a.image": "x"}, "a")
	if _, err := stackrender.Render(s, stackrender.Options{BaseDir: "work", Name: "r"}); err == nil ||
		!strings.Contains(err.Error(), "is not absolute") {
		t.Errorf("a relative base dir: %v", err)
	}
	if _, err := stackrender.Render(s, stackrender.Options{BaseDir: t.TempDir()}); err == nil ||
		!strings.Contains(err.Error(), "needs a name") {
		t.Errorf("no name: %v", err)
	}
}

// Rendering is deterministic: the same spec gives the same stack.
func TestRenderingIsStable(t *testing.T) {
	s := spec(map[string]string{
		"a.image": "x", "b.image": "y", "a.depends_on": "b", "a.volumes": "d:/d,e:/e", "a.extra_ports": "1,2,3",
	}, "a", "b")
	o := opts(t)
	first, err := stackrender.Render(s, o)
	if err != nil {
		t.Fatal(err)
	}
	for range 20 {
		again, err := stackrender.Render(s, o)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(again, first) {
			t.Fatalf("rendering changed between runs:\n%+v\n---\n%+v", first, again)
		}
	}
}

func TestOverlay(t *testing.T) {
	st := &stack.Stack{Name: "run-1", Services: map[string]stack.Service{
		"api":   {Image: "x", Environment: map[string]string{"KEEP": "1", "FEATURE": "off"}},
		"cache": {Image: "redis"},
	}}
	err := stackrender.Overlay(st, &chaos.Stack{EnvOverrides: map[string]*chaos.EnvOverride{
		"api":   {Env: map[string]string{"FEATURE": "on"}},
		"cache": {Env: map[string]string{"MAXMEM": "64mb"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if got := st.Services["api"].Environment; !reflect.DeepEqual(got, map[string]string{"KEEP": "1", "FEATURE": "on"}) {
		t.Errorf("api environment = %v", got)
	}
	if got := st.Services["cache"].Environment; !reflect.DeepEqual(got, map[string]string{"MAXMEM": "64mb"}) {
		t.Errorf("cache environment = %v", got)
	}
}

func TestOverlayRefusals(t *testing.T) {
	base := func() *stack.Stack {
		return &stack.Stack{Services: map[string]stack.Service{
			"api": {Image: "x", Secrets: map[string]stack.SecretRef{"TOKEN": {Ref: "t"}}},
		}}
	}
	for name, c := range map[string]struct {
		s    *chaos.Stack
		want string
	}{
		"knobs": {
			&chaos.Stack{Knobs: map[string]string{"api.replicas": "2"}},
			"stackrender: knobs do not apply to a stack file; say it in the file (knobs: api.replicas)",
		},
		"stranger": {
			&chaos.Stack{EnvOverrides: map[string]*chaos.EnvOverride{"web": {Env: map[string]string{"A": "1"}}}},
			`stackrender: an environment override names service "web", which the stack file does not have`,
		},
		"over a secret": {
			&chaos.Stack{EnvOverrides: map[string]*chaos.EnvOverride{"api": {Env: map[string]string{"TOKEN": "plain"}}}},
			`"TOKEN" is set both as a secret and in environment`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			err := stackrender.Overlay(base(), c.s)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want %q", err, c.want)
			}
		})
	}
}

// Overlay writes a copy of each environment it changes, so a map two
// services share in the loaded stack is not changed for both.
func TestOverlayDoesNotShareMaps(t *testing.T) {
	shared := map[string]string{"A": "1"}
	st := &stack.Stack{Services: map[string]stack.Service{
		"a": {Image: "x", Environment: shared},
		"b": {Image: "x", Environment: shared},
	}}
	if err := stackrender.Overlay(st, &chaos.Stack{EnvOverrides: map[string]*chaos.EnvOverride{
		"a": {Env: map[string]string{"B": "2"}},
	}}); err != nil {
		t.Fatal(err)
	}
	if _, ok := st.Services["b"].Environment["B"]; ok {
		t.Error("an override for a reached b through a shared map")
	}
}
