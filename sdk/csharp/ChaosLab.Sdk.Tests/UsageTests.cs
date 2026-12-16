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

    /// <summary>The baseline is the second new sample: earlier ones may predate the call.</summary>
    [Fact]
    public async Task MeasureCoresCountsOnlyWhatFollowsTheCall()
    {
        var samples = new Queue<(int At, double Cpu)?>(
            [null, (0, 5), (0, 5), (10, 5), (20, 5), (30, 15), (40, 25)]);
        Task<IReadOnlyList<ContainerUsage>> Read()
        {
            var s = samples.Count > 1 ? samples.Dequeue() : samples.Peek();
            return s is { } v
                ? Task.FromResult<IReadOnlyList<ContainerUsage>>([new ContainerUsage("p", "c", v.Cpu, 0, T0.AddSeconds(v.At))])
                : throw new Grpc.Core.RpcException(new Grpc.Core.Status(Grpc.Core.StatusCode.Unavailable, "no sample yet"));
        }
        var cores = await Target.MeasureCoresAsync(
            Read, TimeSpan.FromSeconds(20), TimeSpan.FromMilliseconds(1), CancellationToken.None);
        Assert.Equal(1.0, cores, 9);
    }
}
