# chaos-lab docs

## Using it

| Doc | What it covers |
|---|---|
| [getting-started.md](getting-started.md) | **Start here.** Scenarios built, a run on a kind cluster chaos-lab makes and deletes, a run attached to one you made, a SKIP, the history, and the same run on a docker daemon |
| [migrating-from-providers.md](migrating-from-providers.md) | From `-mode`, `-provider` and the provider plugins (before v0.14.0) to backends |

## Reference

| Doc | What it covers |
|---|---|
| [reference/backends.md](reference/backends.md) | `backends.yaml`, providers, add-ons and the engine, the chaos-lab block, overrides, what a run makes and removes, attaching by name |
| [reference/environment.md](reference/environment.md) | The environment descriptor, the `-attach` flags, capabilities, endpoints, Kafka and Redis settings, remote clusters |
| [reference/config.md](reference/config.md) | `chaos-lab.yaml`, plugins and the lock, history, coverage and parity, environment variables |
| [reference/scenarios.md](reference/scenarios.md) | The Go SDK, the examples, declared environments and their knobs, other languages |
| [remote-rbac.yaml](remote-rbac.yaml) | The role chaos-lab needs on a remote cluster |

## Design

| Doc | What it covers |
|---|---|
| [architecture/overview.md](architecture/overview.md) | A run, verdicts and exit codes, the rules the design keeps, and the packages |

`architecture/` is cross-cutting "how it all fits"; per-subsystem design notes and decision records
go in `design/` and `rfcs/` as they are written. [AGENTS.md](../AGENTS.md) is the full design record.
