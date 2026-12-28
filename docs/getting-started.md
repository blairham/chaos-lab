# Getting started

This runs a scenario against a Deployment on a local [kind](https://kind.sigs.k8s.io) cluster: it
hard-kills the Deployment's pod and checks a replacement comes back ready. Then it runs a scenario the
environment cannot support, to show a SKIP, and reads the history. It attaches to an environment you
make by hand, so no provider is needed; [Writing providers](reference/providers.md) and
[run modes](reference/config.md) cover the runs where a provider stands the environment up.

You need Go, docker, [kind](https://kind.sigs.k8s.io) and `kubectl`.

## 1. Build chaos-lab and the example scenarios

From a checkout:

```sh
make build examples
```

This builds `build/chaos-lab` and `build/chaos-lab-exec-scenario`, and every Go example scenario into
`bin/plugins/`, which is the plugin dir when you run from the checkout. (`brew install
blairham/tap/chaos-lab` installs the binaries, but the example scenarios come from a checkout.)

```sh
./build/chaos-lab list
```

lists each scenario, the plugin that serves it, and the capabilities it requires:

```text
SCENARIO                     PLUGIN                     REQUIRES                    DESCRIPTION
CPUStressStaysReady          cpustress-scenario         chaos-mesh,container-usage  Burn CPU in a component's pods; assert it stays ready under the load.
...
HardKillRecovery             hardkill-scenario          infra-fault                 SIGKILL every pod of a component; assert it is replaced and ready again within a timeout.
...
```

## 2. A cluster and something to break

```sh
kind create cluster --name chaos-lab-gs
kubectl create namespace shop
kubectl -n shop create deployment api --image=nginx:1.27-alpine --port=80
kubectl -n shop rollout status deployment/api
```

kind adds the context `kind-chaos-lab-gs` to your kubeconfig. `kubectl create deployment` labels the pods
`app=api`.

## 3. Describe the environment

chaos-lab needs to know which pods are the component `api` and how to tell it is ready. Write that in
`shop.yaml`, an environment descriptor:

```yaml
kubeContext: kind-chaos-lab-gs
namespace: shop
components:
  api:
    selector: {app: api}
    httpPort: 80
    readyPath: /        # nginx serves /, not chaos-lab's default /ready
    workloadKind: Deployment
    workloadName: api
```

The same can be said with flags (`-context kind-chaos-lab-gs -namespace shop -component api=app=api -port
api=80 -workload api=Deployment/api`), except the readiness path: with flags alone it is `/ready`,
which nginx answers with a 404, so the scenario would wait out its timeout and FAIL. The
[environment reference](reference/environment.md) lists every field.

## 4. Run a scenario

```sh
./build/chaos-lab run -s HardKillRecovery --set component=api -attach -environment shop.yaml
```

`-attach` runs against what already exists, creating and deleting nothing. `--set` passes the
scenario its parameters. Without Chaos Mesh in the cluster, HardKill deletes the pod with no grace
period, and the Deployment replaces it:

```text
2026/12/28 09:31:54 INFO container usage is unavailable reason="the environment names no prometheus endpoint"
  > hard-killing 1 pod(s) of api: [api-7cc49d68c7-9pzkx]
  > after recovery: 1 pod(s) [api-7cc49d68c7-qxjmr]
  > kill evidence: 0 restarted in place, 1 replaced
PASS  HardKillRecovery  api recovered from a hard kill within 1m0s
```

It exits 0. With Chaos Mesh installed, HardKill kills the containers in place instead, and the
evidence line counts pods restarted in place.

## 5. A scenario the environment cannot run

`CPUStressStaysReady` needs Chaos Mesh to burn CPU and Prometheus to measure it. This cluster has
neither:

```sh
./build/chaos-lab run -s CPUStressStaysReady --set component=api -attach -environment shop.yaml
```

```text
SKIP  CPUStressStaysReady  environment "kind-chaos-lab-gs" lacks required capabilities: [chaos-mesh container-usage] (container-usage: the environment names no prometheus endpoint)
```

A SKIP exits 0, since nothing failed. In CI, add `-fail-on-skip` and it exits 2: a check that skipped
checked nothing.

## 6. The history

Every run is recorded in `~/.chaos-lab/history.jsonl`, newest first in `history` (an excerpt):

```sh
./build/chaos-lab history
```

```text
WHEN                 STATUS  SCENARIO             MODE  BACKEND      SUMMARY
2026-12-28 09:32:01  SKIP    CPUStressStaysReady  -     attach/kube  environment "kind-chaos-lab-gs" lacks required capabilities: ...
2026-12-28 09:31:56  PASS    HardKillRecovery     -     attach/kube  api recovered from a hard kill within 1m0s
```

```sh
./build/chaos-lab history -coverage
```

```text
SCENARIO             BACKENDS          NOTE
CPUStressStaysReady  attach/kube=SKIP  skipped on every backend
HardKillRecovery     attach/kube=PASS
```

`-coverage` shows the latest status of each scenario on each backend, and exits 2 because one was
skipped everywhere.

## 7. Clean up

```sh
kind delete cluster --name chaos-lab-gs
```

chaos-lab left nothing in the cluster: the attached run created nothing, and the pod it killed was
replaced by the Deployment.

## Next

- [Environments](reference/environment.md): Prometheus for CPU and memory, Kafka and Redis endpoints,
  and remote clusters.
- [Configuration and run modes](reference/config.md): let a provider stand the environment up, by
  name.
- [Writing scenarios](reference/scenarios.md): your own checks, in Go or .NET.
