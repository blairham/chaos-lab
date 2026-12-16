# chaos-lab

Run chaos and integration scenarios against environments that other tools stand up.

chaos-lab does not deploy anything. A **provider** (k5, kind-compose, or anything that can put
workloads on a cluster) stands the environment up and describes it; chaos-lab kills pods, scales
controllers, reads logs, makes HTTP requests and execs into containers against that description,
and runs your **scenario** to a PASS, FAIL or SKIP verdict.

```sh
make build examples
./build/chaos-lab list
./build/chaos-lab run -s HardKillRecovery --set component=api \
  -attach -context kind-dev -namespace shop \
  -component api=app=api -port api=8080
```

## Scenarios

A scenario is a plugin binary named `<name>-scenario`. In Go:

```go
type hardKill struct{}

func (hardKill) Name() string                     { return "HardKillRecovery" }
func (hardKill) Description() string              { return "Kill a component; it comes back ready." }
func (hardKill) Required() []scenario.Capability { return []scenario.Capability{scenario.InfraFault} }

func (hardKill) Run(ctx context.Context, t *scenario.Target) scenario.Verdict {
	comp := t.Param("component")
	if err := t.HardKill(ctx, comp); err != nil {
		return t.Fail("hard-kill: %v", err)
	}
	if !t.WaitForReady(ctx, comp, 200, time.Minute) {
		return t.Fail("%s did not recover", comp)
	}
	return t.Pass("%s recovered", comp)
}

func main() { scenario.Serve(hardKill{}) }
```

A scenario can declare its whole environment instead of naming a compose file: implement `Rig()`
with components, knobs and environment overrides, and a provider that runs compose renders it
through `sdk/go/rig` (see `examples/scenarios/go/declared`):

```go
func (s myScenario) Rig() *scenario.RigSpec {
	r := scenario.Rig("web", "cache")
	scenario.WithKnob(r, "web.image", "nginx:1.27-alpine")
	scenario.WithKnob(r, "web.depends_on", "cache:service_healthy")
	scenario.WithKnob(r, "cache.image", "redis:7.4")
	return scenario.WithEnv(r, "web", map[string]string{"GREETING": "hello"})
}
```

Scenarios in other languages run through `chaos-lab-exec-scenario`, which fronts any process that serves the
`Scenario` gRPC service on a unix socket. For C#, `sdk/csharp/ChaosLab.Sdk` gives the same helpers as
the Go SDK (see its README and `examples/scenarios/csharp`, which `make examples-csharp` installs).

## Providers

A provider is a plugin binary named `<name>-provider`. It provisions (or attaches to) an
environment and answers with a kube context, a namespace and the label selector of each component.
Write one with `sdk/go/provider`:

```go
func (p myProvider) Provision(ctx context.Context, req *provider.ProvisionRequest, pr provider.Progress) (*provider.Environment, error) {
	pr.Step("deploying " + req.GetRunId())
	// ... stand it up in a namespace named after req.RunId ...
	return &provider.Environment{
		KubeContext: "kind-dev",
		Namespace:   req.GetRunId(),
		Components: map[string]*provider.Component{
			"api": {Selector: map[string]string{"app": "api"}, HttpPort: 8080,
				WorkloadKind: "Deployment", WorkloadName: "api"},
		},
	}, nil
}

func main() { provider.Serve(myProvider{}) }
```

Then `chaos-lab run -s <scenario> -provider <name>` provisions, runs and tears down.

Without a provider, `-attach` runs against something that already exists, described by flags or by
an `-environment` YAML file.

## Install

```sh
brew install blairham/tap/chaos-lab   # chaos-lab and chaos-lab-exec-scenario; a bottle, --build-from-source works too
make install                          # or from a checkout, into $(go env GOPATH)/bin
```

Releases are signed; [SECURITY.md](SECURITY.md) shows how to verify one.

See [AGENTS.md](AGENTS.md) for the design, [CONTRIBUTING.md](CONTRIBUTING.md) before opening a pull
request, and [SECURITY.md](SECURITY.md) for what chaos-lab can touch.

## License

Apache-2.0. See [LICENSE](LICENSE) and [NOTICE](NOTICE).
