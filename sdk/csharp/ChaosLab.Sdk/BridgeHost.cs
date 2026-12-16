// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

namespace ChaosLab.Sdk;

/// <summary>
/// The SDK's entry point: serve <see cref="IScenario"/> implementations to the
/// chaos-lab-exec-scenario bridge. A thin wrapper over <see cref="BridgeServer"/> that
/// drives each scenario through a <see cref="Target"/>.
/// </summary>
public static class BridgeHost
{
    /// <summary>Serve the given scenarios. Blocks until the process is terminated.</summary>
    public static Task ServeAsync(params IScenario[] scenarios)
    {
        var byName = scenarios.ToDictionary(s => s.Name);
        var descriptors = scenarios
            // Rig and StackFiles reach the host, so a scenario can have its environment stood up.
            .Select(s => new ScenarioDescriptor(s.Name, s.Description, s.Required, s.Rig, s.StackFiles))
            .ToList();

        RunHandler runner = async (name, parameters, client, stream, context) =>
        {
            var scenario = byName[name];

            async Task Emit(string message) =>
                await stream.WriteAsync(new Chaoslab.RunEvent
                {
                    Step = new Chaoslab.Step { Text = message, TsUnixNanos = DateTimeOffset.UtcNow.ToUnixTimeMilliseconds() * 1_000_000 },
                });

            var target = new Target(client, Emit, parameters, context.CancellationToken);
            Verdict? verdict;
            try
            {
                // The host cancelling the run cancels this token; the Target's waits honor it too.
                verdict = await scenario.RunAsync(target, context.CancellationToken);
            }
            catch (Exception ex)
            {
                verdict = target.Fail($"scenario threw: {ex.Message}");
            }
            // ToProto turns a null verdict into an explicit FAIL rather than throwing.
            await stream.WriteAsync(new Chaoslab.RunEvent { Verdict = BridgeServer.ToProto(verdict) });
        };

        return BridgeServer.ServeAsync(descriptors, runner);
    }
}
