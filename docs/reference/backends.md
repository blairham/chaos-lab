# Backends

A **backend** says where a scenario's environment runs: which cluster provider makes or finds the
cluster, whether a vcluster is layered on it, which add-ons are installed, and which stack engine
deploys the scenario's stack. Backends live in `backends.yaml`, the file every tool built on
[stack-spec](https://github.com/blairham/stack-spec) reads, and chaos-lab brings them up through the
[cluster-providers](https://github.com/blairham/cluster-providers) runtime. chaos-lab has no cluster
code of its own.

## backends.yaml

chaos-lab reads `backends.yaml` from the work dir (`-work-dir`, the current directory by default) and
from `$XDG_CONFIG_HOME/chaos-lab/backends.yaml` (`~/.config`, or the platform's config directory).
The project's file is layered over the user's. With neither file, the default backend is a kind cluster.
[examples/backends.yaml](../../examples/backends.yaml) is a complete one, kept valid by a test:

```yaml
default: local
defaults:
  addons:
    - name: chaosmesh
    - name: prometheus
backends:
  local:
    cluster: {provider: kind}
    blocks: {chaos-lab: {cluster: chaos-lab}}
  container:
    cluster: {provider: k3s}
    addons:
      - {name: chaosmesh, options: {socketPath: /run/k3s/containerd/containerd.sock}}
  shared:
    cluster:
      provider: existing
      options: {kubeconfig: /home/me/.kube/config}
    vcluster: true
    addons:
      - {name: chaosmesh, options: {placement: cluster}}
      - {name: prometheus, options: {relay: true}}
    blocks:
      chaos-lab: {cluster: chaos-lab-run, host: dev}
```

The keys are stack-spec's ([its reference](https://github.com/blairham/stack-spec/blob/main/docs/reference/backends.md)):
`default`, `defaults` (merged under every backend), and per backend `cluster` (`provider` and its
`options`), `vcluster` (`true`, or the vcluster provider's options), `addons` (each with `name`,
`options` and `enabled`), `engine` and `engineOptions`, and `blocks`.

### Providers, add-ons and the engine

| Kind | Compiled in | From the plugin registry |
| --- | --- | --- |
| cluster provider | `kind`, `existing`, `docker` | `k3s`, `eks`, `vcluster` (the layer under `vcluster: true`) |
| add-on | | `chaosmesh` (offers `chaos-mesh`, `kill-in-place`, `network-partition`, `network-delay`, `cpu-stress`, `memory-stress`), `prometheus` (offers `container-usage`) |
| stack engine | | `k8s-rigging`, the default when a backend names none; `docker-compose` for a `docker` backend |

Plugins come from `ghcr.io/blairham`, signed keyless and pinned in `chaos-lab.lock` (see
[Configuration](config.md#plugins-and-the-lock)). A backend may also list more plugins under the
file's `plugins:` key.

### Add-ons on k3s and under a vcluster

Two backends need an add-on option to give chaos-lab what it can use:

- **k3s** runs its own containerd at `/run/k3s/containerd/containerd.sock`. Give `chaosmesh` that
  `socketPath`, or its faults are never injected.
- **Under `vcluster: true`** both add-ons install on the host by default, where the nodes are, and
  chaos-lab, which sees only the vcluster, finds neither. Set `chaosmesh`'s `placement: cluster` to
  install Chaos Mesh in the vcluster, and `prometheus`'s `relay: true` to keep Prometheus on the host
  behind a relay in the vcluster, which is the endpoint chaos-lab reads. A run that finds an add-on
  already on the host leaves it there.

### Docker backends

A `docker` backend runs the stack as containers on a Docker daemon, with no cluster:

```yaml
backends:
  compose:
    cluster: {provider: docker}
    engine: docker-compose
```

The `docker` provider attaches to a daemon and owns nothing: the endpoint comes from its options,
`DOCKER_HOST`, a docker context, or the default socket. The `docker-compose` engine
([compose-rigging](https://github.com/blairham/compose-rigging)) deploys the stack as a compose
project named after the run, and chaos-lab drives it with the **docker Target** through the Engine
API. A component is its service's containers, by the engine's labels; it is ready when its containers
run and, with a healthcheck, are healthy. The engine scales and restarts services.

What each capability is on docker:

| Capability | On docker |
| --- | --- |
| `kill-in-place` (HardKill) | the container's process is SIGKILLed from the host, so the daemon sees a crash and its restart policy (the engine's `unless-stopped`) brings the same container back; a container with no restart policy is refused |
| `network-partition`, `network-delay` | `tc` in the container's network namespace: loss to the other component's addresses (`to`, `from`, `both`), or latency on every interface |
| `cpu-stress`, `memory-stress` | workers placed in the container's cgroup, so `container-usage` sees them. CPU load is whole CPUs: `load` must be 100 |
| `pause` | the Engine API's pause and unpause, which Kubernetes cannot do |
| `container-usage` | the daemon's stats: CPU seconds and working-set memory |
| `chaos-mesh`, `metrics-scrape`, `kafka-admin`, `redis` | not offered, with the reason in `TargetInfo.unavailable` |

Without `kill-in-place`, HardKill removes the containers and the engine replaces them.

**The privileged helpers.** Everything in the first three rows above is done by short-lived helper
containers the docker Target starts: `--privileged`, in the host's pid and cgroup namespaces, from a
pinned `alpine` image, labeled `io.github.blairham.chaos-lab.helper`. Such a container can see and
signal every process on the daemon's host and is root-equivalent there. On a local daemon that you
already control, that is your own machine's root by another name. On a **remote** daemon it is root
on that host, whatever else runs there. Turn them off with:

```yaml
blocks:
  chaos-lab:
    docker:
      privilegedHelpers: false
```

Then no helper ever runs. HardKill replaces containers, and `kill-in-place`, `network-partition`,
`network-delay`, `cpu-stress` and `memory-stress` are reported unavailable with the reason
"privileged helpers disabled", so a scenario that needs them is skipped. `pause` and everything else
still work. A stressor stops by itself when its container dies, and after its fault's duration (or an
hour when it names none), so a run that dies before reverting does not leave one running.

### The chaos-lab block

`blocks.chaos-lab` holds what only chaos-lab reads:

| Key | Meaning |
| --- | --- |
| `cluster` | the name of the cluster the run makes or finds (the vcluster, under `vcluster: true`); default `chaos-lab` |
| `host` | the host cluster's name under `vcluster: true`; for `existing`, its kubeconfig context |
| `docker.privilegedHelpers` | `false` turns off the docker Target's privileged helpers (see [Docker backends](#docker-backends)); default `true` |
| `prometheus` | a Prometheus the cluster's owner runs, as `<namespace>/<service>:<port>` in the cluster the run uses (the vcluster, under `vcluster: true`) or a URL this machine reaches, used in place of the `prometheus` add-on's; it counts as offering `container-usage` |

## Choosing and overriding

```sh
chaos-lab run -s HardKillRecovery -backend local --set component=web
chaos-lab run -s HardKillRecovery -backend local -no-addon prometheus
chaos-lab run -s HardKillRecovery -cluster k3s -vcluster
chaos-lab run -s HardKillRecovery -backend shared -backend-set cluster.kubeconfig=$HOME/.kube/ci
CHAOS_LAB_SET='addons.chaosmesh.namespace=chaos-testing' chaos-lab run -s NetworkPartitionRecovery -backend local
```

- `-backend` names a backend; without it, the files' `default`, and with no default, a kind cluster.
- `-cluster`, `-engine`, `-vcluster`/`-no-vcluster` and `-addon`/`-no-addon` override the backend's
  choices.
- `-backend-set path=value` overrides one option: `cluster.<key>`, `engine.<key>`, `vcluster.<key>`,
  `addons.<name>.<key>` or `blocks.chaos-lab.<key>`. `CHAOS_LAB_SET` holds more, `;`-separated, and
  the flags win. (`--set` is the scenario's parameters, never the backend's.)
- An unknown backend, provider, add-on or option is an error naming it, before anything is made.

The run record's `mode` is the backend's name, so `history -coverage -by-mode` compares backends.

## What a run makes, and what it removes

A run:

1. resolves the backend, and gates: a capability the scenario requires that neither the Target nor
   the backend's add-ons can offer is a SKIP, and nothing is made;
2. brings the cluster up (creates it if the provider can and it is missing, otherwise finds it),
   layers the vcluster, and installs the add-ons;
3. deploys the stack (`-stack` files, or the scenario's declared `Stack`) with the engine, named after
   the run id;
4. builds the environment descriptor from what the engine reports: the namespace, each service's
   pod selector and controller, its HTTP port and readiness path, the Prometheus and Kafka endpoints;
5. runs the scenario, then tears down.

Teardown removes **only what this run created**:

- the stack it deployed;
- the cluster, and the vcluster's host, only when this run created them. A cluster that was already
  there is kept, whether an `existing` one or a kind cluster from an earlier run;
- on a kept cluster, the add-ons this run installed, last first. Add-ons that were already installed
  are left alone.

`-keep` skips the teardown. A run that fails before its cluster has a session leaves what was made
for the next run to find.

## Attaching

`-attach` runs against an environment that already exists and creates and removes nothing. Describe
it with flags or an `-environment` file ([Environments](environment.md)), or name a stack the
backend's engine deployed earlier with `-attach-name <name>`: chaos-lab then opens the backend's
existing cluster without ever creating it, installs nothing, and reads the descriptor from the
engine.

```sh
chaos-lab run -s HardKillRecovery -backend local -attach -attach-name shop --set component=web
```

The engine cannot report a service's HTTP port or ready path, so pass the stack file the environment
was brought up from with `-stack`: an attached run reads them from its readiness probes and deploys
nothing from it. An engine that records an owner (docker-compose does) finds the environment only
under it: a `-keep` run's environment is chaos-lab's, and the run prints the command to attach to it.

```sh
chaos-lab run -s HardKillRecovery -stack stack.yaml --set component=web -keep
# --keep: environment chaos-1f2e3d4c5b will be left standing; attach to it with
#   -attach -attach-name chaos-1f2e3d4c5b -attach-owner chaos-lab
chaos-lab run -s NetworkPartitionRecovery -stack stack.yaml --set component=web --set dependency=api \
  -attach -attach-name chaos-1f2e3d4c5b -attach-owner chaos-lab
```
