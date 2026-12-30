# Writing scenarios

A scenario is a plugin binary named `<name>-scenario` in the plugin dir: `-plugin-dir`, else
`$CHAOS_LAB_PLUGIN_DIR`, else `./bin/plugins` when it exists, else `$XDG_DATA_HOME/chaos-lab/plugins`.
One binary can serve several scenarios. It never knows how the environment was made: it gets a
**Target**, the host's primitives over a unix socket, and returns a verdict.

## In Go

With [`sdk/go/scenario`](https://pkg.go.dev/github.com/blairham/chaos-lab/sdk/go/scenario):

```go
type hardKill struct{}

func (hardKill) Name() string                     { return "HardKillRecovery" }
func (hardKill) Description() string              { return "Kill a component; it comes back ready." }
func (hardKill) Required() []scenario.Capability { return []scenario.Capability{scenario.InfraFault} }

func (hardKill) Run(ctx context.Context, t *scenario.Target) scenario.Verdict {
	comp := t.Param("component")
	if err := t.HardKill(ctx, comp); err != nil {
		return t.Fail("hard-kill: %v", err)
	}
	if !t.WaitForReady(ctx, comp, 200, time.Minute) {
		return t.Fail("%s did not recover", comp)
	}
	return t.Pass("%s recovered", comp)
}

func main() { scenario.Serve(hardKill{}) }
```

`Required` lists the capabilities the scenario needs. A run whose environment cannot offer one is a
SKIP, decided before anything is provisioned when the backend's add-ons already rule it out.
`t.Param` reads what `--set key=value` passed; `t.Step` reports progress; `t.Pass`, `t.Fail` and
`t.Skip` are the verdicts.

The Target's helpers, by kind:

| | |
| --- | --- |
| Pods | `Pods`, `PodStatuses`, `WaitForReady`, `HTTPReady`, `HTTPRequest`, `PodHTTPRequest`, `Exec`, `LogLinesSince`, `PodLogLinesSince`, `WaitForLog` |
| Faults | `HardKill`, `DeletePod`, `GracefulStop`, `Scale`, `WipePaths` |
| Generic faults | `Partition`, `Delay`, `StressCPUFault`, `StressMemoryFault`, `Pause`, and `InjectFault`; each needs the capability of its kind (`network-partition`, `network-delay`, `cpu-stress`, `memory-stress`, `pause`) and runs on any Target that offers it |
| Chaos Mesh | `PodKill`, `PodFailure`, `NetworkPartition`, `NetworkPartitionFrom`, `NetworkDelay`, `NetworkLoss`, `StressCPU`, `StressMemory`, `IOFault`, and `InjectChaosMesh`/`InjectChaosMeshOn` for any experiment |
| Usage | `ContainerUsage`, `CPUCores` |
| Kafka | `ProduceKafka`, `CreateTopics`, `DeleteTopics`, `ConsumeKafkaSince`, `KafkaBootstrap` |
| Redis | `RedisSet`, `RedisSAdd`, `RedisScan` |
| Extensions | `Ext`, a named operation an extension plugin serves |

The [example scenarios](../../examples/scenarios/go) are each a working use of these: `make examples`
builds them into `bin/plugins/`.

| Example | Requires | Evidence it checks |
| --- | --- | --- |
| `HardKillRecovery` | `infra-fault` | the pods restarted in place or were replaced, and answer ready again |
| `DeclaredEnvironmentRecovery` | `infra-fault` | the same, on an environment the scenario declares |
| `NetworkPartitionRecovery` | `network-partition` | 503 while cut off from a dependency, ready again after |
| `NetworkDelayIsVisible` | `network-delay` | readiness slows by the injected latency |
| `DiskFaultRecovery` | `chaos-mesh` | writes refused while reads go on |
| `CPUStressStaysReady` | `cpu-stress`, `container-usage` | the component's CPU rises by half a core or more, and it stays ready |
| `DependencyOutageDegrades` | `chaos-mesh` | it stays ready with one field of its answer null, then recovers |
| `DependencyOutageDuration` | `chaos-mesh` | each restart and observed change, timed from the cut |
| `KafkaRoundTrip` | `kafka-admin` | a produced record is found by consuming |
| `RedisRoundTrip` | `redis` | exactly the written keys are found with SCAN |

## Declaring the environment

A scenario can declare its whole environment instead of relying on a `-stack` file: implement
`Rig()` with components, knobs and environment overrides.
[`sdk/go/stackrender`](https://pkg.go.dev/github.com/blairham/chaos-lab/sdk/go/stackrender) renders
it into a [stack-spec](https://github.com/blairham/stack-spec) stack, and the backend's engine
deploys that stack (see [`examples/scenarios/go/declared`](../../examples/scenarios/go/declared/main.go)):

```go
func (s myScenario) Rig() *scenario.Stack {
	r := scenario.Rig("web", "cache")
	scenario.WithKnob(r, "web.image", "nginx:1.27-alpine")
	scenario.WithKnob(r, "web.depends_on", "cache:service_healthy")
	scenario.WithKnob(r, "cache.image", "redis:7.4")
	return scenario.WithEnv(r, "web", map[string]string{"GREETING": "hello"})
}
```

Knobs are named `<component>.<knob>`. `stackrender` is the only place they get their meaning, so the same
scenario gets the same environment on every backend. An unknown knob or a malformed value is an error.

| Knob | Meaning |
| --- | --- |
| `image`, `build`, `dockerfile`, `build_args` | what to run: an image, or a build context (one of `image` and `build` is required) |
| `build_secrets` | `id=ENV_VAR,...`: secrets the build mounts; refused for now (below) |
| `entrypoint`, `command` | a JSON array (exec form), or a shell command line |
| `restart` | `always` (the default), so a killed container comes back; other policies are refused for now (below) |
| `replicas` | how many containers |
| `depends_on` | `other[:condition],...`, with compose's conditions |
| `healthcheck` | compose's healthcheck as JSON |
| `volumes` | `source:target[:ro],...`; a source with a slash or a leading dot is a host path, any other a named volume |
| `cpu_limit`, `cpu_request` | CPUs, as `0.5` or `500m` |
| `http_port`, `extra_ports` | the port the HTTP primitives use; more ports other services dial |
| `ready_path` | the path the host's HttpReady asks for |
| `readiness_http_path` | a path the cluster's own readiness probe GETs on `http_port` |
| `tls` | `true`: `http_port` serves TLS |
| `kafka_broker` | `true`: a Kafka broker; the component named `kafka` is one unless this says `false` |

`stateful_replicas` and `publish_not_ready` are refused with what to do instead.

The stack model cannot say everything a knob can yet, and `stackrender` refuses those knobs with the
issue that tracks each:

| Refused by `stackrender` | Why |
| --- | --- |
| `build_secrets` | the model has no build secrets ([stack-spec#48](https://github.com/blairham/stack-spec/issues/48)) |
| `tls` with `readiness_http_path` | the model's HTTP probe has no scheme ([stack-spec#49](https://github.com/blairham/stack-spec/issues/49)); `tls` alone is fine |
| `restart` other than `always` | the model has no one-shot services ([stack-spec#50](https://github.com/blairham/stack-spec/issues/50)) |

Build contexts and host paths must lie under the base directory, the stack's root, as the model holds
them relative to it. With a stack file instead of knobs, only environment overrides apply; a knob
beside a stack file is an error.

## In other languages

Scenarios in other languages run through `chaos-lab-exec-scenario`, which fronts any process that
serves the `Scenario` gRPC service ([`pkg/chaos/chaos.proto`](../../pkg/chaos/chaos.proto)) on a unix
socket. For .NET, [`sdk/dotnet/ChaosLab.Sdk`](../../sdk/dotnet/ChaosLab.Sdk/README.md) gives the same
helpers as the Go SDK, including the Chaos Mesh faults and the Kafka and Redis primitives;
`make examples-dotnet` installs the .NET examples behind the bridge, and the package is published to
GitHub Packages with each release. Node and Python have no SDK yet; they speak the same wire.

Every plugin served through the SDKs or the bridge watches its host and exits once the host is gone,
so a killed run leaves no scenario processes behind. A plugin that calls go-plugin's `Serve` itself
calls `hostwatch.Start()` first.
