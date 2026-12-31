# Environments

A run needs an **environment descriptor**: which cluster, which namespace, which pods make up each
component, and where its data stores are. A run on a backend builds one from what the stack engine
deployed ([Backends](backends.md)); with `-attach` you give it, as flags or as an `-environment` file. chaos-lab builds its Kubernetes Target from the
descriptor alone.

## The descriptor

`-environment <path>` reads an `EnvironmentDescriptor` as YAML or JSON, with the proto's JSON field
names. Flags override what it sets.

```yaml
kubeContext: kind-dev          # required: the current context is never used
kubeconfig: /path/to/config    # default: kubectl's loading rules
namespace: shop                # every component that does not name its own
components:
  api:
    selector: {app: api}       # the label selector of its pods
    namespace: shop            # optional, per component
    workloadKind: Deployment   # Deployment or StatefulSet: what Scale and GracefulStop act on
    workloadName: api
    httpPort: 8080             # the container port HTTP primitives reach; default the container's first
    httpTls: false             # true: HTTP primitives on that port use https, unverified
    container: api             # for logs and exec; default the one named like the component, else the only one
    readyPath: /ready          # HttpReady's path; default /ready
endpoints:                     # see Endpoints below
  prometheus: monitoring/prometheus-server:80
capabilityNames: [my-cap]      # capabilities the environment adds
label: dev                     # reported as the Target's label
kubeletUsage: false            # read CPU and memory from kubelets instead of Prometheus
```

The same with flags:

| Flag | Field |
| --- | --- |
| `-context=<name>` | `kubeContext` |
| `-kubeconfig=<path>` | `kubeconfig` |
| `-namespace=<name>` | `namespace` |
| `-component=<name>=<label>=<value>[,...]` | a component and its `selector` (repeatable) |
| `-port=<name>=<port>` | a component's `httpPort` |
| `-workload=<name>=<Deployment\|StatefulSet>/<object>` | a component's `workloadKind` and `workloadName` |
| `-prometheus=<namespace>/<service>:<port> \| <url>` | `endpoints.prometheus` |
| `-endpoint=<key>=<value>` | an entry of `endpoints` (repeatable) |
| `-kubelet-usage` | `kubeletUsage` |
| `-capability=<name>` | an entry of `capabilityNames` (repeatable) |

There is no flag for `readyPath`, `container` or `httpTls`: use the file. Prefer the file for a
password too, since a flag is visible to other users of the machine.

## What the Target offers

| Capability | Offered when |
| --- | --- |
| `infra-fault`, `pod-scoped`, `exec`, `metrics-scrape` | always: the Target's built-ins |
| `chaos-mesh` | Chaos Mesh's `podchaos` CRD is served **and** an available `chaos-controller-manager` Deployment is found. CRDs alone are what `helm uninstall` leaves, so they do not count |
| `kill-in-place`, `network-partition`, `network-delay`, `cpu-stress`, `memory-stress` | `chaos-mesh` is offered: HardKill and the generic faults go through it |
| `pause` | never: Kubernetes cannot freeze a container |
| `container-usage` | a Prometheus that scrapes cAdvisor answered and found the environment's own containers (or `kubeletUsage`) |
| `kafka-admin` | every broker the metadata names answered |
| `redis` | the server (every shard's nodes, in cluster mode) answered PING |

An environment's own claim of `container-usage`, `kafka-admin` or `redis` is ignored: they are
offered only when the endpoint answered. Any other name in `capabilityNames` is added as it is. When one is not, a scenario that needs it is
a SKIP quoting the reason.

**HardKill** is a Chaos Mesh container-kill of the component's pods when `chaos-mesh` is offered: the
pods keep their names and restart in place. Without it, HardKill deletes the pods with no grace period,
and refuses if a pod has no controller to replace it.

**Generic faults** (`InjectFault`, `RevertFault`) are Chaos Mesh experiments on the component's pods:
`network-partition` a NetworkChaos partition (from `target_component` when given), `network-delay` a
NetworkChaos delay, `cpu-stress` and `memory-stress` a StressChaos. InjectFault returns once Chaos Mesh
reports the experiment injected, and deletes one that does not inject; RevertFault returns once it is
gone. A fault that is not offered is FailedPrecondition, with the same reason `TargetInfo.unavailable`
gives.

**Chaos Mesh experiments** (PodChaos, NetworkChaos, StressChaos, IOChaos, DNSChaos, HTTPChaos,
TimeChaos) scoped by `component` get their selectors from the descriptor, pinned to the environment's
namespaces. A selector written by hand that names no namespaces is pinned to the namespace of the
component its labels match, and pods named without a namespace are found in the environment's
namespaces. IOChaos is refused on arm64 nodes: Chaos Mesh's arm64 chaos-daemon images, through 2.8.9,
ship an x86-64 `toda`, so the experiment would never inject.

## Endpoints

An address in `endpoints` is either one this machine dials as it is (`host:port`; for Prometheus a
URL) or a Service in the cluster, `<namespace>/<service>:<port>` (the port by number or name), reached
by a port-forward to one of its Running pods.

- **`prometheus`**: where container CPU and memory come from. It must scrape the kubelets' cAdvisor
  metrics. Inside a vcluster, use the host's Prometheus through a relay pod
  ([an example](../../internal/kubetarget/testdata/prometheus-relay.yaml)).
- **`kafka`**: comma-separated bootstrap servers. In AWS, MSK; locally, a stand-in at the same names.
- **`redis`**: `host:port`. In AWS, ElastiCache; a host starting `clustercfg.` is a cluster.

Their settings are keys beside them, prefixed `kafka.` or `redis.`. An unknown key under either
prefix is an error, so a typo is never a silent plaintext client.

| key | meaning |
| --- | --- |
| `tls` | `true`: dial TLS. Any `tls_*` key turns it on too. |
| `tls_server_name` | the name certificates are checked against; default the dialed host, never the forward's 127.0.0.1 |
| `tls_ca` | a PEM bundle, inline or a file path; default the system roots |
| `tls_insecure_skip_verify` | `true`: no certificate check (self-signed stand-ins) |
| `username`, `password` | Redis: the ACL user and AUTH token. Kafka: SASL credentials. |
| `sasl_mechanism` (kafka only) | `SCRAM-SHA-512` (default, MSK's), `SCRAM-SHA-256`, `PLAIN`, or MSK's IAM: `AWS_MSK_IAM` or `OAUTHBEARER` |
| `aws_access_key_id`, `aws_secret_access_key`, `aws_session_token` (kafka only) | IAM: static credentials; without them, the standard AWS chain |
| `aws_region` (kafka only) | IAM: the region `OAUTHBEARER` signs in; default the chain's |
| `broker_map` (kafka only) | `<advertised host>[:<port>]=<namespace>/<service>[:<port>],...`: the Service that answers for each broker name |
| `cluster` (redis only) | `true`: a cluster, whatever the endpoint is called; `false` overrides a `clustercfg.` name |
| `node_map` (redis only) | `<node host>[:<port>]=<namespace>/<service or pod.service>[:<port>],...`: where each cluster node is reached |

MSK IAM always uses TLS, as MSK offers IAM only over TLS, and refuses `username` beside it.

**Brokers by their advertised names.** A Kafka client dials the bootstrap only for metadata, then each
broker at the address it advertises, which inside a cluster does not resolve on your machine. With an
in-cluster bootstrap, chaos-lab resolves each advertised address (a pod IP or a cluster DNS name)
through the API server and forwards to it. A stand-in that advertises AWS names only the cluster's DNS
rewrites takes `kafka.broker_map`, and is then reached at those names, with TLS still checking them.

## Remote clusters

chaos-lab runs on your machine or in CI and reaches the cluster through its API server, with your
kubeconfig's credentials (on EKS, your IAM role). It installs nothing there.

```sh
chaos-lab run -s CPUStressStaysReady --set component=api \
  -attach -context my-eks -namespace shop -component api=app=api -port api=8080 \
  -prometheus monitoring/prometheus-server:80
```

- [remote-rbac.yaml](../remote-rbac.yaml) is the role it needs, limited to the namespace under test
  and Prometheus's. A test runs the conformance suite as a user with only that role.
- **Network, stress and disk faults** need Chaos Mesh already in the cluster; container CPU and memory
  need a Prometheus already in it. Without them those scenarios are skipped.
- `-kubelet-usage` reads CPU and memory from the kubelets instead. It needs `get` on `nodes/proxy`,
  which can run commands in any pod: for a throwaway cluster, not a shared one.
- A pod that is not ready says why when the platform does: a container's waiting reason, else its
  latest warning event. Inside a vcluster that is the only place a pod the host refuses (quota, pod
  security) surfaces.
