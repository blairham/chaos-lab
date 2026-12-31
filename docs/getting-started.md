# Getting started

This runs a scenario twice. First, on a [kind](https://kind.sigs.k8s.io) cluster that chaos-lab
creates, deploys a stack to, and deletes. Then, attached to a Deployment you make by hand, which
chaos-lab leaves as it found it. Along the way it shows a SKIP and reads the history. Then it runs the
same scenario on a docker daemon, with no cluster at all.

You need Go, docker, [kind](https://kind.sigs.k8s.io) and `kubectl`. The docker part needs only Go
and a docker daemon.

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

## 2. A run on a cluster chaos-lab makes

Write a stack, the services the scenario runs against, as `stack.yaml` (stack-spec's format):

```yaml
name: shop
services:
  web:
    image: nginx:1.27-alpine
    replicas: 2
    ports: [{name: http, container: 80}]
    readiness: {http: {port: http, path: /}, interval: 2s, retries: 15}
```

The HTTP readiness probe also tells chaos-lab which port and path to poll. Then pin the plugins a run
needs (the cluster providers, add-ons and stack engine, from `ghcr.io/blairham`, signature-checked)
and run:

```sh
./build/chaos-lab init
./build/chaos-lab run -s HardKillRecovery -stack stack.yaml --set component=web
```

With no `backends.yaml`, the backend is a kind cluster named `chaos-lab`. The run creates it, deploys
the stack with the `k8s-rigging` engine, kills `web`'s pods, checks they come back, and then deletes
the stack and the cluster, because this run created them:

```text
  > bringing up backend kind (cluster chaos-lab)
  > deploying 1 services with k8s-rigging
  ...
  > every service is ready
  > hard-killing 2 pod(s) of web: [web-f74fb8856-29znw web-f74fb8856-b2459]
  > after recovery: 2 pod(s) [web-f74fb8856-g5pt7 web-f74fb8856-xw9sf]
  > kill evidence: 0 restarted in place, 2 replaced
  > tearing down environment chaos-20245ac49f
  ...
  > deleting cluster chaos-lab, which this run created
PASS  HardKillRecovery  web recovered from a hard kill within 1m0s
```

The first run downloads kind's node image; after that it takes under a minute.

It exits 0. A cluster that was already there is never deleted: name one in `backends.yaml` and
chaos-lab removes only what the run put on it. [Backends](reference/backends.md) covers k3s, EKS,
existing clusters, a vcluster per run, and the `chaosmesh` and `prometheus` add-ons.

## 3. A cluster and something to break, by hand

```sh
kind create cluster --name chaos-lab-gs
kubectl create namespace shop
kubectl -n shop create deployment api --image=nginx:1.27-alpine --port=80
kubectl -n shop rollout status deployment/api
```

kind adds the context `kind-chaos-lab-gs` to your kubeconfig. `kubectl create deployment` labels the pods
`app=api`.

## 4. Describe the environment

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

## 5. Attach and run

```sh
./build/chaos-lab run -s HardKillRecovery --set component=api -attach -environment shop.yaml
```

`-attach` runs against what already exists, creating and deleting nothing. `--set` passes the
scenario its parameters. Without Chaos Mesh in the cluster, HardKill deletes the pod with no grace
period, and the Deployment replaces it:

```text
2026/12/29 13:08:02 INFO container usage is unavailable reason="the environment names no prometheus endpoint"
  > hard-killing 1 pod(s) of api: [api-7cc49d68c7-86bqt]
  > after recovery: 1 pod(s) [api-7cc49d68c7-z7n65]
  > kill evidence: 0 restarted in place, 1 replaced
PASS  HardKillRecovery  api recovered from a hard kill within 1m0s
```

It exits 0. With Chaos Mesh installed, HardKill kills the containers in place instead, and the
evidence line counts pods restarted in place.

## 6. A scenario the environment cannot run

`CPUStressStaysReady` needs Chaos Mesh to burn CPU and Prometheus to measure it. This cluster has
neither:

```sh
./build/chaos-lab run -s CPUStressStaysReady --set component=api -attach -environment shop.yaml
```

```text
SKIP  CPUStressStaysReady  environment "kind-chaos-lab-gs" lacks required capabilities: [chaos-mesh container-usage] (container-usage: the environment names no prometheus endpoint)
```

A SKIP exits 0, since nothing failed. In CI, add `-fail-on-skip` and it exits 2: a check that skipped
checked nothing. On a backend with the `chaosmesh` and `prometheus` add-ons, the same scenario runs.

## 7. The history

Every run is recorded in `~/.chaos-lab/history.jsonl`, newest first in `history`:

```sh
./build/chaos-lab history
```

```text
WHEN                 STATUS  SCENARIO             MODE  BACKEND      SUMMARY
2026-12-29 13:08:04  SKIP    CPUStressStaysReady  -     attach/kube  environment "kind-chaos-lab-gs" lacks required capabilities: ...
2026-12-29 13:08:04  PASS    HardKillRecovery     -     attach/kube  api recovered from a hard kill within 1m0s
2026-12-29 13:07:19  PASS    HardKillRecovery     kind  kind/kube    web recovered from a hard kill within 1m0s
```

`MODE` is the backend a run used: with no `backends.yaml` it is named after its provider, and an
attached run has none (`-`).

```sh
./build/chaos-lab history -coverage
```

```text
SCENARIO             BACKENDS                         NOTE
CPUStressStaysReady  attach/kube=SKIP                 skipped on every backend
HardKillRecovery     attach/kube=PASS kind/kube=PASS
```

`-coverage` shows the latest status of each scenario on each backend, and exits 2 because one was
skipped everywhere.

## 8. Clean up

```sh
kind delete cluster --name chaos-lab-gs
```

chaos-lab left nothing behind: the provisioned run deleted the cluster it made, the attached run
created nothing, and the pod it killed was replaced by the Deployment.

## 9. The same run on a docker daemon

A backend can be a docker daemon instead of a cluster: the `docker` provider uses the daemon
`DOCKER_HOST` names, else the docker context's, and the `docker-compose` engine runs the stack as a
compose project. Add the backend to a `backends.yaml` beside `stack.yaml`:

```yaml
default: docker
backends:
  docker:
    cluster: {provider: docker}
    engine: docker-compose
```

and pin the engine and run the same scenario on the same stack:

```sh
./build/chaos-lab init
./build/chaos-lab run -s HardKillRecovery -stack stack.yaml --set component=web
```

```text
  > bringing up backend docker (the provider's docker daemon)
  > deploying 1 services with docker-compose
  > checking the stack
  > services.web.readiness.http: compose has no HTTP probe: the healthcheck runs inside the container through /bin/sh with the first of wget, curl, nc and bash the image has, and fails naming them when it has none
  > starting compose project "chaos-d504acfa01"
  ...
  > web: web is ready
  > environment "chaos-d504acfa01" is up
  > hard-killing 2 pod(s) of web: [chaos-d504acfa01-web-1 chaos-d504acfa01-web-2]
  > after recovery: 2 pod(s) [chaos-d504acfa01-web-1 chaos-d504acfa01-web-2]
  > pod chaos-d504acfa01-web-1: same uid, restarts 0 -> 1
  > pod chaos-d504acfa01-web-2: same uid, restarts 0 -> 1
  > kill evidence: 2 restarted in place, 0 replaced
  > tearing down environment chaos-d504acfa01
  > removing compose project "chaos-d504acfa01"
  ...
  > environment "chaos-d504acfa01" is down
PASS  HardKillRecovery  web recovered from a hard kill within 1m0s
```

The containers were killed in place and restarted by their restart policy, where kind replaced the
pods. The kill comes from a short-lived **privileged helper** container in the host's pid
namespace, because `docker kill` counts as a manual stop and no restart policy would fire. Helpers
also deliver the network partition, network delay and CPU and memory stress; see
[Docker backends](reference/backends.md#docker-backends) for what they can see on the daemon's host
and how to turn them off. With them off, a scenario that needs one is skipped before anything is
stood up:

```sh
./build/chaos-lab run -s NetworkDelayIsVisible -stack stack.yaml --set component=web \
  -backend-set blocks.chaos-lab.docker.privilegedHelpers=false
```

```text
SKIP  NetworkDelayIsVisible  backend "docker" cannot offer required capabilities: [network-delay]
```

`-keep` leaves the environment standing and says how to attach to it. An attached run creates and
removes nothing; it reads the HTTP port and ready path from the same `-stack` file:

```sh
./build/chaos-lab run -s HardKillRecovery -stack stack.yaml --set component=web -keep
```

```text
  > --keep: environment chaos-36c0de92c6 will be left standing; attach to it with -attach -attach-name chaos-36c0de92c6 -attach-owner chaos-lab
PASS  HardKillRecovery  web recovered from a hard kill within 1m0s
```

```sh
./build/chaos-lab run -s HardKillRecovery -stack stack.yaml --set component=web \
  -attach -attach-name chaos-36c0de92c6 -attach-owner chaos-lab
docker compose -p chaos-36c0de92c6 down
```

The attached run passes and leaves both containers running; `docker compose down` removes the kept
environment when you are done with it.

## Next

- [Backends](reference/backends.md): k3s, EKS and existing clusters, a vcluster per run, add-ons, and
  what a run removes.
- [Environments](reference/environment.md): Prometheus for CPU and memory, Kafka and Redis endpoints,
  and remote clusters.
- [Writing scenarios](reference/scenarios.md): your own checks, in Go or .NET.
- [Migrating from providers](migrating-from-providers.md): from `-mode` and `-provider`.
