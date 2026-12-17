// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// The .NET scenario for internal/hostdeath: Run marks that it started, then
// waits until it is canceled.

using ChaosLab.Sdk;

await BridgeHost.ServeAsync(new Block());

internal sealed class Block : IScenario
{
    public string Name => "BlockDotnet";

    public string Description => "waits until canceled";

    public IReadOnlyList<string> Required => Array.Empty<string>();

    public async Task<Verdict> RunAsync(Target t, CancellationToken ct = default)
    {
        var dir = Environment.GetEnvironmentVariable("CHAOSLAB_TEST_MARKERS") ?? ".";
        await File.WriteAllTextAsync(Path.Combine(dir, $"running-{Name}.{Environment.ProcessId}"), "", CancellationToken.None);
        await Task.Delay(Timeout.Infinite, ct);
        return t.Fail("canceled");
    }
}
