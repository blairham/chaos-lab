# kind-compose-basic

A small environment for chaos-lab through
[kind-compose-provider](https://github.com/blairham/kind-compose-provider): redis (appending every
write to a `/data` volume) plus a two-replica `api` that serves `/ready` (200 only
while redis answers a read) and `/write` (200 only while redis accepts a SET) on 8080. Every service has
`restart: always`, because kind-compose runs bare pods on kind and a killed container only comes
back under a restart policy. The api image is distroless: no shell, so faults go through Chaos
Mesh, which the provider installs on kind clusters.

| File | |
| --- | --- |
| `compose.yaml`, `api/` | the environment (plain compose: `docker compose config` accepts it too) |
| `kind-compose.yml` | targets `lab` (a shared scratch cluster, `kind-chaos-lab`) and `ephemeral` (a cluster per run) |
| `container-kill.yaml` | a manual `PodChaos` container-kill, to see the mechanism by hand |

## Run it

From the chaos-lab root, after `make build examples`, with `kind-compose` (with `describe`)
installed (chaos-lab fetches `kind-compose-provider` from the registry on first use):

```sh
# From nothing back to nothing: the run gets its own cluster, deleted at the end.
./build/chaos-lab run -s HardKillRecovery --set component=api -provider kind-compose \
  -provider-opt project-directory=examples/environments/kind-compose-basic \
  -provider-opt target=ephemeral

# Faster to iterate: a shared cluster that outlives the runs (each run is a namespace on it).
./build/chaos-lab run -s HardKillRecovery --set component=api -provider kind-compose \
  -provider-opt project-directory=examples/environments/kind-compose-basic
```

Either way the provider creates the cluster if needed, installs a pinned Chaos Mesh on it, and
tears the run's project down afterwards (`down -v --rmi local`). `HardKillRecovery` kills both api
containers; the pods keep their names and UIDs, their restart counts rise, and the run passes.

The other example scenarios run against it the same way, with their own `--set`s:

| Scenario | Sets | Evidence |
| --- | --- | --- |
| `HardKillRecovery` | `component=api` | same pod UIDs, restarts up |
| `NetworkPartitionRecovery` | `component=api`, `dependency=redis` | `/ready` 503 while cut off, 200 after |
| `NetworkDelayIsVisible` | `component=api` | readiness slower by the injected latency, then fast |
| `DiskFaultRecovery` | `component=api`, `store=redis`, `volume=/data` | writes refused, reads go on, writes recover (on arm64 needs Chaos Mesh 2.8.10 or newer; skips with the reason otherwise) |
| `CPUStressStaysReady` | `component=api` | stays ready; the stress is Chaos Mesh's AllInjected |

The shared `lab` cluster stays until you delete it:

```sh
kind delete cluster --name chaos-lab
```
