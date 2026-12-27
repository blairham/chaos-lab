# chaos-lab

Run chaos and integration scenarios against environments that other tools stand up.

chaos-lab does not deploy anything. A **provider** (kind-compose, or anything that can put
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
`Scenario` gRPC service on a unix socket. For .NET, `sdk/dotnet/ChaosLab.Sdk` gives the same helpers as
the Go SDK (see its README and `examples/scenarios/dotnet`, which `make examples-dotnet` installs).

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

### Getting providers from the registry

The published providers (kind-compose and k3s) are signed plugins on `ghcr.io/blairham`, so you
install neither by hand. Name the ones a project uses in its `chaos-lab.yaml`:

```yaml
requires:
  providers:
    chaos-lab/provider/kind-compose: "~> 0.7"
    chaos-lab/provider/k3s: "~> 0.1"
```

On first use chaos-lab resolves each to the newest version the range allows, verifies its signature,
downloads it and pins it in `chaos-lab.lock` beside the config. Commit the lock. Then every run uses
exactly the pinned build, and in CI (`CI` set) a provider the lock lacks is an error, not a download.
Downloads live in `~/.local/share/plugin-registry/plugins/` (`$XDG_DATA_HOME` moves it), the store
every plugin-registry tool shares, each at a path that names it, such as
`blairham/chaos-lab-provider/k3s/0.1.0/k3s-provider`; `chaos-lab providers path <address>` prints one.

```sh
chaos-lab init                     # pin and fetch everything now (-locked: change nothing)
chaos-lab update                   # move pins to the newest versions their ranges allow
chaos-lab providers list           # required, locked, cached, overridden
chaos-lab providers search kafka   # the plugin index
chaos-lab providers describe k3s   # start it and print what it can do
chaos-lab dev link chaos-lab/provider/k3s ../k3s-provider   # run a local build instead
```

This is how Terraform installs providers, down to the undeclared ones: a provider a mode or
`-provider` names without `requires.providers` listing it is taken from the plugin dir if it is
there, and otherwise fetched at its newest version as `blairham/chaos-lab/provider/<name>` and pinned
in the lock all the same (`requires.providers` holds it to a range; `update` moves it). Nothing is
looked up on `PATH`, so no provider is installed with Homebrew; to run a local build, `chaos-lab dev
link` it. The registry itself is [blairham/plugin-registry](https://github.com/blairham/plugin-registry).

### When chaos-lab is killed

A plugin outlives a host that dies without shutting it down (`kill -9`, the OOM killer, a closed
terminal) only until it notices: every plugin served through the SDKs (`scenario.Serve`,
`provider.Serve`, `extension.Serve`, the `chaos-lab-exec-scenario` bridge and the .NET SDK) checks
its parent every 250ms, and once the host is gone it cancels its calls in flight and exits. A
provider that holds environments implements `provider.Abandoner` to tear them down first, since
chaos-lab will not call Teardown:

```go
func (p *myProvider) Abandon(ctx context.Context) {
	for _, id := range p.held() {
		_ = p.Teardown(ctx, &provider.TeardownRequest{RunId: id}, nopProgress{})
	}
}
```

Other cleanup goes in `hostwatch.OnGone` (Go) or `HostWatch.OnGone` (.NET). A plugin that calls
go-plugin's `Serve` itself calls `hostwatch.Start()` first. On SIGINT or SIGTERM, chaos-lab stops
its plugins itself: mid-run it cancels the run and tears the environment down first.

The other way round, a provider that dies during a run ends it at once as an `ERROR` (exit 1), with how
it exited: the environment was lost, so the run says nothing about the scenario.

Without a provider, `-attach` runs against something that already exists, described by flags or by
an `-environment` YAML file.

## Run modes

Tell chaos-lab **how** to run, never the details. A mode is a name in the config that maps to a
provider and its options; the provider does everything behind it (the cluster, AWS stand-ins or real
AWS, the app, teardown). chaos-lab never interprets a mode's name or its options.

```yaml
# ./chaos-lab.yaml (see examples/chaos-lab.yaml)
default-mode: local
modes:
  local:     { provider: kind-compose, options: { target: kind } }
  remote:    { provider: kind-compose, options: { context: dev-eks } }
  container: { provider: k3s }
```

```sh
chaos-lab modes                                   # each mode, its provider, and whether that is found
chaos-lab run -s HardKillRecovery -mode remote    # or no -mode: the default-mode
chaos-lab run -s HardKillRecovery -mode local -mode-opt target=kind-ci
chaos-lab history -coverage -by-mode              # same scenario, same verdict in every mode?
```

A scenario's result must not depend on the mode. `-parity` checks that against a file naming the modes,
the scenarios and any known difference with its reason, and exits 2 unless every scenario passed in
every mode: a failure, a skip, a lost environment or a missing run in one mode is a difference, and so
is a skip in all of them. `-from` reads histories from other machines as one:

```sh
chaos-lab history -coverage -by-mode -parity=test/parity/parity.yaml -from=container.jsonl -from=local.jsonl -from=remote.jsonl
```

The [Parity workflow](.github/workflows/parity.yml) does this weekly, with the released providers, in
`container`, `local` and `remote` mode; its files are in [test/parity](test/parity).

The config is the first of: `-config <path>`, `$CHAOS_LAB_CONFIG`, `./chaos-lab.yaml`, and
`$XDG_CONFIG_HOME/chaos-lab/config.yaml` (`~/.config` when unset). A path you name must exist.

- `-mode` conflicts with `-provider` and `-provider-opt`: it is an error, never a silent override.
  `-mode-opt key=value` overrides one of the mode's options for a run.
- `-provider` or `-attach` without `-mode` is the explicit form; it never reads the config, so the
  default-mode does not apply.
- An unknown mode, a provider that is not found, or a malformed config (an unknown key, a mode with
  no provider, a default-mode that is not a mode) is an error and exits 1.
- Each run records its mode beside its backend in `~/.chaos-lab/history.jsonl`.

## Remote clusters

chaos-lab runs on your machine or in CI and reaches the cluster through its API server, with your
kubeconfig's credentials (on EKS, your IAM role). It installs nothing there.

```sh
chaos-lab run -s CPUStressStaysReady --set component=api \
  -attach -context my-eks -namespace shop -component api=app=api -port api=8080 \
  -prometheus monitoring/prometheus-server:80
```

- [docs/remote-rbac.yaml](docs/remote-rbac.yaml) is the role it needs, limited to the namespace under
  test and Prometheus's.
- **Container CPU and memory** come from a Prometheus already in the cluster, named with `-prometheus`.
  Without one, or one that has none of the environment's containers, scenarios that need them are
  skipped. Inside a vcluster, use the host's Prometheus through a relay pod in the vcluster
  ([an example](internal/kubetarget/testdata/prometheus-relay.yaml)).
- **Kafka and Redis** are whatever the environment names: `-endpoint kafka=<servers>` and
  `-endpoint redis=<host:port>` (Amazon MSK and ElastiCache, or stand-ins at the same names), or
  `<namespace>/<service>:<port>` for one in the cluster, reached by port-forward. TLS and credentials
  are endpoint keys beside them (`kafka.tls`, `kafka.username`, `redis.password`, ...; listed in
  [AGENTS.md](AGENTS.md)). A stand-in whose brokers advertise AWS names only the cluster's DNS answers
  takes `kafka.broker_map=<advertised host>=<namespace>/<service>,...`, and is then reached at those names. Scenarios that need one are skipped when it does not answer.
- **Network, stress and disk faults** need Chaos Mesh already in the cluster. Without it they are
  skipped, and HardKill deletes pods instead of killing their containers.

## Install

```sh
brew install blairham/tap/chaos-lab   # chaos-lab and chaos-lab-exec-scenario; a bottle, --build-from-source works too
                                      # providers come from the registry (see Providers), not brew
make install                          # or from a checkout, into $(go env GOPATH)/bin
```

Either way `chaoslab` is installed too, and runs `chaos-lab`.

Releases are signed; [SECURITY.md](SECURITY.md) shows how to verify one.

See [AGENTS.md](AGENTS.md) for the design, [CONTRIBUTING.md](CONTRIBUTING.md) before opening a pull
request, and [SECURITY.md](SECURITY.md) for what chaos-lab can touch.

## License

Apache-2.0. See [LICENSE](LICENSE) and [NOTICE](NOTICE).
