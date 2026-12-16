// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

using ChaosLab.Sdk;
using Xunit;

namespace ChaosLab.Sdk.Tests;

public class UsageTests
{
    private static readonly DateTimeOffset T0 = DateTimeOffset.FromUnixTimeMilliseconds(1_700_000_000_000);

    /// <summary>The same arithmetic as the Go SDK's cores: per-container sample times, restarts left out.</summary>
    [Fact]
    public void CoresUsesEachContainersOwnSamples()
    {
        var before = new[]
        {
            new ContainerUsage("api-1", "api", 10, 0, T0),
            new ContainerUsage("api-2", "api", 50, 0, T0),
        };
        var after = new[]
        {
            new ContainerUsage("api-1", "api", 30, 0, T0.AddSeconds(20)),
            new ContainerUsage("api-2", "api", 55, 0, T0.AddSeconds(20)),
            new ContainerUsage("new", "api", 3, 0, T0.AddSeconds(20)),
        };
        Assert.Equal(1.25, Target.Cores(before, after, TimeSpan.FromSeconds(25)), 9);
    }

    [Fact]
    public void CoresRefusesWhatItCannotMeasure()
    {
        var once = new[] { new ContainerUsage("p", "c", 10, 0, T0) };
        Assert.Throws<InvalidOperationException>(() => Target.Cores(once, once, TimeSpan.FromSeconds(20)));
        var restarted = new[] { new ContainerUsage("p", "c", 2, 0, T0.AddSeconds(20)) };
        Assert.Throws<InvalidOperationException>(() => Target.Cores(once, restarted, TimeSpan.FromSeconds(20)));
    }
}
