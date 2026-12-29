# Configuration

chaos-lab reads two files, and needs neither:

- **`backends.yaml`**: where environments run. See [Backends](backends.md).
- **`chaos-lab.yaml`**: where plugins come from and whom to trust for them (this page).

## The config file

The config is the first of: `-config <path>`, `$CHAOS_LAB_CONFIG`, `./chaos-lab.yaml`, and
`$XDG_CONFIG_HOME/chaos-lab/config.yaml` (`~/.config` when unset). A path you name must exist. It is
decoded strictly, so an unknown key is an error and exits 1.
[examples/chaos-lab.yaml](../../examples/chaos-lab.yaml) is a complete one, kept valid by a test:

```yaml
mirrors:
  ghcr.io/blairham: oci-layout:///srv/chaos-lab/mirror
trust:
  - namespace: blairham
    issuer: https://token.actions.githubusercontent.com
    identity: ^https://github\.com/blairham/
```

- `mirrors` reads a registry namespace from somewhere else, such as an OCI layout written by
  `chaos-lab providers mirror` for a machine with no network.
- `trust` replaces the default signer policy: plugins in a namespace must be signed, keyless, by an
  identity that matches the expression, through the issuer.

`modes`, `default-mode` and `requires` were removed in v0.14.0. A config that still has them is an
error that writes out a `backends.yaml` to start from; see
[Migrating from providers](../migrating-from-providers.md).

## Plugins and the lock

A run needs plugins beside chaos-lab itself: the cluster providers that are not compiled in (`k3s`,
`eks`, `vcluster`), the add-ons (`chaosmesh`, `prometheus`) and the stack engine (`k8s-rigging`).
They are OCI artifacts on `ghcr.io/blairham`, signed keyless at their release tags, and chaos-lab is a
host of [plugin-registry](https://github.com/blairham/plugin-registry). Each default plugin is
required within a version range, along with any plugin `backends.yaml` names under `plugins:`. On first
use, chaos-lab resolves each one to the newest version its range allows, verifies the signature,
downloads it, and pins it in `chaos-lab.lock`. The lock sits beside the config, or in the working
directory when there is no config.

Commit the lock. Every run then uses exactly the pinned builds. In CI (`CI` set) the lock is frozen:
a plugin the lock lacks is an error, not a download. Pin before CI runs.

```sh
chaos-lab init                     # pin and fetch every plugin now (-locked: change nothing)
chaos-lab update                   # move pins to the newest versions their ranges allow
chaos-lab providers list           # required, locked, cached and overridden plugins
chaos-lab dev link <path>          # run a local build in place of a pinned plugin
```

Downloads are kept in the store every plugin-registry host shares,
`$XDG_DATA_HOME/plugin-registry/plugins/` (`~/.local/share` by default, macOS included).

## History, coverage and parity

```sh
chaos-lab history                      # recent runs
chaos-lab history -coverage            # latest status per scenario and backend
chaos-lab history -coverage -by-mode   # the same, per backend name
```

Each record's `mode` is the name of the backend it ran on. `-coverage` exits 2 when a scenario was
skipped on every backend. A scenario's result must not depend on the backend. `-parity` checks that
against a file naming the backends (`modes:`), the scenarios, and any known difference with its
reason, and exits 2 unless every scenario passed on every backend. A failure, a skip, a lost
environment or a missing run on one backend counts as a difference, and so does a skip on all of
them. `-from` reads histories from other machines as one:

```sh
chaos-lab history -coverage -by-mode -parity=test/parity/parity.yaml -from=container.jsonl -from=local.jsonl -from=remote.jsonl
```

The [Parity workflow](../../.github/workflows/parity.yml) does this every week, on the backends in
[test/parity/backends.yaml](../../test/parity/backends.yaml): k3s, a vcluster on kind, and a vcluster
on an existing cluster.

## Environment variables

| Variable | What it sets |
| --- | --- |
| `CHAOS_LAB_CONFIG` | the config file |
| `CHAOS_LAB_SET` | backend overrides, `;`-separated `path=value` pairs; `-backend-set` wins |
| `CHAOS_LAB_PLUGIN_DIR` | the plugin dir for scenarios and extensions (else `./bin/plugins` when it exists, else `$XDG_DATA_HOME/chaos-lab/plugins`) |
| `CHAOS_LAB_LOG_LEVEL` | `--log-level`, inherited by every plugin process |
| `CHAOS_LAB_DEV_OVERRIDES` | a dev file naming local builds to run in place of pinned plugins |
| `CI` | the lock is frozen: a plugin it lacks is an error instead of a download |
