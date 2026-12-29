# AGENTS.md — chaos-lab

Guidance for AI coding agents (Claude Code, Cursor, Copilot, Codex, OpenCode) working in this repo.
`CLAUDE.md` imports it.

## Project Overview

chaos-lab runs chaos and integration scenarios against environments that other tools stand up.
Scenarios are plugins in any language; environments come from **providers** (kind-compose, or
anything else that can deploy workloads to a cluster). chaos-lab itself owns neither: it gets a
descriptor of the environment from the provider, implements every fault and observation primitive
against plain Kubernetes, and runs the scenario.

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
chaos-lab run -s HardKillRecovery --set component=api \
  -attach -context kind-dev -namespace shop -component api=app=api -port api=8080
chaos-lab run -s HardKillRecovery --set component=api -provider kind-compose
chaos-lab run -s HardKillRecovery --set component=api -mode remote   # a mode from the config
chaos-lab modes                # configured modes and whether each provider is found
chaos-lab providers describe kind-compose   # also: chaos-lab providers kind-compose
chaos-lab init                 # pin and fetch the providers requires.providers names, into chaos-lab.lock
chaos-lab providers list       # required, locked, cached and dev-overridden providers
chaos-lab history
chaos-lab history -coverage   # latest status per scenario and backend; exits 2 if one was skipped everywhere
chaos-lab history -coverage -by-mode   # the same, per mode: the parity check
```

## Project Structure

- `cmd/chaos-lab/` — `main`, one line.
- `cmd/chaos-lab-exec-scenario/` — the bridge that fronts a non-Go scenario (Node, Python, .NET) as a go-plugin
  plugin; the child speaks plain gRPC on a unix socket.
- `command/` — the CLI: one type and file per command (`list`, `run`, `modes`, `providers`,
  `history`, `version`), plus the plugin registry's shared commands (`registry.go`; see *Providers
  from the registry*), on `hashicorp/cli` + `jessevdk/go-flags`. `config.go` reads the config file
  (run modes, `requires.providers`, `mirrors`, `trust`). Single-dash long options are rewritten to
  double-dash before parsing (`normalizeFlags`). `command_test.go` fails when an option is missing
  from its command's help.
- `pkg/chaos/` — **the contract**: `chaos.proto`, the generated stubs, and the go-plugin handshakes
  for the three plugin kinds. Imports nothing else from this repo.
- `sdk/go/scenario/` — Go SDK for scenario authors.
- `sdk/go/provider/` — Go SDK for provider authors: implement `Provider`, call `Serve`.
- `sdk/go/extension/` — `Serve` for an extension plugin.
- `sdk/go/hostwatch/` — the parent watch every plugin runs (see *Plugin lifetime*); the serve helpers
  and the bridge start it.
- `sdk/go/rig/` — renders the environment a scenario declares (a `Stack`) into a docker-compose
  project. The only place knobs get their meaning: every provider that runs compose renders through
  it, so backends cannot drift. Unknown knobs and malformed values are errors.
- `sdk/go/stackrender/` — renders the same `Stack` into a stack-spec `*stack.Stack`
  (`github.com/blairham/stack-spec`), with the knobs' meaning `rig` gives them, plus a `Component`
  per service for what the model cannot say (ready path, HTTP port, TLS, Kafka broker). `Overlay`
  applies env overrides onto a loaded stack file. Refuses what the model cannot say yet:
  `build_secrets` (stack-spec#48), `tls` with `readiness_http_path` (#49), and `restart` other than
  `always` (#50). Paths are rendered relative to `BaseDir`, the stack's root.
- `internal/host/` — plugin discovery, the per-run Target socket, extension routing, the provider
  client, and the runner. Every plugin is launched through plugin-registry's shared host
  (`github.com/blairham/plugin-registry/launch`, wired in `launch.go`) as one of the three protocol
  families `pkg/chaos` declares (`ScenarioFamily`, `ExtensionFamily`, `ProviderFamily`).
- `internal/targettest/` — the conformance suite every Target must pass: each primitive as behavior
  observed through the Target itself (ListPods' UIDs, restart counts and readiness, Exec's reply).
  **A Target advertises a capability only if the suite passes for it on that backend**; a new Target
  gets a fixture and a CI job before it is used.
- `internal/kubetarget/` — the Target every run drives: Kubernetes primitives over client-go, built
  from an `EnvironmentDescriptor` alone.
- `internal/runstore/` — `~/.chaos-lab/history.jsonl`. Each record carries the backend (provider name and
  version, the Target's name and environment label, as far as the run got) and, for a SKIP, the missing
  capabilities, the run's `mode` when it was started with one, and `plugins`, the lock's pins. Older records have only `target`;
  new fields are `omitempty` and never renamed.
- `internal/logging/` — `--log-level` / `CHAOS_LAB_LOG_LEVEL`, inherited by every plugin process.
- `internal/hostdeath/` — tests only: SIGKILL a host (and a bridge) mid-run, and signal `chaos-lab`
  mid-discovery, and check every plugin process is gone. `testdata/` holds the host, a provider and
  Go and .NET scenarios.
- `sdk/dotnet/ChaosLab.Sdk/` — .NET SDK for scenario authors (`IScenario`, `Target`,
  `BridgeHost`), served to the bridge over its unix socket; `ChaosLab.Sdk.Tests/` beside it.
- `examples/scenarios/go/`, `examples/scenarios/dotnet/` — example scenarios.
- `examples/chaos-lab.yaml` — an example config with three modes (`TestExampleConfigParses` keeps it valid).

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
  request, push to `main` and weekly; it is not a required check. `pr-title.yml` requires a Conventional Commit title.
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
chaos-lab (host) ──go-plugin──> *-provider     Environment: Provision / Attach / Teardown
                 ──go-plugin──> *-scenario     Scenario: List / Describe / Run
                 ──go-plugin──> *-extension    Extension: named ops + capabilities
      ▲ serves Target on a per-run unix socket ──┘ (the scenario dials it)
```

A run:

1. Finds the scenario across the loaded `*-scenario` plugins.
2. **Gates before provisioning**: a required capability that neither the Target's built-ins
   (`kubetarget.BuiltinCaps`), the extensions, nor the provider's promise
   (`ProviderInfo.capability_names`) can offer is a SKIP, and nothing is stood up.
3. Gets an `EnvironmentDescriptor`: `Provision` (Teardown armed first, so a failed or interrupted
   provision is still torn down, on a context detached from the run's), or `Attach`.
4. Builds the kube Target from the descriptor, wraps it with extension routing.
5. **Gates again** on what the environment actually advertised. An attached run has no promise to check
   in step 2, so what the Target detects (`kubetarget.DetectedCaps`) is decided here.
6. Serves Target on a socket in a `0700` dir, runs the scenario, collects the verdict.

### The provider contract (how a provider plugs in)

A provider is a binary named `<name>-provider` (from the registry or the plugin dir, never PATH) serving the
`Environment` service. With `sdk/go/provider`:

```go
type Provider interface {
	Info(ctx) (*Info, error)
	Provision(ctx, *ProvisionRequest, Progress) (*Environment, error)
	Attach(ctx, options map[string]string) (*Environment, error)
	Teardown(ctx, *TeardownRequest, Progress) error
}
func main() { provider.Serve(myProvider{}) }
```

- **A provider never sees a scenario.** It gets a `Stack` (component names, knobs, env overrides)
  or a list of environment files (a stack file, a compose file), absolute paths, and the opaque
  `-provider-opt` bag. A provider that runs compose turns a `Stack` into a project with
  `sdk/go/rig`; the knobs are listed in its package doc. A component restarts `always` unless its
  `restart` knob says otherwise, so a killed container comes back.
- **It answers with a descriptor**: an explicit kube context, a namespace, and per component a pod
  label selector, plus optionally the controller (`Deployment`/`StatefulSet`) for Scale, the HTTP
  port, the container and the readiness path. Extra capabilities and named endpoints (`kafka`,
  `redis`) go in the descriptor too.
- **Everything is named after `run_id`.** Teardown gets only the run id, and is called after every
  Provision, failed ones included: it must be idempotent and safe after a zero provision.

How the kind-compose provider maps the contract:

| | kind-compose |
| --- | --- |
| Provision | `up -d` of the compose files as project `run_id` |
| selector | `kind-compose/project` + `kind-compose/service` |
| Scale | remote targets: StatefulSet for `restart: always`; on kind, bare pods, so no Scale |
| Teardown | `down -v` |

Each provider lives in its own repo, importing `sdk/go/provider`. The kind-compose one is
[`blairham/kind-compose-provider`](https://github.com/blairham/kind-compose-provider): it runs `kind-compose up`/`describe`/`down`,
and installs a pinned Chaos Mesh on kind clusters.

### Providers from the registry

chaos-lab is a host of [blairham/plugin-registry](https://github.com/blairham/plugin-registry) (its
`docs/design.md` is the design). A provider the config names under `requires.providers`, as
`chaos-lab/provider/<name>` and a version range, is an OCI artifact on `ghcr.io/blairham`, signed
keyless by its repository's `publish-plugin.yml` at the release tag.

- **Where a provider comes from**, in `Manager.FindProvider`, the way Terraform installs providers: a
  dev override (`chaos-lab dev link`, announced on every run), then the lock for a required provider,
  then `<name>-provider` in the plugin dir (Terraform's `-plugin-dir`), then the registry again for a
  provider the config does not require: it is required implicitly at `latest` as
  `blairham/chaos-lab/provider/<name>`, announced, and pinned in the lock like any other (Terraform's
  undeclared providers). `update` moves an implicit pin; `requires.providers` holds it to a range.
  **`PATH` is never searched**, so no provider is installed with Homebrew or `go install`: a local
  build is `chaos-lab dev link`, or `CHAOS_LAB_DEV_OVERRIDES` naming a dev file, as the providers'
  e2e harnesses do.
- **Downloads** live in the store every plugin-registry host shares,
  `$XDG_DATA_HOME/plugin-registry/plugins/` (`~/.local/share` by default, macOS included): blobs by
  digest under `blobs/`, and each provider linked at
  `<namespace>/chaos-lab-provider/<name>/<version>/<name>-provider`, which is what runs. Blobs an
  older chaos-lab downloaded to `$XDG_DATA_HOME/chaos-lab/plugins/registry/` are read from there and
  copied in, so nothing is fetched again. `chaos-lab dev link` writes the dev file every host shares
  (`$XDG_CONFIG_HOME/plugin-registry/dev.yaml`); `-host-only` writes chaos-lab's own.
- **The lock**, `chaos-lab.lock`, sits beside the config that requires the providers (the working
  directory when there is none). A run that needs a provider the lock lacks resolves it, verifies it
  and writes the lock, unless `CI` is set: then it is an error naming the provider.
- `run -provider` and `providers describe` read the config only for `requires.providers`, and
  leniently: a broken config is a warning there, so it still cannot stop an explicit run.
- The registry's commands come from its `hostcmd` package, under the `providers` group: `init`,
  `update`, `providers list/search/path/mirror`, `cache prune`, `dev link/unlink/list/trust`. `cache`
  and `dev` get a synopsis from chaos-lab's `groupCommand`.
- A provider must speak a protocol version of `chaos.ProviderFamily`, which the registry host
  registers; the registry refuses any other at resolve time, and the shared host at launch, with an
  error naming both sides.
- The run record's `plugins` is every pin in the lock when the run started (address, version,
  digest).

Not yet: the design's prerequisite check (kind-compose's version against a provider's range) and the
record's kind-compose lock and version, which wait for kind-compose to become a host.

### Run modes

A mode tells chaos-lab **how** to run (local, remote, container, ...) and nothing else: a name in the
config mapping to a provider and its options. The provider does everything behind it. **The mode is
resolved in `command/` and goes no further than the run record**: the host gets a provider and an
option bag, exactly as from `-provider` and `-provider-opt`, and never sees or interprets a mode name.

- The config is the first of `-config`, `$CHAOS_LAB_CONFIG`, `./chaos-lab.yaml`,
  `$XDG_CONFIG_HOME/chaos-lab/config.yaml` (`~/.config` when unset), the same flag, env, working
  directory, XDG order as the plugin dir. A named path must exist. It is decoded strictly: unknown
  keys, a mode with no provider, a non-scalar option and a default-mode that is not a mode are errors.
- `-mode` (or the default-mode) conflicts with `-provider` and `-provider-opt`; that is an error,
  never a silent override. `-mode-opt` overrides one of the mode's options. `-provider` or `-attach`
  without `-mode` never reads the config, so a broken config cannot stop an explicit run.
  `-mode` with `-attach` attaches through the mode's provider.
- The record's `mode` sits beside the backend; `history -coverage -by-mode` groups by it, so "same
  scenario, same verdict in every mode" reads off one line. Records without a mode group under `-`.

### Plugin lifetime

go-plugin stops a plugin only when the host asks (`client.Kill`). A host that dies without asking
(SIGKILL, OOM, a closed terminal) used to leave every plugin it started running under init: one
killed run with the 8 Go examples, the .NET one and a provider left 11 processes behind.

- **Every plugin watches its host** (`sdk/go/hostwatch`, `HostWatch.cs`). Every 250ms it checks
  whether its parent pid changed and, for a bridge's child, whether the bridge's pid
  (`CHAOSLAB_HOST_PID`, which the bridge sets) still exists; that pid covers a child started
  through `go run` or `dotnet run`. Once the host is gone it cancels the calls in flight (a gRPC
  interceptor on chaos-lab's services only; go-plugin's own stdio and broker streams live as long as
  the plugin), waits for them to return, runs the `OnGone` hooks, and exits 0, all within 30s.
  `scenario.Serve`, `provider.Serve`, `extension.Serve`, the bridge and the .NET `BridgeServer`
  start it before anything that can block. A process that starts as an orphan watches nothing.
- **A provider's cleanup is `provider.Abandoner`**, optional: `Abandon(ctx)` runs after the
  canceled calls have returned, to tear down what chaos-lab would have. A provider that runs its own
  parent watch (k3s-provider's `WatchParent`) must move that work into `Abandon` when it takes this
  SDK, or the SDK's exit can cut its teardown short.
- **The bridge** kills its child's process group when the host is gone, as it does on a clean
  shutdown; the .NET SDK's own watch covers the bridge itself being killed.
- **chaos-lab stops its plugins on SIGINT and SIGTERM.** `Manager` tracks every plugin that
  handshook (scenarios, extensions, providers) and `Close` stops them all at once, safely from a
  signal handler. Until `run` arms its own handler, which cancels the run so Teardown runs,
  `stopPluginsOnSignal` closes the manager and exits 130 or 143; `list` and `providers` keep it
  armed throughout. A plugin still handshaking when the signal arrives is not tracked yet and exits
  by its own watch.

### The domain-free host

`chaos.proto` and `internal/` carry no domain nouns. Domain meaning lives in scenarios, SDK helpers
and extensions. Capabilities are free-form strings the host compares and never interprets.

**The wire is frozen**: proto package `chaoslab`, every field and enum number. Plugins built
against earlier versions of this contract decode unchanged. Enum values 2 and 3 are renamed
`CAP_LEGACY_2/3` and still map to their original strings (`pkg/chaos/legacy.go`), and
`TargetInfo.label` is field 2. Never renumber or reuse a field or value.

### Verdicts and exit codes

The first verdict is final; a later one with a different status makes the run a FAIL. An unset
status (proto3 default PASS with `status_set` false and an empty summary) is a FAIL. A stream with
no verdict is a FAIL; a plugin that crashes mid-run is a recorded FAIL.

**A provider that dies mid-run is an ERROR, not a FAIL.** The host runs the provider's process itself
(plugin-registry's shared host, `launch`, reports its exit; `internal/host/provider_watch.go`
acts on it), so its exit cancels the run at once, with the exit status in the
message; the run is recorded as `ERROR` and exits 1. Any verdict but a PASS that raced the death is
replaced: an environment on its way out fails scenarios and looks as if it lacked capabilities. A dead
provider is not asked to tear down. Instead `run` starts **a new process of it**, once, and asks that one
(`RunOptions.Relaunch`), since Teardown needs only the run id and the options; the run is still the same
`ERROR`. Not for `-keep` or an attached run. When the new process cannot start or dies in turn, that is
reported, the run says the environment may still be up, and nothing is retried
(`TestKilledProviderFailsTheRun` kills a real provider and sees the teardown in another pid).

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
bare pods (kind-compose on kind) recover under their restart policy. Without Chaos Mesh, HardKill
is a grace-0 delete and refuses (FailedPrecondition) if any pod has no controller to replace it.
chaos-lab never installs Chaos Mesh; the provider or the cluster's owner does.

**Chaos Mesh experiments** (`InjectChaosMesh`, `WaitChaosInjected`, `RevertChaosMesh`): PodChaos,
NetworkChaos, StressChaos, IOChaos, DNSChaos, HTTPChaos and TimeChaos. With `component` (and
`target_component`) on the request, the Target writes the selectors from the descriptor, so a fault
selects the same pods as every other primitive on any provider. Every selector is pinned to the
environment's namespaces; one naming another namespace is refused. Wait returns on `AllInjected`;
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

**A component's HTTP port can serve TLS** (`ComponentRef.http_tls`, the rig's `tls` knob): HttpReady,
HttpRequest and PodMetric on that port then use https, without checking the certificate, since the forward's
127.0.0.1 matches none and a control plane's certificate is its own. Other ports are unaffected.

**Rig knobs for richer shapes** (#78). `readiness_http_path` is the cluster's own readiness probe, an httpGet on
`http_port` (HTTPS with `tls`), rendered as kind-compose's `x-kind-compose.readinessHTTP`, since every provider runs a
rig through kind-compose; `ready_path` stays the host's poll. `kafka_broker` marks a broker, `kafka` is one unless it
says `false`, and `Project.KafkaBrokers` lists them for the provider to join into the `kafka` endpoint. Two knobs
are refused with the alternative: `stateful_replicas` (one component per broker gives each a stable name on every
backend) and `publish_not_ready` (docker's DNS and kind-compose's Services already resolve a container before it is
ready).

**Build secrets** (`build_secrets: id=ENV_VAR,...`, #86) render as the service's `build.secrets` plus a top-level
`secrets: {id: {environment: ENV_VAR}}`, so a Dockerfile's `RUN --mount=type=secret,id=id` gets the variable from the
environment of whatever runs the build (chaos-lab's, inherited by the provider and kind-compose). Only the name is in
the Stack, the rendered file and the run record, never a value, and the knob refuses anything that is not a variable
name. Two components may share an id only with the same variable. Needs kind-compose v0.14.0 or later, which passes
`build.secrets` to `docker build` (kind-compose#91); an older one ignores them, and the build sees an empty mount.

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
than the call. **chaos-lab installs neither Prometheus nor Chaos Mesh**: the provider does on kind, the
owner does elsewhere.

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
bootstrap is direct or in-cluster. TLS still checks the advertised name. So a provider hands over the same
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

**Not yet**: soak runs. Port-forward has run against real kind clusters (the kind-compose-provider
e2e); exec and WipePaths have integration tests on a real kind cluster (`internal/kubetarget/integration_test.go`,
build tag `integration`, run by `make integration` and `integration.yml`).

SDKs: Go (scenario, provider and extension) and .NET (scenario, `sdk/dotnet/ChaosLab.Sdk`). The .NET SDK's
helpers mirror the Go SDK's, including the component-scoped Chaos Mesh faults and the Kafka and
Redis primitives (`ConsumeKafkaSince`, `KafkaBootstrap`, the `Redis` capability), and its tests read
`caps.go`, so its capability constants cannot drift. The Node and Python scenario SDKs are not
ported yet; they speak this same wire.

## Testing

- Deterministic or it is not a test: wait for a state, never an interval.
- A test is evidence only if it fails when the behavior is wrong. Break the line, watch it go red.
- Locally run only the package you changed (`go test ./internal/host/`); CI runs the rest.
- `internal/hostdeath` builds a host and its plugins and kills them; its .NET cases run with
  `CHAOSLAB_TEST_DOTNET=1` (`dotnet.yml` sets it), the Go ones everywhere.

## Documentation

`README.md` is the user-facing overview; this file is the design record. `docs/` holds the user
guides (`getting-started.md`, `reference/`, `architecture/`, indexed by `docs/README.md`) and the role
a remote cluster needs (`remote-rbac.yaml`). A change to a flag, a knob or a capability updates the
reference page that lists it.
