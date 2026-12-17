# ChaosLab.Sdk

The .NET SDK for [chaos-lab](https://github.com/blairham/chaos-lab) scenarios: the `Scenario` and
`Target` gRPC contract and the unix-socket serving core that the `chaos-lab-exec-scenario` bridge
talks to. A scenario implements only its own logic.

## A scenario

```csharp
using ChaosLab.Sdk;

await BridgeHost.ServeAsync(new HardKill());

internal sealed class HardKill : IScenario
{
    public string Name => "HardKillRecovery";
    public string Description => "SIGKILL a component; assert it recovers.";
    public IReadOnlyList<string> Required => new[] { Capability.InfraFault };

    public async Task<Verdict> RunAsync(Target t, CancellationToken ct = default)
    {
        await t.StepAsync("hard-killing api");
        await t.HardKillAsync("api");
        return await t.WaitForReadyAsync("api", 200, TimeSpan.FromSeconds(60))
            ? t.Pass("recovered")
            : t.Fail("not ready");
    }
}
```

The bridge launches the program and sets `CHAOSLAB_SCENARIO_SOCKET`. To install one, copy
`chaos-lab-exec-scenario` into the plugin dir as `<name>-scenario` and put a manifest beside it,
`<name>-scenario.json`:

```json
{"name": "hardkill", "dir": "/path/to/run/from", "command": ["dotnet", "/path/to/HardKill.dll"]}
```

`make examples-dotnet` does this for the scenarios in `examples/scenarios/dotnet`.

## When the bridge is gone

The bridge stops its child when chaos-lab shuts it down, and when chaos-lab is killed (it watches
its own parent). A bridge that is itself killed cannot, so the SDK watches too: every 250ms
(`HostWatch.Interval`) it checks whether its parent changed or the bridge's pid, passed in
`CHAOSLAB_HOST_PID`, is gone. The pid is what covers a manifest that runs the program through a
wrapper such as `dotnet run`, whose child's parent is the wrapper. Once the bridge is gone, the token
`RunAsync` got is canceled, the SDK waits for the run to return, runs the hooks registered with
`HostWatch.OnGone`, and exits, all within `HostWatch.CleanupTimeout`:

```csharp
HostWatch.OnGone(_ =>
{
    File.Delete(scratch);
    return Task.CompletedTask;
});
await BridgeHost.ServeAsync(new HardKill());
```

A runner served through `BridgeServer.ServeAsync` directly links its token with `HostWatch.Token`.

## Declaring an environment

A scenario can declare the environment it needs instead of naming files; a provider that runs
compose renders it with chaos-lab's `sdk/go/rig`, whose package doc lists the knobs:

```csharp
public Chaoslab.RigSpec? Rig => Rigs.Of("web", "cache")
    .Knob("web.image", "nginx:1.27-alpine")
    .Knob("web.depends_on", "cache:service_healthy")
    .Knob("cache.image", "redis:7.4")
    .Env("web", new Dictionary<string, string> { ["GREETING"] = "hello" });
```

## Capabilities are strings

`Required` lists strings. The `Capability` constants are the core names, the same as chaos-lab's
`pkg/chaos/caps.go` (a test checks they match); write a literal for anything an extension or
environment provides. A name spelled like the deprecated enum (`CAP_INFRA_FAULT`) is sent on the
enum field, so it still means what it says.

## Chaos Mesh

The fault helpers (`NetworkPartitionFromAsync`, `NetworkDelayAsync`, `StressCpuAsync`,
`IoFaultAsync`, ...) name a component and let the Target select its pods from the environment, so
they work on any provider. `InjectChaosMeshAsync` applies an experiment with a selector of your own.
