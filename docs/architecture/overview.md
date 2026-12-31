# Architecture

```
                 backends.yaml ──> stack-spec Resolve ──> cluster-providers runtime
                                                            │ cluster (kind, k3s, eks, existing)
                                                            │ + vcluster + add-ons (plugins)
chaos-lab (host) ── in process ── internal/environment ─────┤
                                                            └ stack engine (k8s-rigging plugin)
                 ──go-plugin──> *-scenario     Scenario: List / Describe / Run
                 ──go-plugin──> *-extension    Extension: named ops + capabilities
      ▲ serves Target on a per-run unix socket ──┘ (the scenario dials it)
```

chaos-lab hosts two kinds of plugin of its own, scenarios and extensions, launched through
plugin-registry's shared host as the protocol families [`pkg/chaos`](../../pkg/chaos) declares. The
wire is [`chaos.proto`](../../pkg/chaos/chaos.proto). Environments are not plugins of chaos-lab's:
`internal/environment` resolves a backend from `backends.yaml` with
[stack-spec](https://github.com/blairham/stack-spec), brings it up with the
[cluster-providers](https://github.com/blairham/cluster-providers) runtime (whose providers, add-ons
and engines may themselves be registry plugins), and builds the descriptor the Target needs.

## A run

1. Find the scenario across the loaded `*-scenario` plugins.
2. **Gate before provisioning**: a required capability that neither the Target's built-ins, the
   extensions, nor the backend's add-ons can offer is a SKIP, and nothing is stood up.
3. Get an environment descriptor. Either bring the backend up (the cluster, the vcluster, the add-ons),
   deploy the stack with the engine and describe it, with Teardown armed first so a failed or
   interrupted run is still torn down; or attach, with `-attach-name` through the engine, or with the
   flags and `-environment` file.
4. Build the Kubernetes Target from the descriptor alone, and wrap it with extension routing.
5. **Gate again** on what the environment actually offers. An attached run has no promise to check in
   step 2, so what the Target detects (Chaos Mesh, Prometheus, Kafka, Redis) is decided here.
6. Serve the Target on a unix socket in a `0700` directory, run the scenario, and collect the verdict.
7. Record it in `~/.chaos-lab/history.jsonl`, with the backend name and the lock's pins, and tear down
   what this run created: the stack, the add-ons it installed, and the cluster only when it made it.

## Verdicts and exit codes

The first verdict is final; a later one with a different status makes the run a FAIL. A stream with
no verdict, an unset status, and a scenario plugin that crashes mid-run are each a FAIL. An
environment that cannot be brought up, deployed or described is a run that could not start: it says
nothing about the scenario, tears down what it made, and records no verdict.

`chaos-lab run` exits 0 for PASS (and SKIP unless `-fail-on-skip`), 1 for FAIL, an unknown status,
or a run that could not start, and 2 for SKIP with `-fail-on-skip`.

## Rules the design keeps

- **The host is domain-free.** `chaos.proto` and `internal/` carry no domain nouns: domain meaning
  lives in scenarios, SDK helpers and extensions. Capabilities are free-form strings the host compares
  and never interprets.
- **The wire only grows.** Every field and enum number of proto package `chaoslab` stays, so plugins
  built against earlier versions decode unchanged. A removed message's name is retired, never reused,
  and `pkg/chaos`'s `TestSharedWireOnlyGrows` fails when a shared field changes number or type.
- **A run removes only what it created.** The stack it deployed, the add-ons it installed, and the
  cluster only when it made it; an attached run removes nothing.
- **A Target advertises a capability only if the conformance suite passes for it on that backend.**
  `internal/targettest` is that suite.
- **Never touch what a run did not name.** Every run names its kube context; a per-pod primitive checks
  the pod belongs to the component before it acts; Chaos Mesh selectors are pinned to the environment's
  namespaces.
- **No orphaned plugins.** Every plugin watches its host and exits within 30s of it going, after its
  calls in flight return. chaos-lab stops its plugins on SIGINT and SIGTERM.

## Packages

| Package | What it does |
| --- | --- |
| `cmd/chaos-lab` | `main`, one line |
| `cmd/chaos-lab-exec-scenario` | a thin `main` over `pkg/bridge` |
| `pkg/bridge` | the bridge that fronts a non-Go scenario as a plugin; the child speaks plain gRPC on a unix socket. A binary that embeds the host can be its own bridge (`ServeIfRequested`, `host.BridgeSelf`) |
| `command` | the CLI: one type and file per command, the config file, and the plugin registry's shared commands |
| `pkg/chaos` | **the contract**: `chaos.proto`, the generated stubs, the capability names and the handshakes; imports nothing else from this repo |
| `sdk/go/scenario` | the Go SDK for scenario authors |
| `sdk/go/extension` | `Serve` for an extension plugin |
| `sdk/go/hostwatch` | the parent watch every plugin runs |
| `sdk/go/stackrender` | renders a declared environment (`Stack`) into a stack-spec stack; the only place knobs get their meaning |
| `sdk/dotnet/ChaosLab.Sdk` | the .NET SDK for scenario authors |
| `pkg/host` | plugin discovery, the per-run Target socket, extension routing, and the runner; public, so another tool can embed it |
| `internal/environment` | backends from `backends.yaml`, brought up through the cluster-providers runtime, deployed with a stack engine, described, and torn down |
| `internal/kubetarget` | the Target every run drives: Kubernetes primitives over client-go, built from a descriptor alone |
| `internal/targettest` | the conformance suite every Target must pass |
| `pkg/runstore` | the run history |
| `internal/logging` | `--log-level` and `CHAOS_LAB_LOG_LEVEL`, inherited by every plugin |
| `internal/hostdeath` | tests only: kill a host mid-run and check every plugin process is gone |

The full design record, with the reasons behind each of these, is [AGENTS.md](../../AGENTS.md).
