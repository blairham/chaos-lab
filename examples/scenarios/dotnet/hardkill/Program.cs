// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// An example C# scenario: HardKillRecovery, written against ChaosLab.Sdk. `make
// examples-dotnet` builds it and installs it in bin/plugins behind the
// chaos-lab-exec-scenario bridge:
//
//   chaos-lab run -s CSharpHardKillRecovery --set component=api -provider kind-compose \
//     -provider-opt project-directory=examples/environments/kind-compose-basic

using ChaosLab.Sdk;

await BridgeHost.ServeAsync(new HardKillRecovery());

/// <summary>
/// SIGKILLs every pod of a component and requires each to come back: restarted in place
/// (same UID, more restarts) or replaced by its controller (new UID), then ready again.
/// </summary>
internal sealed class HardKillRecovery : IScenario
{
    public string Name => "CSharpHardKillRecovery";

    public string Description => "SIGKILL every pod of a component; assert each recovers. Written in C#.";

    public IReadOnlyList<string> Required => new[] { Capability.InfraFault };

    public async Task<Verdict> RunAsync(Target t, CancellationToken ct = default)
    {
        var comp = t.Param("component");
        if (comp.Length == 0)
        {
            return t.Fail("--set component=<name> is required");
        }
        var before = await t.PodStatusesAsync(comp);
        if (before.Count == 0)
        {
            return t.Skip($"{comp} has no pods to kill");
        }
        await t.StepAsync($"hard-killing {before.Count} pod(s) of {comp}: [{string.Join(" ", before.Select(p => p.Name))}]");
        try
        {
            await t.HardKillAsync(comp);
        }
        catch (Grpc.Core.RpcException e) when (e.StatusCode == Grpc.Core.StatusCode.FailedPrecondition)
        {
            return t.Skip($"{comp} cannot be hard-killed here: {e.Status.Detail}");
        }
        if (!await t.WaitForReadyAsync(comp, 200, TimeSpan.FromMinutes(1)))
        {
            return t.Fail($"{comp} did not answer its readiness path with 200 within 1m");
        }
        var after = (await t.PodStatusesAsync(comp)).ToDictionary(p => p.Uid);
        int inPlace = 0, replaced = 0;
        foreach (var b in before)
        {
            if (!after.TryGetValue(b.Uid, out var a))
            {
                replaced++;
            }
            else if (a.Restarts > b.Restarts)
            {
                inPlace++;
            }
            else
            {
                return t.Fail($"pod {b.Name} was not killed: same uid and still {b.Restarts} restart(s)");
            }
        }
        await t.StepAsync($"kill evidence: {inPlace} restarted in place, {replaced} replaced");
        return t.Pass($"{comp} recovered from a hard kill");
    }
}
