// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

using ChaosLab.Sdk;
using Xunit;

namespace ChaosLab.Sdk.Tests;

public class HostWatchTests
{
    private static readonly TimeSpan Tick = TimeSpan.FromMilliseconds(1);

    [Fact]
    public async Task SeesTheParentChange()
    {
        var ppid = 4242;
        var w = new HostWatch.Watcher(() => Volatile.Read(ref ppid), _ => true, 0);
        var wait = w.WaitAsync(Tick, CancellationToken.None);
        Volatile.Write(ref ppid, 1); // reparented to init
        Assert.True(await wait);
    }

    [Fact]
    public async Task SeesTheHostPidGo()
    {
        var hostAlive = true;
        var w = new HostWatch.Watcher(() => 4242, _ => Volatile.Read(ref hostAlive), 777);
        var wait = w.WaitAsync(Tick, CancellationToken.None);
        Volatile.Write(ref hostAlive, false);
        Assert.True(await wait);
    }

    [Fact]
    public async Task IsNotFooledWhileTheHostLives()
    {
        var w = new HostWatch.Watcher(() => 4242, _ => true, 777);
        Assert.False(w.IsGone());
        using var cts = new CancellationTokenSource();
        await cts.CancelAsync();
        Assert.False(await w.WaitAsync(Tick, cts.Token));
    }

    [Fact]
    public async Task HasNothingToWatchForAnOrphan()
    {
        // No cancellation: an orphan returns at once or this test hangs.
        var w = new HostWatch.Watcher(() => 1, _ => true, 0);
        Assert.False(await w.WaitAsync(Tick, CancellationToken.None));
    }
}
