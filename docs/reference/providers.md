# Writing providers

A provider stands an environment up, describes it, and tears it down. It is a plugin binary named
`<name>-provider`, from the plugin registry or the plugin dir, never from `PATH`. Each provider lives
in its own repository; [kind-compose-provider](https://github.com/blairham/kind-compose-provider) is
one.

## The contract

With [`sdk/go/provider`](https://pkg.go.dev/github.com/blairham/chaos-lab/sdk/go/provider), implement
`Provider` and call `Serve`:

```go
type Provider interface {
	Info(ctx) (*Info, error)
	Provision(ctx, *ProvisionRequest, Progress) (*Environment, error)
	Attach(ctx, options map[string]string) (*Environment, error)
	Teardown(ctx, *TeardownRequest, Progress) error
}
```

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

Then `chaos-lab run -s <scenario> -provider <name>` provisions, runs and tears down; `-keep` leaves
the environment standing, and `-attach -provider <name>` asks the provider to describe one that
already exists.

- **A provider never sees a scenario.** It gets a `RigSpec` (component names, knobs, environment
  overrides) or a list of environment files (a stack file, a compose file) as absolute paths, and the
  opaque `-provider-opt` bag. A provider that runs compose turns a `RigSpec` into a project with
  [`sdk/go/rig`](scenarios.md#declaring-the-environment).
- **It answers with a descriptor**: an explicit kube context, a namespace, and per component a pod
  label selector, plus optionally the controller for Scale, the HTTP port, the container and the
  readiness path. Extra capabilities and named endpoints (`kafka`, `redis`, `prometheus`) go in it too.
  The fields are in [Environments](environment.md#the-descriptor).
- **`Info` promises capabilities.** A scenario needing one that neither the Target's built-ins, the
  extensions nor the provider's promise can offer is skipped before anything is provisioned.
- **Everything is named after the run id.** Teardown gets only the run id, and is called after every
  Provision, failed and interrupted ones included: it must be idempotent and safe after a zero
  provision.

How the kind-compose provider maps it:

| | kind-compose |
| --- | --- |
| Provision | `up -d` of the compose files as project `run_id` |
| selector | `kind-compose/project` + `kind-compose/service` |
| Scale | remote targets: StatefulSet for `restart: always`; on kind, bare pods, so no Scale |
| Teardown | `down -v` |

It also installs a pinned Chaos Mesh on kind clusters. chaos-lab itself installs neither Chaos Mesh
nor Prometheus.

## When a provider or chaos-lab dies

**A provider that dies during a run** ends it at once as an `ERROR` (exit 1), with how it exited: the
environment was lost, so the run says nothing about the scenario. chaos-lab does not ask the dead
process to tear down; it starts a new process of the provider, once, and asks that one, since Teardown
needs only the run id and the options.

**A chaos-lab killed without shutting down** (`kill -9`, the OOM killer, a closed terminal) cannot call
Teardown. Every plugin served through the SDKs (`scenario.Serve`, `provider.Serve`, `extension.Serve`,
the bridge and the .NET SDK) checks its parent every 250ms, and once the host is gone it cancels its
calls in flight and exits. A provider that holds environments implements `provider.Abandoner` to tear
them down first:

```go
func (p *myProvider) Abandon(ctx context.Context) {
	for _, id := range p.held() {
		_ = p.Teardown(ctx, &provider.TeardownRequest{RunId: id}, nopProgress{})
	}
}
```

Other cleanup goes in `hostwatch.OnGone` (Go) or `HostWatch.OnGone` (.NET). On SIGINT or SIGTERM,
chaos-lab stops its plugins itself: mid-run it cancels the run and tears the environment down first.

## Providers from the registry

The published providers (kind-compose and k3s) are signed plugins on `ghcr.io/blairham`, from
[plugin-registry](https://github.com/blairham/plugin-registry), so you install neither by hand. Name
the ones a project uses under `requires.providers` in its [config](config.md#providers-and-the-lock),
and the lock pins them.

Where a provider comes from, in order, the way Terraform installs providers:

1. a dev override (`chaos-lab dev link`, announced on every run);
2. the lock, for a required provider;
3. `<name>-provider` in the plugin dir;
4. the registry, for a provider the config does not require: it is taken at its newest version as
   `blairham/chaos-lab/provider/<name>`, announced, and pinned in the lock all the same
   (`requires.providers` holds it to a range; `update` moves it).

`PATH` is never searched, so no provider is installed with Homebrew or `go install`. Downloads live in
`~/.local/share/plugin-registry/plugins/` (`$XDG_DATA_HOME` moves it), the store every plugin-registry
tool shares, each at a path that names it, such as `blairham/chaos-lab-provider/k3s/0.1.0/k3s-provider`.

```sh
chaos-lab providers list           # required, locked, cached, overridden
chaos-lab providers search kafka   # the plugin index
chaos-lab providers describe k3s   # start it and print what it can do
chaos-lab providers path <address> # where a pinned one is
chaos-lab dev link chaos-lab/provider/k3s ../k3s-provider   # run a local build instead
chaos-lab cache prune              # remove downloads no lock pins
```

A provider must speak a protocol version chaos-lab knows; one that does not is refused, at resolve
time and at launch, with an error naming both sides.
