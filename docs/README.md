# chaos-lab docs

## Using it

| Doc | What it covers |
|---|---|
| [getting-started.md](getting-started.md) | **Start here.** Scenarios built, a run attached to a local kind cluster, a SKIP, and the history |

## Reference

| Doc | What it covers |
|---|---|
| [reference/environment.md](reference/environment.md) | The environment descriptor, the `-attach` flags, capabilities, endpoints, Kafka and Redis settings, remote clusters |
| [reference/config.md](reference/config.md) | `chaos-lab.yaml`, run modes, `requires.providers` and the lock, history, coverage and parity |
| [reference/scenarios.md](reference/scenarios.md) | The Go SDK, the examples, declared environments and their knobs, other languages |
| [reference/providers.md](reference/providers.md) | The provider SDK and contract, cleanup when something dies, providers from the registry |
| [remote-rbac.yaml](remote-rbac.yaml) | The role chaos-lab needs on a remote cluster |

## Design

| Doc | What it covers |
|---|---|
| [architecture/overview.md](architecture/overview.md) | A run, verdicts and exit codes, the rules the design keeps, and the packages |

`architecture/` is cross-cutting "how it all fits"; per-subsystem design notes and decision records
go in `design/` and `rfcs/` as they are written. [AGENTS.md](../AGENTS.md) is the full design record.
