# chaos-lab

[![CI](https://github.com/blairham/chaos-lab/actions/workflows/ci.yml/badge.svg)](https://github.com/blairham/chaos-lab/actions/workflows/ci.yml)
[![CodeQL](https://github.com/blairham/chaos-lab/actions/workflows/codeql.yml/badge.svg)](https://github.com/blairham/chaos-lab/actions/workflows/codeql.yml)
[![OpenSSF Scorecard](https://api.securityscorecards.dev/projects/github.com/blairham/chaos-lab/badge)](https://scorecard.dev/viewer/?uri=github.com/blairham/chaos-lab)
[![Go Reference](https://pkg.go.dev/badge/github.com/blairham/chaos-lab/sdk/go/scenario.svg)](https://pkg.go.dev/github.com/blairham/chaos-lab/sdk/go/scenario)
[![Go version](https://img.shields.io/github/go-mod/go-version/blairham/chaos-lab)](go.mod)
[![License: Apache-2.0](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)

**chaos-lab** runs chaos and integration scenarios against Kubernetes environments. It brings an
environment up from a **backend** in `backends.yaml` (a kind, k3s or EKS cluster, or one that already
exists, with a vcluster and add-ons such as Chaos Mesh and Prometheus) through the shared
[cluster-providers](https://github.com/blairham/cluster-providers) runtime, and deploys the
scenario's stack with a [stack-spec](https://github.com/blairham/stack-spec) engine. Then it kills
pods, scales controllers, injects Chaos Mesh faults, reads logs and metrics, makes HTTP requests and
execs into containers, runs your **scenario** to a PASS, FAIL or SKIP verdict, and removes what it
created. It can also attach to an environment that already exists and change nothing.

## Why

A recovery path that is never exercised is a guess: a service that reconnects after its dependency
comes back, a pod that becomes ready again after a kill, a component that degrades instead of falling
over. chaos-lab turns those checks into programs, written in Go or .NET, that run the same way
against a kind cluster on a laptop, a container in CI, or a real cluster through its API server.

It keeps the parts apart so each can change on its own. Scenarios are plugins and never know how the
environment was made. Environments are backends any stack-spec tool reads, so chaos-lab has no
cluster code of its own. The host between them implements every fault and observation against plain
Kubernetes, with no domain nouns of its own. A scenario declares the capabilities it needs
(`chaos-mesh`, `kafka-admin`, `container-usage`, ...). An environment that cannot offer one gives a
SKIP with the reason, never a silent pass. A run names its kube context explicitly: the current
context is never a fallback.

## What works

| | |
|---|---|
| Faults | hard kill (Chaos Mesh container-kill, or a grace-0 delete of a pod with a controller), pod delete, graceful stop, scale, file wipes, and Chaos Mesh's PodChaos, NetworkChaos, StressChaos, IOChaos, DNSChaos, HTTPChaos and TimeChaos scoped to a component |
| Observations | pod status, UIDs and restarts, readiness, log lines, crash loops, HTTP requests and readiness (HTTP or HTTPS), exec, `/metrics` scraping, container CPU and memory from Prometheus |
| Data stores | Kafka (produce, consume, topics; TLS, SCRAM, PLAIN and MSK IAM) and Redis (standalone or cluster mode), in the cluster by port-forward or at their real addresses |
| Scenarios | Go and .NET SDKs; any other language through the `chaos-lab-exec-scenario` bridge; a scenario can declare its whole environment (a `Stack`) |
| Environments | backends in `backends.yaml`: kind, k3s, EKS or an existing cluster, a vcluster per run, the `chaosmesh` and `prometheus` add-ons and the `k8s-rigging` engine as signed plugins pinned in `chaos-lab.lock`; `-attach` to an environment that already exists |
| Runs | a history of every run, coverage, and a parity check across backends |

## Quick start

```sh
brew install blairham/tap/chaos-lab   # chaos-lab and chaos-lab-exec-scenario; a bottle, --build-from-source works too
make install                          # or from a checkout, into $(go env GOPATH)/bin
```

Either way `chaoslab` is installed too, and runs `chaos-lab`. Releases are signed;
[SECURITY.md](SECURITY.md#verifying-a-release) shows how to verify one.

From a checkout, build the example scenarios and run one on a kind cluster chaos-lab makes and
deletes itself:

```sh
make build examples                # the binaries, and the Go examples into bin/plugins/
./build/chaos-lab list             # the scenarios the plugins serve, and what each requires
./build/chaos-lab init             # pin the plugins the default backends need, in chaos-lab.lock
./build/chaos-lab run -s HardKillRecovery -stack stack.yaml --set component=web
```

With no `backends.yaml`, the backend is a kind cluster. Write one to name others (`-backend
<name>`); [examples/backends.yaml](examples/backends.yaml) has kind, k3s, and an existing cluster with
a vcluster per run, and a backend can be a docker daemon, with the stack run as a compose project
(`cluster: {provider: docker}`, `engine: docker-compose`). To run against a Deployment you already have, without creating or removing
anything:

```sh
./build/chaos-lab run -s HardKillRecovery --set component=api \
  -attach -context kind-dev -namespace shop -component api=app=api -port api=8080
```

[Getting started](docs/getting-started.md) walks through both. Coming from chaos-lab before v0.14.0
(`-mode`, `-provider`)? Read [Migrating from providers](docs/migrating-from-providers.md).

## How it runs

```
chaos-lab (host) ── backends.yaml ─> cluster-providers runtime: cluster, vcluster, add-ons
                                   └> stack engine: deploys the stack, describes it
                 ──go-plugin──> *-scenario     Scenario: List / Describe / Run
                 ──go-plugin──> *-extension    Extension: named ops + capabilities
      ▲ serves Target on a per-run unix socket ──┘ (the scenario dials it)
```

A run:

1. finds the scenario across the `*-scenario` plugins in the plugin dir;
2. **gates before provisioning**: a required capability that nothing could offer is a SKIP, and
   nothing is stood up;
3. brings the backend up and deploys the stack with Teardown armed first, then builds an environment
   descriptor from what the engine reports. With `-attach`, it takes the descriptor from flags, an
   `-environment` file, or `-attach-name`;
4. builds the Kubernetes Target from that descriptor alone, and **gates again** on what the
   environment actually offers;
5. serves the Target on a unix socket in a `0700` directory, runs the scenario, and records the
   verdict in `~/.chaos-lab/history.jsonl`;
6. removes what it created, unless `-keep`: the stack, the add-ons it installed, and the cluster only
   if it made it.

Every plugin watches its host and exits when the host is gone, so a killed run leaves no plugin
processes behind. The design is in [Architecture](docs/architecture/overview.md).

## Documentation

| | |
|---|---|
| [Getting started](docs/getting-started.md) | scenarios built, a run on a kind cluster chaos-lab makes, a run attached to one you made, a SKIP, the history, and the same run on a docker daemon |
| [Backends](docs/reference/backends.md) | `backends.yaml`, providers, add-ons and the engine, overrides, what a run makes and removes |
| [Environments](docs/reference/environment.md) | the descriptor, the `-attach` flags and `-environment` file, endpoints, Kafka and Redis settings, remote clusters |
| [Configuration](docs/reference/config.md) | `chaos-lab.yaml`, plugins and the lock, history, coverage and parity |
| [Writing scenarios](docs/reference/scenarios.md) | the Go SDK, declared environments, other languages |
| [Migrating from providers](docs/migrating-from-providers.md) | from `-mode` and `-provider` (before v0.14.0) to backends |
| [remote-rbac.yaml](docs/remote-rbac.yaml) | the role chaos-lab needs on a remote cluster |
| [Architecture](docs/architecture/overview.md) | the run, verdicts, the rules the design keeps, and the packages |
| [Docs index](docs/README.md) | everything above, by kind |

### Known gaps

- Soak runs ([#9](https://github.com/blairham/chaos-lab/issues/9)).
- Scenario SDKs exist for Go and .NET only; Node and Python scenarios run through the bridge but have
  no SDK yet ([#8](https://github.com/blairham/chaos-lab/issues/8)).
- On a docker backend, `metrics-scrape` ([#127](https://github.com/blairham/chaos-lab/issues/127)) and
  the Kafka and Redis primitives ([#128](https://github.com/blairham/chaos-lab/issues/128)) are not
  offered yet.
- No add-on provides Redis and Kafka stand-ins yet ([#119](https://github.com/blairham/chaos-lab/issues/119)).
- Remote clusters are tested on kind with only the [remote role](docs/remote-rbac.yaml); chaos-lab has
  not yet been run on EKS itself.
- IOChaos is refused on arm64 nodes: Chaos Mesh's arm64 chaos-daemon images, through 2.8.9, ship an
  x86-64 `toda`.
- With `-attach` and flags alone, a component's readiness path is `/ready`; only an `-environment`
  file can name another.
- Open feature requests: `-dry-run` ([#93](https://github.com/blairham/chaos-lab/issues/93)),
  `-no-inject` ([#94](https://github.com/blairham/chaos-lab/issues/94)), printing a scenario's
  declared environment ([#95](https://github.com/blairham/chaos-lab/issues/95)), in-cluster runs
  ([#96](https://github.com/blairham/chaos-lab/issues/96)), the run engine as a public Go package
  ([#91](https://github.com/blairham/chaos-lab/issues/91), [#92](https://github.com/blairham/chaos-lab/issues/92)),
  and an embeddable bridge ([#97](https://github.com/blairham/chaos-lab/issues/97)).

## Tests

```sh
go test -race ./...
```

No cluster needed. `internal/targettest` is the conformance suite every Target must pass, and a
Target advertises a capability only if the suite passes for it on that backend.
`internal/hostdeath` kills a host mid-run and checks every plugin process is gone. `make integration`
runs the Target's primitives, the conformance suite and the Kafka and Redis primitives on a kind
cluster it creates and deletes (`IT_CHAOS_MESH=1` and `IT_VCLUSTER=1` add Chaos Mesh and a vcluster),
as CI's integration workflow does; `make test-dotnet` runs the .NET SDK's tests.

## Contributing

Contributions are welcome: read [CONTRIBUTING.md](CONTRIBUTING.md) first. Contributions require a
signed [CLA](CLA.md), and this project follows a [Code of Conduct](CODE_OF_CONDUCT.md).

## Security

Report vulnerabilities privately, never in a public issue: see [SECURITY.md](SECURITY.md), which
also says what chaos-lab can do to a cluster and which plugins it runs. Releases are signed with
cosign; see [Verifying a release](SECURITY.md#verifying-a-release).

## License

[Apache License 2.0](LICENSE). See [NOTICE](NOTICE).
