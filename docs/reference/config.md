# Configuration and run modes

## The config file

The config is the first of: `-config <path>`, `$CHAOS_LAB_CONFIG`, `./chaos-lab.yaml`, and
`$XDG_CONFIG_HOME/chaos-lab/config.yaml` (`~/.config` when unset). A path you name must exist. It is
decoded strictly: an unknown key, a mode with no provider, a non-scalar option and a default-mode that
is not a mode are errors, and exit 1.

[examples/chaos-lab.yaml](../../examples/chaos-lab.yaml) is a complete one, kept valid by a test:

```yaml
requires:
  providers:
    chaos-lab/provider/kind-compose: "~> 0.7"
    chaos-lab/provider/k3s: "~> 0.1"
default-mode: local
modes:
  local:
    provider: kind-compose
    options: {target: kind}
  remote:
    provider: kind-compose
    options: {context: dev-eks}
  container:
    provider: k3s
```

## Run modes

Tell chaos-lab **how** to run, never the details. A mode is a name in the config that maps to a
provider and its options; the provider does everything behind it (the cluster, AWS stand-ins or real
AWS, the app, teardown). chaos-lab never interprets a mode's name or its options.

```sh
chaos-lab modes                                   # each mode, its provider, and whether that is found
chaos-lab run -s HardKillRecovery -mode remote    # or no -mode: the default-mode
chaos-lab run -s HardKillRecovery -mode local -mode-opt target=kind-ci
```

- `-mode` conflicts with `-provider` and `-provider-opt`: it is an error, never a silent override.
  `-mode-opt key=value` overrides one of the mode's options for a run.
- `-provider` or `-attach` without `-mode` is the explicit form; it never reads the config for a mode,
  so the default-mode does not apply and a broken config cannot stop the run.
- `-mode` with `-attach` attaches through the mode's provider.
- An unknown mode or a provider that is not found is an error and exits 1.
- Each run records its mode beside its backend in `~/.chaos-lab/history.jsonl`.

## Providers and the lock

`requires.providers` names the providers a project uses, each by its registry address and a version
range. On first use chaos-lab resolves each to the newest version the range allows, verifies its
signature, downloads it and pins it in `chaos-lab.lock` beside the config (the working directory when
there is none). Commit the lock. Then every run uses exactly the pinned build, and in CI (`CI` set) a
provider the lock lacks is an error, not a download.

```sh
chaos-lab init                     # pin and fetch everything now (-locked: change nothing)
chaos-lab update                   # move pins to the newest versions their ranges allow
chaos-lab providers list           # required, locked, cached, overridden
```

Where providers come from, the store they are downloaded to, and `dev link` are in
[Writing providers](providers.md#providers-from-the-registry).

## History, coverage and parity

```sh
chaos-lab history                      # recent runs
chaos-lab history -coverage            # latest status per scenario and backend
chaos-lab history -coverage -by-mode   # the same, per mode
```

`-coverage` exits 2 when a scenario was skipped on every backend. A scenario's result must not depend
on the mode. `-parity` checks that against a file naming the modes, the scenarios and any known
difference with its reason, and exits 2 unless every scenario passed in every mode: a failure, a skip,
a lost environment or a missing run in one mode is a difference, and so is a skip in all of them.
`-from` reads histories from other machines as one:

```sh
chaos-lab history -coverage -by-mode -parity=test/parity/parity.yaml -from=container.jsonl -from=local.jsonl -from=remote.jsonl
```

The [Parity workflow](../../.github/workflows/parity.yml) does this weekly, with the released providers,
in `container`, `local` and `remote` mode; its files are in [test/parity](../../test/parity).

## Environment variables

| Variable | What it sets |
| --- | --- |
| `CHAOS_LAB_CONFIG` | the config file |
| `CHAOS_LAB_PLUGIN_DIR` | the plugin dir (else `./bin/plugins` when it exists, else `$XDG_DATA_HOME/chaos-lab/plugins`) |
| `CHAOS_LAB_LOG_LEVEL` | `--log-level`, inherited by every plugin process |
| `CHAOS_LAB_DEV_OVERRIDES` | a dev file naming local builds to run in place of pinned providers |
| `CI` | a provider the lock lacks is an error instead of a download |
