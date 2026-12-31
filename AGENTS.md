# AGENTS.md — chaos-lab

Guidance for AI coding agents (Claude Code, Cursor, Copilot, Codex, OpenCode) working in this repo.
`CLAUDE.md` imports it.

## Project Overview

chaos-lab runs chaos and integration scenarios against Kubernetes and Docker environments. Scenarios are
plugins in any language. Environments are **backends** in `backends.yaml`, resolved by
[stack-spec](https://github.com/blairham/stack-spec)'s `backends` package and brought up by the
[cluster-providers](https://github.com/blairham/cluster-providers) runtime (a cluster from a
provider, a vcluster layer, add-ons), with the scenario's stack deployed by a stack-spec engine.
chaos-lab contains no cluster code of its own. It builds a descriptor of the environment from what
the engine reports, implements every fault and observation primitive against plain Kubernetes or a Docker daemon, runs
the scenario, and removes only what the run created.

Module `github.com/blairham/chaos-lab`, Go 1.27.

## Quick Reference

| | |
| --- | --- |
| `make build` | `build/chaos-lab` and `build/chaos-lab-exec-scenario` |
| `make examples` | every Go example scenario into `bin/plugins/` (the default plugin dir) |
| `make examples-dotnet` | the .NET example scenarios into `bin/plugins/`, each behind the bridge with its manifest (dotnet; `examples-csharp` is an alias) |
| `make test-dotnet` | the .NET SDK's tests (dotnet; `dotnet.yml` runs them; `test-csharp` is an alias) |
| `make test` | `go test -race ./...` (CI runs it; locally, test the package you changed) |
| `make integration` | the kube Target's exec, WipePaths, conformance suite and Kafka and Redis primitives on a kind cluster it creates (with a small Prometheus) and deletes; `IT_CHAOS_MESH=1` installs Chaos Mesh first; `IT_VCLUSTER=1` runs it inside a vcluster on that cluster (`integration.yml` runs all three) |
| `make proto` | regenerate `pkg/chaos/*.pb.go` after editing `chaos.proto` |
| `make install` | `go install` both binaries, plus `chaoslab`, a link to `chaos-lab` |

```sh
chaos-lab list
chaos-lab init                 # pin the plugins the backends need (providers, add-ons, engine) in chaos-lab.lock
chaos-lab run -s HardKillRecovery -stack stack.yaml --set component=web               # the default backend (kind)
chaos-lab run -s HardKillRecovery -backend shared -backend-set cluster.kubeconfig=$HOME/.kube/ci
chaos-lab run -s HardKillRecovery --set component=api \
  -attach -context kind-dev -namespace shop -component api=app=api -port api=8080
chaos-lab run -s HardKillRecovery -backend local -attach -attach-name shop --set component=web
chaos-lab providers list       # required, locked, cached and dev-overridden plugins
chaos-lab history
chaos-lab history -coverage   # latest status per scenario and backend; exits 2 if one was skipped everywhere
chaos-lab history -coverage -by-mode   # the same, per backend name: the parity check
```

## Project Structure

- `cmd/chaos-lab/` — `main`, one line.
- `cmd/chaos-lab-exec-scenario/` — a thin `main` over `pkg/bridge`.
- `pkg/bridge/` — the bridge that fronts a non-Go scenario (Node, Python, .NET) as a go-plugin
  plugin; the child speaks plain gRPC on a unix socket. `Serve` takes the caller's slog handler.
  A binary that embeds the host is its own bridge (#97): it calls `bridge.ServeIfRequested` first
  thing in `main` (it serves when the scenario handshake cookie is set and a manifest resolves) and
  `Manager.SetBridge(host.BridgeSelf)`; a copy of it installed as `<name>-scenario` beside a
  manifest serves that manifest too. `$CHAOSLAB_BRIDGE` wins over `SetBridge`.
- `command/` — the CLI: one type and file per command (`list`, `run`, `history`, `version`), plus the
  plugin registry's shared commands (`registry.go`; see *Plugins from the registry*), on
  `hashicorp/cli` + `jessevdk/go-flags`. `config.go` reads the config file (`mirrors`, `trust`) and
  turns the keys removed in v0.14.0 (`modes`, `default-mode`, `requires`) into a migration error
  with a `backends.yaml` written out. Single-dash long options are rewritten to double-dash before
  parsing (`normalizeFlags`). `command_test.go` fails when an option is missing from its command's
  help.
- `pkg/chaos/` — **the contract**: `chaos.proto`, the generated stubs, and the go-plugin handshakes
  for the two plugin kinds (scenario, extension). Imports nothing else from this repo.
- `pkg/exposition/` — the Prometheus text exposition parser behind PodMetric, public so a Target
  outside this module answers PodMetric the same way: `Select` returns the matching series and
  whether the metric is exposed at all; `Options.Lenient` skips malformed lines instead of failing
  (#147). The kube Target reads strictly.
  `wire_test.go` pins the shared wire (`testdata/shared-wire.golden`; see *The domain-free host*).
- `sdk/go/scenario/` — Go SDK for scenario authors.
- `sdk/go/extension/` — `Serve` for an extension plugin.
- `sdk/go/hostwatch/` — the parent watch every plugin runs (see *Plugin lifetime*); the serve helpers
  and the bridge start it.
- `sdk/go/stackrender/` — renders the environment a scenario declares (a `Stack`) into a stack-spec
  `*stack.Stack` (`github.com/blairham/stack-spec`), plus a `Component` per service for what the
  model cannot say (ready path, HTTP port, TLS, Kafka broker). The only place knobs get their
  meaning. `Overlay` applies env overrides onto a loaded stack file. Refuses what the model cannot
  say yet: `build_secrets` (stack-spec#48), `tls` with `readiness_http_path` (#49), and `restart`
  other than `always` (#50). Paths are rendered relative to `BaseDir`, the stack's root.
- `internal/environment/` — backends: `runtime.go` resolves one from `backends.yaml` (project over
  user, then `-backend-set` and `CHAOS_LAB_SET` through `backends.Override`) against the compiled-in
  providers (`kind`, `existing`, `docker`) and the default plugins, and builds the cluster-providers
  runtime; `provider.go` is the host's environment (`Provision`, `Attach`, `Teardown`) on top of it;
  `describe.go` builds the `EnvironmentDescriptor` from the session and the engine's `Endpoints` and
  `Describe`; `plugins.go` is the runtime's plugin source, plugin-registry's host, opened lazily.
- `pkg/host/` — plugin discovery, the per-run Target socket, extension routing, and the runner.
  **Public**, so another Go tool can embed the run engine instead of copying it (#91); `chaos-lab
  run` is built on the same API, and `embed_test.go` drives a run from an external test package.
  It reads no `chaos-lab.yaml` or lock: plugin directories, the provider, the Target factory and the
  run-record directory are the caller's. What the run names on the machine or in its own log lines
  (the `/tmp/<name>-<uid>` socket fallback, the component of the host's log lines, the host in
  launch errors) comes from `RunOptions.HostName` and `Manager.SetName`, `chaos-lab` by default.
  Its API follows semver: a breaking change takes the release-please major bump. A provider can
  SKIP a run by returning an error wrapping `host.ErrSkip` (or a `*host.SkipError` with the
  reason) from `Provision` or `Attach`; `ProvisionRequest.Required` tells it what the scenario
  needs before it provisions. The runner prints no teardown line and no keep note of its own: a
  provider narrates its teardown through its sink, and the caller words the keep note
  (`RunOptions.KeepNote`). The first SKIP gate counts an extension's `Provides` only when its
  `Requires` are possible, as `WrapTarget` does at the second (#145). `provider.go` is the environment interface the runner drives (`Info`, `Provision`, `Attach`,
  `Teardown`), with `StaticProvider` for `-attach` from flags. Every plugin is launched through
  plugin-registry's shared host (`github.com/blairham/plugin-registry/launch`, wired in `launch.go`)
  as one of the two protocol families `pkg/chaos` declares (`ScenarioFamily`, `ExtensionFamily`).
- `internal/targettest/` — the conformance suite every Target must pass: each primitive as behavior
  observed through the Target itself (ListPods' UIDs, restart counts and readiness, Exec's reply).
  **A Target advertises a capability only if the suite passes for it on that backend**; a new Target
  gets a fixture and a CI job before it is used.
- `internal/kubetarget/` — the Target every run drives: Kubernetes primitives over client-go, built
  from an `EnvironmentDescriptor` alone.
- `internal/dockertarget/` — the Target for a docker environment, over `internal/dockerapi` (a small
  Engine API client: unix or tcp, TLS). `internal/httpsend` is the HTTP request both Targets send.
- `pkg/runstore/` — `~/.chaos-lab/history.jsonl` (public with `pkg/host`; `New(dir)` takes the
  caller's directory). Each record carries the backend (the
  environment's name and version, the Target's name and environment label, as far as the run got),
  for a SKIP the missing capabilities, `mode` (the backend's name), and `plugins`, the lock's pins.
  Older records have only `target`; new fields are `omitempty` and never renamed.
- `internal/logging/` — `--log-level` / `CHAOS_LAB_LOG_LEVEL`, inherited by every plugin process.
- `internal/hostdeath/` — tests only: SIGKILL a host (and a bridge) mid-run, and signal `chaos-lab`
  mid-discovery, and check every plugin process is gone. `testdata/` holds the host and Go and .NET
  scenarios.
- `sdk/dotnet/ChaosLab.Sdk/` — .NET SDK for scenario authors (`IScenario`, `Target`,
  `BridgeHost`), served to the bridge over its unix socket; `ChaosLab.Sdk.Tests/` beside it.
- `examples/scenarios/go/`, `examples/scenarios/dotnet/` — example scenarios.
- `examples/chaos-lab.yaml`, `examples/backends.yaml` — an example config and backends file
  (`TestExampleConfigParses`, `TestExampleBackendsDecode` keep them valid).
- `test/parity/` — the parity check's backends, stack and scenario list (`parity.yml`).
- `docs/migrating-from-providers.md` — the path from the provider plugins of v0.13 and earlier.

## Code Conventions

- golangci-lint and the formatters run as a **pre-commit hook** and in CI. Never run golangci-lint
  by hand.
- Every `.go` file carries the two-line SPDX header (`Apache-2.0`); generated files are exempt.
- American English, no em dashes in prose.
- The baseline's synced files (`.golangci.yml`, `.pre-commit-config.yaml`, `.gitleaks.toml`,
  `.yamllint.yml`, `.editorconfig`, `.github/renovate.json5`, `.github/CODEOWNERS`, the Scorecard and
  CodeQL workflows) are rendered by `blairham/.github`'s `make sync REPO=chaos-lab`; never hand-edit
  them.

## CI/CD

- `ci.yml` calls `blairham/.github`'s `go-ci.yml` (Pre-commit, Build and test on Ubuntu and macOS,
  Fuzz); its checks report as `CI / <job>`. `dotnet.yml` builds and tests the .NET SDK and examples,
  and runs `internal/hostdeath` with its .NET plugins, when they, the bridge, `sdk/go/hostwatch`,
  `chaos.proto` or `caps.go` change; it is not a required check. `integration.yml` runs `make integration` on every pull
  request, push to `main` and weekly; it is not a required check, except its **`Target conformance
  (docker)`** job, which is: the docker Target's conformance suite on the runner's daemon, with and
  without the privileged helpers, then a check that no container or helper is left. **`e2e.yml` is a
  required check**, both jobs. `E2E (docker)`: on the runner's daemon with the published docker-compose
  engine, it runs HardKillRecovery (killed in place), NetworkPartitionRecovery and CPUStressStaysReady
  and checks no container, helper or network is left; keeps an environment and attaches to it by name
  (`-attach-owner chaos-lab`, `-stack` for its HTTP ports) and checks its containers are unchanged;
  with the helpers off, checks HardKill replaces and a partition is skipped; and checks a sentinel
  `~/.docker/config.json` is unchanged.
  `E2E (kubernetes)`: with the published plugins pinned by `init`, it provisions a kind cluster and
  runs HardKillRecovery and NetworkPartitionRecovery with the chaosmesh and prometheus add-ons, then
  checks the cluster is gone; on a cluster made outside chaos-lab it checks the cluster is kept, an
  add-on the run installed is uninstalled and one already there is left; it attaches to a Deployment
  made by hand and checks nothing changed; and it checks no process is left and a sentinel
  `~/.kube/config` is byte-for-byte unchanged. `parity.yml` compares the backends of
  `test/parity/backends.yaml` weekly and on a change to them. `pr-title.yml` requires a Conventional Commit title.
- Releases are release-please's (`release-please.yml`): merging its `chore(main): release X.Y.Z`
  pull request tags and calls `release.yml`, which runs `go-release.yml`: `chaos-lab` and
  `chaos-lab-exec-scenario` archives, a signed `checksums.txt`, provenance, and the bottled Homebrew formula
  in `blairham/homebrew-tap` (`homebrew_bottles:`, from the `blairham/goreleaser` fork, written with a token `go-release.yml` mints from the
  release app). No image.
  After it, release-please.yml calls `nuget.yml`, which packs `ChaosLab.Sdk` at the tag's version and
  pushes it to GitHub Packages (`nuget.pkg.github.com/blairham`); `dotnet.yml` packs it on every
  run so a broken package shows before a release. `nuget.yml` is repo-specific, not baseline: the
  baseline governs only `release.yml`'s call to `go-release.yml`.

## Architecture

```
                 backends.yaml ──> stack-spec Resolve ──> cluster-providers runtime
                                                            │ cluster (kind, existing, k3s, eks)
                                                            │ + vcluster + add-ons (plugins)
chaos-lab (host) ── in process ── internal/environment ─────┤
                                                            └ stack engine (k8s-rigging plugin)
                 ──go-plugin──> *-scenario     Scenario: List / Describe / Run
                 ──go-plugin──> *-extension    Extension: named ops + capabilities
      ▲ serves Target on a per-run unix socket ──┘ (the scenario dials it)
```

A run:

1. Finds the scenario across the loaded `*-scenario` plugins.
2. **Gates before provisioning**: a required capability that neither the Target's built-ins
   (`kubetarget.BuiltinCaps`), the extensions, nor the backend's add-ons
   (`environment.AddonCapabilities`: `chaosmesh` → `chaos-mesh`, `prometheus` → `container-usage`;
   the block's `prometheus` also offers `container-usage`) can offer is a SKIP, and nothing is stood up.
3. Gets an `EnvironmentDescriptor`: `Provision` (Teardown armed first, so a failed or interrupted
   provision is still torn down, on a context detached from the run's), or `Attach`.
4. Builds the Target the descriptor calls for (the docker Target when it names `docker_host`, else
   the kube Target), wraps it with extension routing.
5. **Gates again** on what the environment actually advertised. An attached run has no promise to check
   in step 2, so what the Target detects (`kubetarget.DetectedCaps`) is decided here.
6. Serves Target on a socket in a `0700` dir, runs the scenario, collects the verdict.

### Environments: backends through the runtime

`internal/environment` is the only place a cluster is touched, and it does so only through
cluster-providers and stack-spec. **The host never sees a backend**: it gets a `host.Provider`
(`Info`, `Provision`, `Attach`, `Teardown`) and a descriptor.

- **Resolving.** `backends.Resolve` over the project's `backends.yaml` (from `-work-dir`) and the
  user's (`os.UserConfigDir()/chaos-lab/`), with `-backend`, `-cluster`, `-engine`, `-vcluster`,
  `-addon` and `-no-addon` as the flags, then `backends.Override` with `CHAOS_LAB_SET`
  (`;`-separated) under `-backend-set`. `--set` stays the scenario's parameters. With no engine
  resolved, `k8s-rigging` is put in as the flag and resolution reruns. A name nothing registers is
  `missingPlugins`: a default plugin the lock lacks, said as such.
- **Plugins.** Compiled in: the `kind`, `existing` and `docker` providers. From the registry, at the
  ranges in `DefaultPlugins`: `cluster/provider/{k3s,eks,vcluster}`, `cluster/addon/{chaosmesh,prometheus}`
  and `stack/engine/{k8s-rigging,docker-compose}`, plus whatever `backends.yaml` lists under `plugins:`.
- **The chaos-lab block.** `blocks.chaos-lab` (`Block`): `cluster` (the cluster's name, default
  `chaos-lab`; the vcluster's under `vcluster: true`), `host` (the host cluster's name; for `existing`,
  its context), `prometheus` (an owner's Prometheus, in place of the add-on's endpoint, reached in the
  cluster the run uses).
- **Add-ons under a vcluster.** cluster-providers installs `chaosmesh` and `prometheus` on the host of a
  layered cluster by default, where chaos-lab (which sees only the vcluster) finds neither. A vcluster
  backend sets `chaosmesh`'s `placement: cluster` and `prometheus`'s `relay: true` (a relay Service in
  the vcluster forwarding to the host's server), as `test/parity/backends.yaml` does. On k3s,
  `chaosmesh` needs `socketPath: /run/k3s/containerd/containerd.sock`.
- **Docker sessions** (the `docker` provider, deployed by the `docker-compose` engine) are described by
  `describedocker.go`: `docker_host` and, for TLS, `docker_cert_dir` (the session's material written
  0600 to the run's dir); each service's selector is the engine's labels (environment, owner, service).
  `blocks.chaos-lab.docker.privilegedHelpers: false` sets `docker_no_privileged_helpers`. The host
  builds the docker Target for a descriptor with `docker_host`, handing it the engine's Scale and
  Restart through `Provider.DockerServices`.
- **Provision** renders the stack (`-stack` files, loaded and validated against the work dir, with
  the scenario's env overrides laid over; else the declared `Stack` through `stackrender`), opens the
  engine, runs `runtime.Up` (ensure the cluster, layer the vcluster, install the add-ons), `Check`s
  the stack, and `Up`s it as `engine.Ref{Name: runID, Owner: "chaos-lab"}`.
- **Describing** (`describe.go`). The session's kubeconfig is written to the run's temp dir (0600)
  and its current context named. The namespace comes from the engine's in-cluster endpoint URLs
  (exactly one, or an error). Each service's controller comes from `Describe` (`Deployment/<n>` or
  `StatefulSet/<n>`) and its selector from that controller's `matchLabels`. HTTP port, ready path and
  TLS come from `stackrender` components, or from a stack file's HTTP readiness probe. Kafka
  bootstrap is every broker's endpoint, and Prometheus is the block's, else the first `prometheus`
  add-on endpoint.
- **Attach.** `-attach` with flags or `-environment` is `host.StaticProvider`. `-attach -attach-name
  <n>` uses `runtime.Attach`, which looks the backend's cluster up (never Ensure, no add-ons) and
  describes the stack the engine deployed as `<n>` (owned by `-attach-owner`, which an engine that
  records owners requires: a `-keep` run's environment is chaos-lab's). The engine cannot say a
  service's HTTP port or ready path, so `-stack` files given to an attach are read for them
  (`WithAttachStack`) and nothing is deployed from them.
- **Teardown removes only what this run created** (`downFor`): the engine's `Down` of the stack; the
  cluster and the vcluster's host only when this run's Up created them (`Info.Created`,
  `HostInfo.Created`); and on a cluster that is kept, `Down.UninstallInstalled`, which uninstalls,
  last first, only the add-ons this Up installed (the runtime's `Env.Installed`: those whose Status
  said absent before Install). An add-on that was there before the run is never removed, and an
  attached run's Down refuses every removal. A run that fails before a session exists leaves what it
  made for the next run's Up to find.

### Plugins from the registry

chaos-lab is a host of [blairham/plugin-registry](https://github.com/blairham/plugin-registry) (its
`docs/design.md` is the design). The plugins a backend needs are OCI artifacts on `ghcr.io/blairham`,
signed keyless by their repositories' `publish-plugin.yml` at the release tag, in three families:
cluster-providers' `cluster/provider` and `cluster/addon`, and stack-spec's `stack/engine`.

- **The lock**, `chaos-lab.lock`, sits beside the config (the working directory when there is none).
  `registryHost` requires `DefaultPlugins` plus the plugins `backends.yaml` names. A run that needs a
  plugin the lock lacks resolves it, verifies it and writes the lock, unless `CI` is set: then the lock
  is frozen and it is an error naming the plugin. `hostcmd`'s `init` ensures every requirement, so in
  CI it runs as `env -u CI chaos-lab init` before the runs.
- **Downloads** live in the store every plugin-registry host shares,
  `$XDG_DATA_HOME/plugin-registry/plugins/` (`~/.local/share` by default, macOS included). `chaos-lab
  dev link` writes the dev file every host shares (`$XDG_CONFIG_HOME/plugin-registry/dev.yaml`);
  `-host-only` writes chaos-lab's own; `CHAOS_LAB_DEV_OVERRIDES` names one.
- The registry's commands come from its `hostcmd` package, under the `providers` group: `init`,
  `update`, `providers list/search/path/mirror`, `cache prune`, `dev link/unlink/list/trust`. `cache`
  and `dev` get a synopsis from chaos-lab's `groupCommand`.
- The run record's `plugins` is every pin in the lock when the run started (address, version,
  digest), and its `mode` is the backend's name, so `history -coverage -by-mode` and `-parity`
  compare backends. Records without one group under `-`.

### Plugin lifetime

go-plugin stops a plugin only when the host asks (`client.Kill`). A host that dies without asking
(SIGKILL, OOM, a closed terminal) used to leave every plugin it started running under init: one
killed run with the 8 Go examples and the .NET one left 10 processes behind.

- **Every plugin watches its host** (`sdk/go/hostwatch`, `HostWatch.cs`). Every 250ms it checks
  whether its parent pid changed and, for a bridge's child, whether the bridge's pid
  (`CHAOSLAB_HOST_PID`, which the bridge sets) still exists; that pid covers a child started
  through `go run` or `dotnet run`. Once the host is gone it cancels the calls in flight (a gRPC
  interceptor on chaos-lab's services only; go-plugin's own stdio and broker streams live as long as
  the plugin), waits for them to return, runs the `OnGone` hooks, and exits 0, all within 30s.
  `scenario.Serve`, `extension.Serve`, the bridge and the .NET `BridgeServer` start it before
  anything that can block. A process that starts as an orphan watches nothing.
- **The runtime's plugins** (providers, add-ons, the engine) are launched by plugin-registry's shared
  host and closed with the runtime.
- **The bridge** kills its child's process group when the host is gone, as it does on a clean
  shutdown; the .NET SDK's own watch covers the bridge itself being killed.
- **chaos-lab stops its plugins on SIGINT and SIGTERM.** `Manager` tracks every plugin that
  handshook (scenarios, extensions) and `Close` stops them all at once, safely from a signal
  handler. Until `run` arms its own handler, which cancels the run so Teardown runs,
  `stopPluginsOnSignal` closes the manager and exits 130 or 143; `list` keeps it armed throughout. A
  plugin still handshaking when the signal arrives is not tracked yet and exits by its own watch.

### The domain-free host

`chaos.proto` and `internal/` carry no domain nouns. Domain meaning lives in scenarios, SDK helpers
and extensions. Capabilities are free-form strings the host compares and never interprets.

**The wire only grows**: proto package `chaoslab`, every field and enum number. Plugins built
against earlier versions of this contract decode unchanged. Enum values 2 and 3 are renamed
`CAP_LEGACY_2/3` and still map to their original strings (`pkg/chaos/legacy.go`), and
`TargetInfo.label` is field 2. Never renumber or reuse a field or value. `RigSpec` was renamed
`Stack` on the same numbers. The `Environment` service and its messages (`ProviderInfo`,
`ProvisionRequest`, `AttachRequest`, `TeardownRequest`, `ProvisionEvent`) were removed in v0.14.0;
their names are retired and never reused. **`TestSharedWireOnlyGrows`** (`pkg/chaos/wire_test.go`)
compares every shared message's fields against `testdata/shared-wire.golden` and fails when one is
gone or changes number, type or cardinality; a new field is regenerated with `-update-wire`.

### Verdicts and exit codes

The first verdict is final; a later one with a different status makes the run a FAIL. An unset
status (proto3 default PASS with `status_set` false and an empty summary) is a FAIL. A stream with
no verdict is a FAIL; a plugin that crashes mid-run is a recorded FAIL. An environment that cannot be
brought up, deployed or described is a run that could not start: Teardown still runs, and no verdict
is recorded.

`chaos-lab run` exits 0 for PASS (and SKIP unless `-fail-on-skip`), 1 for FAIL, an unknown status,
or a run that could not start, and 2 for SKIP with `-fail-on-skip`.

## What is implemented

Target primitives (`internal/kubetarget`): Info, ListPods, HardKill, DeletePod, PodReady,
GracefulStop, Scale, LogLinesSince, WaitForCrashLoop, HttpReady, HttpRequest, Exec, WipePaths,
ProduceKafka, CreateTopics, DeleteTopics, ConsumeKafkaSince, KafkaBootstrap, RedisSet, RedisSAdd,
RedisScan.

**HardKill and Chaos Mesh.** The Target detects Chaos Mesh by discovery (`podchaos` in
`chaos-mesh.org/v1alpha1`) **and** an available `chaos-controller-manager` Deployment (found by the
chart's labels in any namespace), and then advertises `chaos-mesh`. CRDs alone are what
`helm uninstall` leaves behind, so they do not count; a Target not allowed to list Deployments goes
by the CRDs. With it, HardKill is a `PodChaos`
container-kill of exactly the component's pods; it returns only once every container's restart
count has risen (or its pod is gone), and deletes the PodChaos afterwards. Pods keep their names, so
bare pods recover under their restart policy. Without Chaos Mesh, HardKill
is a grace-0 delete and refuses (FailedPrecondition) if any pod has no controller to replace it.
The Target never installs Chaos Mesh; a backend's `chaosmesh` add-on or the cluster's owner does.

**Generic faults** (`InjectFault`, `RevertFault`, `internal/kubetarget/faults.go`, #123): the
kinds `network-partition`, `network-delay`, `cpu-stress`, `memory-stress` and `pause`, each the
capability of the same name, so a scenario names what it does and runs on any Target that offers it.
The kube Target delivers the first four as Chaos Mesh experiments (NetworkChaos, StressChaos) when
`chaos-mesh` is detected, with `kill-in-place` (HardKill's container-kill); without Chaos Mesh each
is in `TargetInfo.unavailable` with the reason, and `pause` always is (Kubernetes cannot freeze a
container). InjectFault returns once the experiment is injected and deletes one that is not;
RevertFault returns once it is gone. The `chaosmesh` add-on promises the four and `kill-in-place` for the gate before
provisioning (`AddonCapabilities`). `targettest` keys HardKill's in-place versus replacement
expectation on `kill-in-place`, never on `chaos-mesh` or the Target's type, and checks each fault
kind: observed when advertised, explained and refused (FailedPrecondition) when not.

**The docker Target** (`internal/dockertarget`, #112) drives a docker environment through the
Engine API, never the docker CLI or the active docker context. A component is the containers carrying
its selector's labels with role `main` (compose-rigging's init steps and sidecars have other roles);
ListPods' UID is the container ID, ready is running and, with a healthcheck, healthy. Scale, DeletePod's
replacement and GracefulStop go through the engine (`Services`); a hand-written descriptor has none,
and those are refused. HttpRequest reaches the port the daemon publishes. What the API cannot do runs in
**privileged helpers** (`--privileged`, host pid and cgroup namespaces, a pinned alpine): HardKill is a
SIGKILL of the container's process from the host, because `docker kill` with any signal counts as a
manual stop and no restart policy fires (measured); partition and delay are `tc` (prio, netem, u32) in
the container's network namespace through `nsenter`; cpu and memory stress are workers moved into the
container's cgroup. **The stress helper's own shell never joins the target's cgroup**: only its
workers do, a CPU worker spins only while that shell and the target live, and the shell exits with the
target or after the fault's duration (an hour without one). A shell that moved itself left its
container's cgroup empty, so removing the helper could not stop it and an interrupted run left a
stressor burning for hours. `New` probes the host with a helper (tc and ip, cgroup v2) and offers only
what works; `privilegedHelpers: false` runs none, and the five helper capabilities are unavailable as
"privileged helpers disabled". `pause` is the API's pause. `container-usage` is the daemon's stats,
offered once a read succeeds. `chaos-mesh`, `metrics-scrape`, `kafka-admin` and `redis` are not offered
on docker, with the reason. `TestIntegrationConformance` (integration tag) runs `targettest` on a
compose-rigging stack with helpers on and off.

**Chaos Mesh experiments** (`InjectChaosMesh`, `WaitChaosInjected`, `RevertChaosMesh`): PodChaos,
NetworkChaos, StressChaos, IOChaos, DNSChaos, HTTPChaos and TimeChaos. With `component` (and
`target_component`) on the request, the Target writes the selectors from the descriptor, so a fault
selects the same pods as every other primitive on any backend. Every selector is pinned to the
environment's namespaces; one naming another namespace is refused. A raw `spec_json` selector that
names no namespaces gets the namespace of the one component whose descriptor labels its
`labelSelectors` contain (the default namespace when none or several match), and `pods` keyed by
`""` are looked up and keyed by the one environment namespace holding them (refused when none or
several do). With no `component`, the experiment is created in the namespace its own selector was
pinned to. Without this a partition to a component in another namespace selected nothing
(`internal/kubetarget/selectorns_test.go`). Wait returns on `AllInjected`;
Revert deletes and returns once the experiment is gone (recovered). When it is not gone in two
minutes, the error quotes Chaos Mesh (`internal/kubetarget/chaosstuck.go`): each target's phase and last
failed operation, and the experiment's warning events. **IOChaos is refused on arm64
nodes** (FailedPrecondition): Chaos Mesh's arm64 chaos-daemon images, through 2.8.9, ship an x86-64
`toda`, so the experiment would never inject and its finalizer would hold it forever.

Example scenarios with observable evidence: `HardKillRecovery` (same pod UIDs, restarts up),
`NetworkPartitionRecovery` (503 while cut off), `NetworkDelayIsVisible` (readiness slows by the
latency), `DiskFaultRecovery` (writes refused while reads go on), `CPUStressStaysReady` (the component's CPU,
measured through ContainerUsage, rises by half a core or more under the stress), `DependencyOutageDegrades`
(cut off from a dependency it can do without, it stays ready and unrestarted, one field of its JSON answer is null
until the revert, and every answer is timed, so a component that waits out a connection timeout shows), `DependencyOutageDuration` (cut off for a set time, it
records each restart and each change an observer reports, as seconds since the cut: run at several lengths, it finds
how long a component tolerates losing a dependency).

**A component's HTTP port can serve TLS** (`ComponentRef.http_tls`, the `tls` knob): HttpReady,
HttpRequest and PodMetric on that port then use https, without checking the certificate, since the forward's
127.0.0.1 matches none and a control plane's certificate is its own. Other ports are unaffected.

**Knobs for richer shapes** (#78). `readiness_http_path` is the cluster's own readiness probe, the stack service's
HTTP readiness on `http_port`; `ready_path` stays the host's poll. `kafka_broker` marks a broker, `kafka` is one unless
it says `false`, and `stackrender.Result.KafkaBrokers` lists them; the descriptor's `kafka` endpoint joins every
broker's in-cluster address. Two knobs are refused with the alternative: `stateful_replicas` (one component per broker
gives each a stable name on every backend) and `publish_not_ready` (a Service already resolves a pod before it is
ready). `build_secrets` (#86), `tls` beside `readiness_http_path`, and `restart` other than `always` are refused until
the stack model can say them (stack-spec#48, #49, #50).

**PodMetric** (`internal/kubetarget/metrics.go`, capability `metrics-scrape`) scrapes the component's
`/metrics` through the same port-forward as HttpRequest, or a one-shot forward when `port` names another
port, and parses the text exposition format itself (no Prometheus dependency). A metric the component
declares with no matching series is an empty reply; one it does not expose at all is NotFound, so a
misspelled name never reads as zero.

**ContainerUsage** (`internal/kubetarget/usage.go`, `prometheus.go`, capability `container-usage`)
reports each container's cumulative CPU seconds and working-set memory. Those figures count the whole
cgroup, so a Chaos Mesh stressor shows up where PodMetric never could. The source is the descriptor's
`prometheus` endpoint: `<namespace>/<service>:<port>`, reached by port-forward, or a URL. The forward
goes through the kubelet's port, which EKS always opens to its control plane, where a Service proxy
would need Prometheus's port opened too. It must scrape cAdvisor; range queries return the raw samples
with their own times, so a rate does not depend on when the query ran. **Series are matched by container
ID** (cAdvisor's `name` label, else the cgroup in `id`), which is the same seen from a vcluster as from
its host, where the pod's namespace and name are not; only a Prometheus that drops both labels is matched
by namespace and pod. The source checks, when the Target starts, that the environment's own running
containers are found within `usageCheck`, so a Prometheus that scrapes other nodes is not advertised.
Both that check and the probe for any cAdvisor series before it are retried within `usageCheck`: a
Prometheus that has only just become ready has not scraped yet. When no source works, the reason goes in
`TargetInfo.unavailable`, and a scenario skipped for lacking `container-usage` quotes it.
Inside a vcluster, Prometheus is the host's, reached through a relay pod (`testdata/prometheus-relay.yaml`):
the vcluster API can neither proxy nor forward to a Service copied from the host. `kubelet_usage` opts in to reading
the kubelets instead: that takes `get` on `nodes/proxy`, which can run commands in any pod, so it is
never a default. **`container-usage` is advertised only when a source answered** (`usageSource`), and an
environment's own claim of it is ignored. The kubelet read is likewise tried on a node the environment
runs on. The SDKs' `CPUCores` / `CpuCoresAsync` wait for samples newer
than the call. **The Target installs neither Prometheus nor Chaos Mesh**: a backend's `prometheus` and
`chaosmesh` add-ons do, or the cluster's owner.

**Endpoints** (`endpoint.go`). An address in the descriptor's `endpoints` is either one this host
dials as it is (host:port; for Prometheus a URL) or a Service in the cluster, `<namespace>/<service>:<port>`
(the port by number or name), reached by a port-forward to one of its Running pods. One resolver serves
Prometheus, Kafka and Redis. A cached forward is checked before each use against its pod (same UID, still
Running), because a TCP client dialing a dead forward still connects to its local listener. A forward
can also end while its pod lives (client-go's forwarder stops for good after one failed connection, such
as a broker not yet listening), and then its local port refuses: a refused dial replaces it once.

**Kafka and Redis** (`kafka.go`, `redis.go`, franz-go and go-redis; capabilities `kafka-admin` and
`redis`). The addresses are `endpoints["kafka"]` (comma-separated bootstrap servers) and
`endpoints["redis"]`. In AWS they are MSK and ElastiCache; locally, stand-ins at the same names; the
primitives do not care which. Settings are keys beside them in the same map, and an unknown key under
either prefix is an error, so a typo is never a silent plaintext client:

| key (`kafka.` or `redis.`) | meaning |
| --- | --- |
| `tls` | `true`: dial TLS. Any `tls_*` key turns it on too. |
| `tls_server_name` | the name certificates are checked against; default the dialed host (a broker's advertised name; `<service>.<namespace>.svc` for an in-cluster Redis), never the forward's 127.0.0.1 |
| `tls_ca` | a PEM bundle, inline or a file path; default the system roots |
| `tls_insecure_skip_verify` | `true`: no certificate check (self-signed stand-ins) |
| `username`, `password` | Redis: the ACL user and AUTH token. Kafka: SASL credentials. |
| `sasl_mechanism` (kafka only) | `SCRAM-SHA-512` (default, MSK's), `SCRAM-SHA-256`, `PLAIN`, or MSK's IAM: `AWS_MSK_IAM` or `OAUTHBEARER` (below) |
| `aws_access_key_id`, `aws_secret_access_key`, `aws_session_token` (kafka only) | IAM: static credentials; without them, the standard AWS chain (environment, shared config and credentials files, SSO, IMDS) |
| `aws_region` (kafka only) | IAM: the region `OAUTHBEARER` signs in; default the chain's |
| `broker_map` (kafka only) | `<advertised host>[:<port>]=<namespace>/<service>[:<port>],...`: the Service that answers for each broker name (see below) |
| `cluster` (redis only) | `true`: a cluster (cluster mode enabled), whatever the endpoint is called; default: when its host starts with `clustercfg.` |
| `node_map` (redis only) | `<node host>[:<port>]=<namespace>/<service or pod.service>[:<port>],...`: where each cluster node is reached (below) |

**MSK IAM** (`kafkaiam.go`, port 9098): both mechanisms carry the same SigV4 signature for the broker dialed, `AWS_MSK_IAM` as franz-go's Go clients send it and `OAUTHBEARER` as AWS's signer library (the Java, Node and .NET clients) does, so a scenario can drive a cluster the way the service under test does. TLS is always on, as MSK offers IAM only over TLS, and `username` is refused beside it. A kind-aws stand-in with `sasl.iam` is driven the same way, with a `podIdentity` association's static keys from the instance's `kind-aws-iam` Secret; bootstrap at a broker's MSK name, with `broker_map` naming its Service, so the certificate and the signed host match (`TestIntegrationKafkaMSKIAM`, gated on `CHAOS_LAB_IT_MSK_IAM`).

**Redis cluster mode** (`rediscluster.go`): ElastiCache with cluster mode enabled shards keys over several primaries
behind a configuration endpoint. The endpoint is a cluster when its host starts with `clustercfg.`, or when
`redis.cluster` is `true` (`false` overrides the name). It is then driven by a go-redis `ClusterClient`, which follows
`MOVED` and `ASK`; redis is offered only once every shard's primary and replicas answer PING, and RedisScan walks every
primary. `redis.node_map`, in `broker_map`'s syntax, says where each node is reached, for a stand-in whose nodes carry
names only the cluster's DNS rewrites. A target may be a Service or a StatefulSet pod as `<pod>.<service>`, and the
configuration endpoint may be mapped too. kind-aws names its nodes `<group>-<shard>-<node>` after AWS, each a pod of
`elasticache-<group>`. A node the map does not name is dialed as it announces itself with a direct endpoint, and through
the API server (a pod IP, a cluster DNS name) with an in-cluster one. TLS checks each node's own name
(`TestIntegrationRedisCluster`, gated on `CHAOS_LAB_IT_REDIS_CLUSTER`).

**Each capability is advertised only when its endpoint answered** when the Target started (Redis PING;
for Kafka, API versions from *every* broker the metadata names), within `brokerCheck`, and an
environment's own claim of either is ignored. A primitive without its endpoint is FailedPrecondition
with the reason; a broker or server refusing (unknown topic, WRONGTYPE) is FailedPrecondition, an
unreachable one Unavailable. ConsumeKafkaSince reads every partition from `since`'s offsets with no
consumer group, so it commits nothing and leaves no group behind; it compares timestamps in
milliseconds, Kafka's grain. RedisScan walks SCAN, never KEYS.

**The Kafka port-forward trap.** A Kafka client dials the bootstrap server only for metadata, then each
broker at the address it advertises, which inside a cluster is a name like
`kafka-0.kafka-headless.<ns>.svc.cluster.local` that does not resolve on the machine running chaos-lab.
With an in-cluster bootstrap, the Target's dialer resolves every advertised address through the API
server and forwards to it: a pod IP (in the bootstrap's namespace), `<pod>.<service>.<ns>.svc[.cluster.local]`,
`<service>.<ns>[.svc...]`, `<service>`, or `<pod>.<service>`. Anything else (`localhost`, an external
name) is reported, with the address, as the reason `kafka-admin` is not offered. With a direct bootstrap
the advertised names are dialed as they are. **`kafka.broker_map`** (`brokermap.go`) is for a stand-in
that advertises names only the cluster's DNS rewrites, such as kind-aws's MSK stand-in at
`b-1.<cluster>...amazonaws.com`: a bootstrap server or advertised address whose host is in the map
(case-insensitively; an entry with a port matches only that port and wins) is reached through a forward
to a Running pod of the mapped Service, on the mapped port or else the advertised one, whether the
bootstrap is direct or in-cluster. TLS still checks the advertised name. So an environment hands over the same
bootstrap servers a client in AWS uses, plus the map. **KafkaBootstrap** returns, for an in-cluster or mapped bootstrap,
local forwards of the seeds: a scenario's own client reaches the bootstrap through them but not brokers
by their advertised names, and it gets no TLS or SASL settings.

Example scenarios `RedisRoundTrip` and `KafkaRoundTrip` exercise them end to end;
`TestIntegrationRedis` (a server replaced mid-test, reached again through a new forward) and
`TestIntegrationKafka` (a StatefulSet broker advertising its pod's DNS name) run them on kind in CI.

**Remote clusters.** Everything goes through the API server with the kubeconfig's credentials.
`docs/remote-rbac.yaml` is the role it needs, and `TestIntegrationRemoteRole` runs the conformance suite
as a user with only that role: a primitive that needs more must change both. Not yet run on EKS itself.
A pod that is not ready says why when the platform does (`PodStatus.reason`, `stuck.go`): a container's
waiting reason, else its latest warning event. A vcluster refuses a pod its host will not take (quota,
pod security) only through a `SyncError` event, with the pod Pending forever, so this is the only place
that refusal surfaces.

**Not yet**: soak runs. Port-forward has run against real kind clusters (`e2e.yml`); exec and WipePaths have integration tests on a real kind cluster (`internal/kubetarget/integration_test.go`,
build tag `integration`, run by `make integration` and `integration.yml`).

SDKs: Go (scenario and extension) and .NET (scenario, `sdk/dotnet/ChaosLab.Sdk`). The .NET SDK's
helpers mirror the Go SDK's, including the component-scoped Chaos Mesh faults and the Kafka and
Redis primitives (`ConsumeKafkaSince`, `KafkaBootstrap`, the `Redis` capability), and its tests read
`caps.go`, so its capability constants cannot drift. The Node and Python scenario SDKs are not
ported yet; they speak this same wire.

## Testing

- Deterministic or it is not a test: wait for a state, never an interval.
- A test is evidence only if it fails when the behavior is wrong. Break the line, watch it go red.
- Locally run only the package you changed (`go test ./pkg/host/`); CI runs the rest.
- `internal/hostdeath` builds a host and its plugins and kills them; its .NET cases run with
  `CHAOSLAB_TEST_DOTNET=1` (`dotnet.yml` sets it), the Go ones everywhere.

## Documentation

`README.md` is the user-facing overview; this file is the design record. `docs/` holds the user
guides (`getting-started.md`, `reference/`, `architecture/`, indexed by `docs/README.md`) and the role
a remote cluster needs (`remote-rbac.yaml`). A change to a flag, a knob or a capability updates the
reference page that lists it.
