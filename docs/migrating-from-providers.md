# Migrating from providers (before v0.14.0)

Until v0.14.0, chaos-lab got its environments from **provider plugins** (`kind-compose-provider`,
`k3s-provider`) chosen with `-provider`, or with `-mode` from the `modes` in `chaos-lab.yaml`. From
v0.14.0, environments are **backends** in `backends.yaml`, the file every tool on
[stack-spec](https://github.com/blairham/stack-spec) reads. chaos-lab brings a backend's cluster up
through the [cluster-providers](https://github.com/blairham/cluster-providers) runtime, installs its
add-ons, and deploys the scenario's stack with a stack engine. There are no provider plugins any more,
and both provider repositories are archived.

Nothing is translated for you. An old config or flag is an error that says what to write instead.

## What changed

| Before | From v0.14.0 |
| --- | --- |
| `modes:` and `default-mode:` in `chaos-lab.yaml` | `backends:` and `default:` in `backends.yaml` |
| `-mode <name>`, `-m` | `-backend <name>` |
| `-mode-opt key=value`, `-provider-opt key=value` | `-backend-set key=value` (stack-spec's override syntax), or `CHAOS_LAB_SET` |
| `-provider kind-compose` | a backend with `cluster: {provider: kind}` |
| `-provider k3s` | a backend with `cluster: {provider: k3s}` |
| `requires.providers` | gone: the plugins a backend needs (cluster providers, add-ons, the engine) are pinned in `chaos-lab.lock` by `chaos-lab init` |
| the provider's `file` option (a compose file) | `-stack <file>`, a stack-spec `stack.yaml` |
| the provider's `http-port.<svc>`, `ready-path.<svc>` | the service's `readiness: {http: {port, path}}` in the stack file |
| Chaos Mesh and Prometheus installed by the provider on kind | `addons: [{name: chaosmesh}, {name: prometheus}]` on the backend |
| a vcluster per run (kind-compose), with Chaos Mesh inside it and Prometheus on the host behind a relay | `vcluster: true` on the backend, with `chaosmesh`'s `placement: cluster` and `prometheus`'s `relay: true` |
| Chaos Mesh on k3s (k3s-provider) | `chaosmesh`'s `socketPath: /run/k3s/containerd/containerd.sock` |
| `chaos-lab modes`, `chaos-lab providers describe` | gone; `chaos-lab providers list` shows the pinned plugins |
| `sdk/go/provider`, `sdk/go/rig` | gone; a declared `Stack` is rendered by `sdk/go/stackrender` |
| the `Environment` gRPC service | removed from `chaos.proto`; its message names are retired and never reused |

`-attach` with `-context`, `-namespace` and `-component`, or an `-environment` file, works exactly as
before.

## The error you will see

Run v0.14.0 with an old config and it stops before doing anything:

```text
modes, default-mode and requires.providers were removed in v0.14.0: environments come from
backends.yaml now (https://github.com/blairham/chaos-lab/blob/main/docs/migrating-from-providers.md).
A backends.yaml to start from, beside your stack or in $XDG_CONFIG_HOME/chaos-lab/backends.yaml:

default: local
backends:
  local:
    # was provider kind-compose, target=kind: set this provider's options from its reference
    cluster: {provider: kind}
    addons: [{name: chaosmesh}, {name: prometheus}]

Then delete modes, default-mode and requires from the config, and run with -backend <name> instead
of -mode <name>.
```

The snippet is written from your own modes, one backend per mode, with each old option quoted in a
comment. Old options do not map one-to-one onto a cluster provider's options, so check each against
the provider's reference in cluster-providers.

`-mode`, `-provider`, `-mode-opt` and `-provider-opt` on the command line are the same kind of error.

## Step by step

1. Save the snippet as `backends.yaml`, next to your stack files (chaos-lab reads it from `-work-dir`,
   the current directory by default) or in `$XDG_CONFIG_HOME/chaos-lab/backends.yaml`.
2. Remove `modes`, `default-mode` and `requires` from `chaos-lab.yaml`. What is left (`mirrors`,
   `trust`) is optional, and so is the file.
3. If your runs used a compose file, write the same services as a stack-spec `stack.yaml` and pass it
   with `-stack stack.yaml`. Give each service an HTTP readiness probe on the port the HTTP primitives
   should use. A scenario that declares its environment (`Rig()`) needs no file.
4. Run `chaos-lab init` to pin the plugins the backends need in `chaos-lab.lock`, and commit the lock.
   In CI (`CI` set) a run never changes the lock, so pin before CI does.
5. Replace `-mode <name>` with `-backend <name>`.

[examples/backends.yaml](../examples/backends.yaml) has a kind backend, a k3s backend, and an existing
cluster with a vcluster per run.

## What a run removes

A provider used to tear down whatever it decided was its own. The runtime keeps one rule: **a run
removes only what that run created.**

- The stack it deployed is removed.
- A cluster, or a vcluster's host, is deleted only when this run's Up created it. A cluster that was
  already there, whether a kind cluster from an earlier `-keep` run or an existing cluster, is kept.
- On a kept cluster, the add-ons this run installed are uninstalled, last first. Add-ons that were
  already installed before the run are left alone.
- `-attach` installs nothing and removes nothing.

## Not carried over yet

- **Docker-only environments.** A backend whose provider makes docker sessions (`docker`) is refused
  until chaos-lab has a docker Target ([#112](https://github.com/blairham/chaos-lab/issues/112)).
- **AWS-shaped stand-ins.** kind-compose could stand up Redis and Kafka stand-ins at AWS names from a
  kind-aws file. No add-on that provides them is published yet
  ([#119](https://github.com/blairham/chaos-lab/issues/119)). Point `-attach` endpoints at stand-ins
  you run yourself until then.
- **Knobs the stack model cannot express.** `build_secrets`, `tls` beside `readiness_http_path`, and a
  `restart` other than `always` are refused with the stack-spec issue that tracks each
  ([Writing scenarios](reference/scenarios.md#declaring-the-environment)).
