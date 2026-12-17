// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

using System.Runtime.InteropServices;

namespace ChaosLab.Sdk;

/// <summary>
/// Makes the scenario process exit when the bridge that launched it is gone. The bridge
/// kills its child when it shuts down, but a bridge that is itself killed (SIGKILL, the OOM
/// killer) cannot. So the SDK watches: every <see cref="Interval"/> it checks whether its
/// parent changed (the process was reparented) or the bridge's pid, which the bridge passes
/// in <c>CHAOSLAB_HOST_PID</c>, is gone. Then it cancels the runs in flight (<see cref="Token"/>),
/// waits for them to return, runs the <see cref="OnGone"/> hooks, and exits.
/// <see cref="BridgeServer.ServeAsync"/> starts it; nothing else is needed.
/// </summary>
public static class HostWatch
{
    /// <summary>How often the process checks that its host is still there.</summary>
    public static readonly TimeSpan Interval = TimeSpan.FromMilliseconds(250);

    /// <summary>
    /// Bounds the wait for runs in flight and the hooks together, once the host is gone; the
    /// process exits when it passes whether or not they returned.
    /// </summary>
    public static readonly TimeSpan CleanupTimeout = TimeSpan.FromSeconds(30);

    /// <summary>The variable the bridge names itself in, by pid.</summary>
    public const string HostPidEnv = "CHAOSLAB_HOST_PID";

    private static readonly CancellationTokenSource Gone = new();
    private static readonly List<Func<CancellationToken, Task>> Hooks = [];
    private static readonly object Lock = new();
    private static int _inflight;
    private static TaskCompletionSource _drained = NewDrained();
    private static bool _started;

    /// <summary>
    /// Canceled the moment the host is found gone, before any hook runs. A run's token is
    /// linked to it, so a scenario's waits end first.
    /// </summary>
    public static CancellationToken Token => Gone.Token;

    /// <summary>
    /// Registers a hook to run once the host is gone, after the runs in flight have returned
    /// and before the process exits. Hooks run one at a time in the order registered, all
    /// within <see cref="CleanupTimeout"/>; the token ends with it.
    /// </summary>
    public static void OnGone(Func<CancellationToken, Task> hook)
    {
        lock (Lock)
        {
            Hooks.Add(hook);
        }
    }

    /// <summary>Starts the watch, once; later calls do nothing.</summary>
    internal static void Start()
    {
        lock (Lock)
        {
            if (_started || OperatingSystem.IsWindows())
            {
                return;
            }
            _started = true;
        }
        var watcher = Watcher.ForThisProcess();
        _ = Task.Run(async () =>
        {
            if (await watcher.WaitAsync(Interval, CancellationToken.None))
            {
                await ShutdownAsync();
                Environment.Exit(0);
            }
        });
    }

    /// <summary>Marks a run in flight until the returned handle is disposed.</summary>
    internal static IDisposable Track()
    {
        lock (Lock)
        {
            if (_inflight++ == 0)
            {
                _drained = NewDrained();
            }
        }
        return new Tracked();
    }

    // Completed when the last run in flight returns; a new one per busy spell.
    private static TaskCompletionSource NewDrained() =>
        new(TaskCreationOptions.RunContinuationsAsynchronously);

    private sealed class Tracked : IDisposable
    {
        private int _disposed;

        public void Dispose()
        {
            if (Interlocked.Exchange(ref _disposed, 1) != 0)
            {
                return;
            }
            lock (Lock)
            {
                if (--_inflight == 0)
                {
                    _drained.TrySetResult();
                }
            }
        }
    }

    private static async Task ShutdownAsync()
    {
        await Gone.CancelAsync();
        using var cts = new CancellationTokenSource(CleanupTimeout);
        Task drained;
        List<Func<CancellationToken, Task>> hooks;
        lock (Lock)
        {
            drained = _inflight == 0 ? Task.CompletedTask : _drained.Task;
            hooks = [.. Hooks];
        }
        try
        {
            await drained.WaitAsync(cts.Token);
            foreach (var hook in hooks)
            {
                await hook(cts.Token).WaitAsync(cts.Token);
            }
        }
        catch (Exception ex)
        {
            await Console.Error.WriteLineAsync($"chaos-sdk: cleanup after the host went: {ex.Message}");
        }
    }

    /// <summary>Decides whether the host is gone. Its functions are the OS's; tests replace them.</summary>
    internal sealed class Watcher(Func<int> getppid, Func<int, bool> alive, int hostPid)
    {
        private readonly int _ppid = getppid();

        internal static Watcher ForThisProcess()
        {
            var pid = int.TryParse(Environment.GetEnvironmentVariable(HostPidEnv), out var p) && p > 1 ? p : 0;
            return new Watcher(Native.getppid, Native.Alive, pid);
        }

        internal bool IsGone() => getppid() != _ppid || (hostPid != 0 && !alive(hostPid));

        /// <summary>
        /// True once the host is gone; false when the token ends, or at once when there is
        /// nothing to watch (started as an orphan, with no host pid named).
        /// </summary>
        internal async Task<bool> WaitAsync(TimeSpan interval, CancellationToken ct)
        {
            if (_ppid <= 1 && hostPid == 0)
            {
                return false;
            }
            using var timer = new PeriodicTimer(interval);
            while (!IsGone())
            {
                try
                {
                    if (!await timer.WaitForNextTickAsync(ct))
                    {
                        return false;
                    }
                }
                catch (OperationCanceledException)
                {
                    return false;
                }
            }
            return true;
        }
    }

    private static class Native
    {
        private const int EPERM = 1;

        [DllImport("libc")]
#pragma warning disable SA1300, IDE1006 // the C name
        internal static extern int getppid();
#pragma warning restore SA1300, IDE1006

        [DllImport("libc", SetLastError = true)]
        private static extern int kill(int pid, int sig);

        /// <summary>Whether pid exists; EPERM means it does, owned by someone else.</summary>
        internal static bool Alive(int pid) => kill(pid, 0) == 0 || Marshal.GetLastPInvokeError() == EPERM;
    }
}
