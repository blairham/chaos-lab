# Architecture

```
chaos-lab (host) ──go-plugin──> *-provider     Environment: Provision / Attach / Teardown
                 ──go-plugin──> *-scenario     Scenario: List / Describe / Run
                 ──go-plugin──> *-extension    Extension: named ops + capabilities
      ▲ serves Target on a per-run unix socket ──┘ (the scenario dials it)
```

chaos-lab is a host for three kinds of plugin, launched through plugin-registry's shared host as the
protocol families [`pkg/chaos`](../../pkg/chaos) declares. The wire is
[`chaos.proto`](../../pkg/chaos/chaos.proto).

## A run

1. Find the scenario across the loaded `*-scenario` plugins.
2. **Gate before provisioning**: a required capability that neither the Target's built-ins, the
   extensions, nor the provider's promise can offer is a SKIP, and nothing is stood up.
3. Get an environment descriptor: `Provision` (with Teardown armed first, so a failed or interrupted
   provision is still torn down), or `Attach`, or the flags and `-environment` file.
4. Build the Kubernetes Target from the descriptor alone, and wrap it with extension routing.
5. **Gate again** on what the environment actually offers. An attached run has no promise to check in
   step 2, so what the Target detects (Chaos Mesh, Prometheus, Kafka, Redis) is decided here.
6. Serve the Target on a unix socket in a `0700` directory, run the scenario, and collect the verdict.
7. Record it in `~/.chaos-lab/history.jsonl`, with the backend, the mode and the lock's pins, and tear
   down what was provisioned.

## Verdicts and exit codes

The first verdict is final; a later one with a different status makes the run a FAIL. A stream with
no verdict, an unset status, and a scenario plugin that crashes mid-run are each a FAIL. A provider
that dies mid-run is an **ERROR**: the run stops at once and says nothing about the scenario.

`chaos-lab run` exits 0 for PASS (and SKIP unless `-fail-on-skip`), 1 for FAIL, ERROR, an unknown
status, or a run that could not start, and 2 for SKIP with `-fail-on-skip`.

## Rules the design keeps

- **The host is domain-free.** `chaos.proto` and `internal/` carry no domain nouns: domain meaning
  lives in scenarios, SDK helpers and extensions. Capabilities are free-form strings the host compares
  and never interprets.
- **The wire is frozen.** Every field and enum number of proto package `chaoslab` stays, so plugins
  built against earlier versions decode unchanged.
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
| `cmd/chaos-lab-exec-scenario` | the bridge that fronts a non-Go scenario as a plugin; the child speaks plain gRPC on a unix socket |
| `command` | the CLI: one type and file per command, the config file, and the plugin registry's shared commands |
| `pkg/chaos` | **the contract**: `chaos.proto`, the generated stubs, the capability names and the handshakes; imports nothing else from this repo |
| `sdk/go/scenario` | the Go SDK for scenario authors |
| `sdk/go/provider` | the Go SDK for provider authors |
| `sdk/go/extension` | `Serve` for an extension plugin |
| `sdk/go/hostwatch` | the parent watch every plugin runs |
| `sdk/go/rig` | renders a declared environment (`RigSpec`) into a compose project; the only place knobs get their meaning |
| `sdk/dotnet/ChaosLab.Sdk` | the .NET SDK for scenario authors |
| `internal/host` | plugin discovery, the per-run Target socket, extension routing, the provider client, and the runner |
| `internal/kubetarget` | the Target every run drives: Kubernetes primitives over client-go, built from a descriptor alone |
| `internal/targettest` | the conformance suite every Target must pass |
| `internal/runstore` | the run history |
| `internal/logging` | `--log-level` and `CHAOS_LAB_LOG_LEVEL`, inherited by every plugin |
| `internal/hostdeath` | tests only: kill a host mid-run and check every plugin process is gone |

The full design record, with the reasons behind each of these, is [AGENTS.md](../../AGENTS.md).
