// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

using System.Text.Json;

using Google.Protobuf;

namespace ChaosLab.Sdk;

/// <summary>The outcome of <see cref="Target.ExecAsync"/>: a non-zero exit is a result, not an error.</summary>
public sealed record ExecResult(int ExitCode, byte[] Stdout, byte[] Stderr);

/// <summary>An HTTP response from a component.</summary>
public sealed record HttpResponse(int Code, IReadOnlyDictionary<string, string> Headers, byte[] Body);

/// <summary>
/// One instance of a component: enough to tell a container that restarted in place (same
/// UID, more restarts) from a pod its controller replaced (new UID).
/// </summary>
public sealed record PodStatus(string Name, string Uid, int Restarts, bool Ready)
{
    /// <summary>
    /// Why a pod that is not ready is stuck, when the platform says: CrashLoopBackOff,
    /// FailedScheduling, a quota refusal. Empty from a Target that does not report it.
    /// </summary>
    public string Reason { get; init; } = "";
}

/// <summary>
/// One container's resource usage as the platform measures it: everything in its cgroup, a
/// fault's stressor included. CPU seconds are cumulative; <c>SampledAt</c> is null when the
/// platform gave no time.
/// </summary>
public sealed record ContainerUsage(string Pod, string Container, double CpuSeconds, double MemoryBytes, DateTimeOffset? SampledAt);

/// <summary>A live (or, on a dry run, rendered) Chaos Mesh experiment.</summary>
public sealed class ChaosHandle
{
    private readonly Chaoslab.Target.TargetClient _client;
    private readonly Chaoslab.ChaosMeshHandle _handle;
    private readonly CancellationToken _ct;

    internal ChaosHandle(Chaoslab.Target.TargetClient client, Chaoslab.ChaosMeshHandle handle, CancellationToken ct)
    {
        _client = client;
        _handle = handle;
        _ct = ct;
    }

    /// <summary>The experiment's name.</summary>
    public string Name => _handle.Name;

    /// <summary>The experiment as YAML, on a dry run only.</summary>
    public string RenderedYaml => _handle.RenderedYaml;

    /// <summary>Waits until Chaos Mesh reports the fault injected; false on its timeout.</summary>
    public async Task<bool> WaitInjectedAsync() =>
        (await _client.WaitChaosInjectedAsync(_handle, cancellationToken: _ct)).Value;

    /// <summary>Removes the experiment, which recovers the fault. Returns once it is gone.</summary>
    public async Task RevertAsync() => await _client.RevertChaosMeshAsync(_handle, cancellationToken: CancellationToken.None);
}

/// <summary>
/// An injected generic fault. Revert returns once it is gone, and is safe to call twice.
/// </summary>
public sealed class Fault
{
    private readonly Chaoslab.Target.TargetClient _client;
    private readonly Chaoslab.FaultHandle _handle;
    private bool _reverted;

    internal Fault(Chaoslab.Target.TargetClient client, Chaoslab.FaultHandle handle)
    {
        _client = client;
        _handle = handle;
    }

    /// <summary>The fault's kind, which is also its capability.</summary>
    public string Kind => _handle.Kind;

    /// <summary>Removes the fault.</summary>
    public async Task RevertAsync()
    {
        if (_reverted)
        {
            return;
        }
        await _client.RevertFaultAsync(_handle, cancellationToken: CancellationToken.None);
        _reverted = true;
    }
}

/// <summary>
/// The environment a scenario drives. Every method forwards one generic primitive to the
/// host's Target service; a scenario composes them into its own assertions.
/// </summary>
public sealed class Target
{
    private readonly Chaoslab.Target.TargetClient _client;
    private readonly Func<string, Task> _emit;
    private readonly List<string> _steps = new();
    private readonly IReadOnlyDictionary<string, string> _params;

    internal Target(
        Chaoslab.Target.TargetClient client,
        Func<string, Task> emit,
        IReadOnlyDictionary<string, string>? parameters = null,
        CancellationToken runCancelled = default)
    {
        _client = client;
        _emit = emit;
        _params = parameters ?? new Dictionary<string, string>();
        Cancelled = runCancelled;
    }

    /// <summary>
    /// Fires when the host cancels the run. Every primitive and wait honors it, so a cancelled
    /// run stops instead of polling an environment that is being torn down.
    /// </summary>
    public CancellationToken Cancelled { get; }

    // ── run parameters (chaos-lab run --set k=v) ──

    /// <summary>The value of a run parameter, or "" if unset.</summary>
    public string Param(string name) => _params.TryGetValue(name, out var v) ? v : "";

    /// <summary>The run parameter, or <paramref name="fallback"/> if unset or empty.</summary>
    public string ParamOr(string name, string fallback) =>
        _params.TryGetValue(name, out var v) && !string.IsNullOrEmpty(v) ? v : fallback;

    /// <summary>All run parameters.</summary>
    public IReadOnlyDictionary<string, string> Params => _params;

    // ── progress and verdicts ──

    /// <summary>Reports a step of the run as it happens.</summary>
    public async Task StepAsync(string message)
    {
        _steps.Add(message);
        await _emit(message);
    }

    /// <summary>A passing verdict, with the steps so far.</summary>
    public Verdict Pass(string summary) => new(VerdictStatus.Pass, summary, _steps.ToList());

    /// <summary>A failing verdict, with the steps so far.</summary>
    public Verdict Fail(string summary) => new(VerdictStatus.Fail, summary, _steps.ToList());

    /// <summary>A skipped verdict, with the steps so far.</summary>
    public Verdict Skip(string summary) => new(VerdictStatus.Skip, summary, _steps.ToList());

    // ── observe ──

    /// <summary>The status code of the component's readiness path.</summary>
    public async Task<int> HttpReadyAsync(string component) =>
        (await _client.HttpReadyAsync(new Chaoslab.Component { Component_ = component }, cancellationToken: Cancelled)).Code;

    /// <summary>A request to the component (any instance); a status code is a result, not an error.</summary>
    public Task<HttpResponse> HttpRequestAsync(
        string component, string method, string path,
        IReadOnlyDictionary<string, string>? headers = null, byte[]? body = null) =>
        HttpRequestToAsync(component, "", method, path, headers, body);

    /// <summary>A request to one instance of the component (a name from <see cref="PodsAsync"/>).</summary>
    public async Task<HttpResponse> HttpRequestToAsync(
        string component, string pod, string method, string path,
        IReadOnlyDictionary<string, string>? headers = null, byte[]? body = null)
    {
        var req = new Chaoslab.HttpReq { Component = component, Pod = pod, Method = method, Path = path };
        foreach (var (k, v) in headers ?? new Dictionary<string, string>())
        {
            req.Headers[k] = v;
        }
        if (body is not null)
        {
            req.Body = ByteString.CopyFrom(body);
        }
        var r = await _client.HttpRequestAsync(req, cancellationToken: Cancelled);
        return new HttpResponse(r.Code, r.Headers.ToDictionary(h => h.Key, h => h.Value), r.Body.ToByteArray());
    }

    /// <summary>The component's log lines since a moment.</summary>
    public async Task<IReadOnlyList<string>> LogLinesSinceAsync(string component, DateTimeOffset since) =>
        await PodLogLinesSinceAsync(component, "", since);

    /// <summary>One instance's log lines since a moment.</summary>
    public async Task<IReadOnlyList<string>> PodLogLinesSinceAsync(string component, string pod, DateTimeOffset since) =>
        (await _client.LogLinesSinceAsync(
            new Chaoslab.LogReq { Component = component, Pod = pod, SinceUnixNanos = UnixNanos(since) },
            cancellationToken: Cancelled)).Lines.ToList();

    /// <summary>The names of the component's pods.</summary>
    public async Task<IReadOnlyList<string>> PodsAsync(string component) =>
        (await _client.ListPodsAsync(new Chaoslab.Component { Component_ = component }, cancellationToken: Cancelled)).Pods.ToList();

    /// <summary>The component's pods with their UIDs and restart counts.</summary>
    public async Task<IReadOnlyList<PodStatus>> PodStatusesAsync(string component)
    {
        var r = await _client.ListPodsAsync(new Chaoslab.Component { Component_ = component }, cancellationToken: Cancelled);
        if (r.Statuses.Count != r.Pods.Count)
        {
            throw new InvalidOperationException($"the Target reports no pod statuses for {component} (an older Target?)");
        }
        return r.Statuses.Select(s => new PodStatus(s.Name, s.Uid, s.Restarts, s.Ready) { Reason = s.Reason }).ToList();
    }

    // ── resource usage ──

    /// <summary>
    /// The usage of every container of the component's Running pods. Needs
    /// <see cref="Capability.ContainerUsage"/>.
    /// </summary>
    public async Task<IReadOnlyList<ContainerUsage>> ContainerUsageAsync(string component)
    {
        var r = await _client.ContainerUsageAsync(
            new Chaoslab.ContainerUsageReq { Component = component }, cancellationToken: Cancelled);
        return r.Containers.Select(c => new ContainerUsage(
            c.Pod, c.Container, c.CpuSeconds, c.MemoryBytes,
            c.SampledAtMs > 0 ? DateTimeOffset.FromUnixTimeMilliseconds(c.SampledAtMs) : null)).ToList();
    }

    /// <summary>
    /// The component's CPU use over at least <paramref name="window"/>, in cores, summed over its
    /// containers: each container's CPU seconds over the time between its own samples. It waits for
    /// samples taken after the call, so what the component did before does not count, and the
    /// platform's sampling interval sets how much longer than the window it takes. A container that
    /// restarted, or is in only one reading, is left out.
    /// </summary>
    public async Task<double> CpuCoresAsync(string component, TimeSpan window)
    {
        using var limit = CancellationTokenSource.CreateLinkedTokenSource(Cancelled);
        limit.CancelAfter(window + TimeSpan.FromMinutes(5));
        return await MeasureCoresAsync(() => ContainerUsageAsync(component), window, TimeSpan.FromSeconds(2), limit.Token);
    }

    internal static async Task<double> MeasureCoresAsync(
        Func<Task<IReadOnlyList<ContainerUsage>>> read, TimeSpan window, TimeSpan poll, CancellationToken cancelled)
    {
        // The first new sample to appear may have been taken just before the call and collected
        // after it; the second was taken after the first was collected.
        var seen = new Dictionary<(string, string), DateTimeOffset?>();
        var advances = new Dictionary<(string, string), int>();
        var before = await PollUsageAsync(read, poll, cancelled, usage =>
        {
            var fresh = true;
            foreach (var u in usage)
            {
                var k = (u.Pod, u.Container);
                if (seen.TryGetValue(k, out var last) && u.SampledAt > last)
                {
                    advances[k] = advances.GetValueOrDefault(k) + 1;
                }
                seen[k] = u.SampledAt;
                fresh &= u.SampledAt is null || advances.GetValueOrDefault(k) >= 2;
            }
            return fresh;
        });
        var from = before.ToDictionary(u => (u.Pod, u.Container), u => u.SampledAt);
        var clock = System.Diagnostics.Stopwatch.StartNew();
        var after = await PollUsageAsync(read, poll, cancelled, usage => usage
            .Where(u => from.ContainsKey((u.Pod, u.Container)))
            .All(u => (u.SampledAt - from[(u.Pod, u.Container)] ?? clock.Elapsed) >= window));
        return Cores(before, after, clock.Elapsed);
    }

    // Unavailable means the platform has no sample yet, as in a new pod's first seconds.
    private static async Task<IReadOnlyList<ContainerUsage>> PollUsageAsync(
        Func<Task<IReadOnlyList<ContainerUsage>>> read, TimeSpan poll, CancellationToken cancelled,
        Func<IReadOnlyList<ContainerUsage>, bool> ok)
    {
        while (true)
        {
            try
            {
                var usage = await read();
                if (ok(usage))
                {
                    return usage;
                }
            }
            catch (Grpc.Core.RpcException e) when (
                e.StatusCode == Grpc.Core.StatusCode.Unavailable && !cancelled.IsCancellationRequested)
            {
            }
            await Task.Delay(poll, cancelled);
        }
    }

    internal static double Cores(IReadOnlyList<ContainerUsage> before, IReadOnlyList<ContainerUsage> after, TimeSpan wall)
    {
        var prev = before.ToDictionary(u => (u.Pod, u.Container));
        double total = 0;
        var matched = 0;
        foreach (var b in after)
        {
            if (!prev.TryGetValue((b.Pod, b.Container), out var a) || b.CpuSeconds < a.CpuSeconds)
            {
                continue;
            }
            var dt = a.SampledAt is { } sa && b.SampledAt is { } sb ? (sb - sa).TotalSeconds : wall.TotalSeconds;
            if (dt <= 0)
            {
                throw new InvalidOperationException(
                    $"{b.Pod}/{b.Container}: the platform sampled it once in the window; measure over a longer one");
            }
            total += (b.CpuSeconds - a.CpuSeconds) / dt;
            matched++;
        }
        if (matched == 0)
        {
            throw new InvalidOperationException("no container was in both readings");
        }
        return total;
    }

    // ── exec ──

    /// <summary>
    /// Runs <paramref name="argv"/> inside a component. A non-zero exit is a result; only a
    /// transport or setup failure throws. Needs <see cref="Capability.Exec"/>.
    /// </summary>
    public async Task<ExecResult> ExecAsync(string component, IEnumerable<string> argv, byte[]? stdin = null)
    {
        var req = new Chaoslab.ExecReq { Component = component };
        req.Argv.AddRange(argv);
        if (stdin is not null)
        {
            req.Stdin = ByteString.CopyFrom(stdin);
        }
        var r = await _client.ExecAsync(req, cancellationToken: Cancelled);
        return new ExecResult(r.ExitCode, r.Stdout.ToByteArray(), r.Stderr.ToByteArray());
    }

    // ── infra faults ──

    /// <summary>SIGKILLs every instance of the component.</summary>
    public async Task HardKillAsync(string component) =>
        await _client.HardKillAsync(new Chaoslab.Component { Component_ = component }, cancellationToken: Cancelled);

    /// <summary>Stops the component with its grace period.</summary>
    public async Task GracefulStopAsync(string component) =>
        await _client.GracefulStopAsync(new Chaoslab.Component { Component_ = component }, cancellationToken: Cancelled);

    /// <summary>Deletes one instance; <paramref name="graceful"/> false is a SIGKILL.</summary>
    public async Task DeletePodAsync(string component, string pod, bool graceful) =>
        await _client.DeletePodAsync(
            new Chaoslab.DeletePodReq { Component = component, Pod = pod, Graceful = graceful },
            cancellationToken: Cancelled);

    /// <summary>Scales the component's controller.</summary>
    public async Task ScaleAsync(string component, int replicas)
    {
        ArgumentOutOfRangeException.ThrowIfNegative(replicas);
        await _client.ScaleAsync(new Chaoslab.ScaleReq { Component = component, Replicas = replicas }, cancellationToken: Cancelled);
    }

    /// <summary>Deletes the given paths' contents inside a component: the "lose this state" primitive.</summary>
    public async Task WipePathsAsync(string component, IEnumerable<string> paths)
    {
        var req = new Chaoslab.WipeReq { Component = component };
        req.Paths.AddRange(paths);
        await _client.WipePathsAsync(req, cancellationToken: Cancelled);
    }

    // ── state seeding ──

    /// <summary>The keys matching a glob on the environment's Redis.</summary>
    public async Task<IReadOnlyList<string>> RedisScanAsync(string pattern) =>
        (await _client.RedisScanAsync(new Chaoslab.RedisPattern { Pattern = pattern }, cancellationToken: Cancelled)).Keys.ToList();

    /// <summary>Sets a string key on the environment's Redis.</summary>
    public async Task RedisSetAsync(string key, string value) =>
        await _client.RedisSetAsync(new Chaoslab.RedisKV { Key = key, Value = value }, cancellationToken: Cancelled);

    /// <summary>Adds a member to a set on the environment's Redis.</summary>
    public async Task RedisSAddAsync(string set, string member) =>
        await _client.RedisSAddAsync(new Chaoslab.RedisKV { Key = set, Value = member }, cancellationToken: Cancelled);

    /// <summary>Produces one record to a topic on the environment's Kafka.</summary>
    public async Task ProduceKafkaAsync(string topic, string key, byte[] value, IReadOnlyDictionary<string, string>? headers = null)
    {
        var req = new Chaoslab.KafkaProduceReq { Topic = topic, Key = key, Value = ByteString.CopyFrom(value) };
        foreach (var (k, v) in headers ?? new Dictionary<string, string>())
        {
            req.Headers[k] = v;
        }
        await _client.ProduceKafkaAsync(req, cancellationToken: Cancelled);
    }

    /// <summary>Creates topics on the environment's Kafka.</summary>
    public async Task CreateTopicsAsync(int partitions, int replicationFactor, params string[] topics)
    {
        ArgumentOutOfRangeException.ThrowIfLessThan(partitions, 1);
        ArgumentOutOfRangeException.ThrowIfLessThan(replicationFactor, 1);
        ArgumentOutOfRangeException.ThrowIfGreaterThan(replicationFactor, short.MaxValue);
        var req = new Chaoslab.CreateTopicsReq { Partitions = partitions, ReplicationFactor = replicationFactor };
        req.Topics.AddRange(topics);
        await _client.CreateTopicsAsync(req, cancellationToken: Cancelled);
    }

    /// <summary>Deletes topics on the environment's Kafka.</summary>
    public async Task DeleteTopicsAsync(params string[] topics)
    {
        var req = new Chaoslab.DeleteTopicsReq();
        req.Topics.AddRange(topics);
        await _client.DeleteTopicsAsync(req, cancellationToken: Cancelled);
    }

    /// <summary>
    /// Whether a record timestamped at or after <paramref name="since"/>, whose value contains
    /// <paramref name="substr"/> ("" matches any), arrives on the topic within the timeout. Records
    /// already on the topic count. False after the timeout is an answer, not an error.
    /// </summary>
    public async Task<bool> ConsumeKafkaSinceAsync(string topic, DateTimeOffset since, string substr, TimeSpan timeout) =>
        (await _client.ConsumeKafkaSinceAsync(ConsumeRequest(topic, since, substr, timeout), cancellationToken: Cancelled)).Value;

    /// <summary>
    /// The request ConsumeKafkaSinceAsync sends. The timeout must be at least a millisecond: the
    /// wire's zero means the host's default, which a scenario should not depend on.
    /// </summary>
    internal static Chaoslab.KafkaConsumeReq ConsumeRequest(string topic, DateTimeOffset since, string substr, TimeSpan timeout)
    {
        ArgumentOutOfRangeException.ThrowIfLessThan(timeout, TimeSpan.FromMilliseconds(1));
        return new Chaoslab.KafkaConsumeReq
        {
            Topic = topic, SinceUnixNanos = UnixNanos(since), Substr = substr, TimeoutMs = (long)timeout.TotalMilliseconds,
        };
    }

    /// <summary>
    /// Bootstrap servers this machine reaches, for a scenario that drives its own Kafka client.
    /// Against an in-cluster broker they are local port-forwards, and a client that follows the
    /// metadata to the brokers' advertised names cannot reach them. TLS and SASL settings are not
    /// included.
    /// </summary>
    public async Task<string> KafkaBootstrapAsync() =>
        (await _client.KafkaBootstrapAsync(new Chaoslab.Empty(), cancellationToken: Cancelled)).Value;

    /// <summary>Routes a named operation to a loaded extension; the payload is opaque end to end.</summary>
    public async Task<byte[]> ExtAsync(string op, byte[] payload)
    {
        var r = await _client.ExtAsync(new Chaoslab.ExtReq { Op = op, Payload = ByteString.CopyFrom(payload) }, cancellationToken: Cancelled);
        return r.Payload.ToByteArray();
    }

    // ── composed waits ──

    /// <summary>Polls the component's readiness until it answers <paramref name="code"/>, or the timeout.</summary>
    public async Task<bool> WaitForReadyAsync(string component, int code, TimeSpan timeout)
    {
        var deadline = DateTime.UtcNow + timeout;
        while (DateTime.UtcNow < deadline)
        {
            if (await HttpReadyAsync(component) == code)
            {
                return true;
            }
            await Task.Delay(TimeSpan.FromSeconds(2), Cancelled);
        }
        return false;
    }

    /// <summary>Polls the component's logs, from now on, until a line contains <paramref name="needle"/>.</summary>
    public async Task<(bool Found, IReadOnlyList<string> Lines)> WaitForLogAsync(string component, string needle, TimeSpan timeout)
    {
        var since = DateTimeOffset.UtcNow;
        var deadline = DateTime.UtcNow + timeout;
        IReadOnlyList<string> lines = Array.Empty<string>();
        while (DateTime.UtcNow < deadline)
        {
            lines = await LogLinesSinceAsync(component, since);
            if (lines.Any(l => l.Contains(needle, StringComparison.OrdinalIgnoreCase)))
            {
                return (true, lines);
            }
            await Task.Delay(TimeSpan.FromSeconds(3), Cancelled);
        }
        return (false, lines);
    }

    // ── Chaos Mesh ──

    /// <summary>
    /// Applies any Chaos Mesh experiment with its own selector. Prefer
    /// <see cref="InjectChaosMeshOnAsync"/> or the typed helpers, which select a component's
    /// pods from the environment.
    /// </summary>
    public Task<ChaosHandle> InjectChaosMeshAsync(string kind, string specJson, string duration = "") =>
        InjectAsync(new Chaoslab.ChaosMeshReq { Kind = kind, SpecJson = specJson, Duration = duration });

    /// <summary>
    /// Applies a Chaos Mesh experiment to a component's pods: the Target writes the selector
    /// from the environment, so it selects the same pods as every other primitive.
    /// </summary>
    public Task<ChaosHandle> InjectChaosMeshOnAsync(string component, string kind, IDictionary<string, object?> spec, string duration = "") =>
        InjectAsync(new Chaoslab.ChaosMeshReq { Kind = kind, SpecJson = Spec(spec), Duration = duration, Component = component });

    /// <summary>Kills one of the component's pods.</summary>
    public Task<ChaosHandle> PodKillAsync(string component) =>
        InjectChaosMeshOnAsync(component, "PodChaos", new Dictionary<string, object?> { ["action"] = "pod-kill", ["mode"] = "one" });

    /// <summary>Makes the component's pods unavailable for a while.</summary>
    public Task<ChaosHandle> PodFailureAsync(string component, string duration) =>
        InjectChaosMeshOnAsync(component, "PodChaos", new Dictionary<string, object?> { ["action"] = "pod-failure", ["mode"] = "all" }, duration);

    /// <summary>Cuts the component off from everything in <paramref name="direction"/> (to, from, both).</summary>
    public Task<ChaosHandle> NetworkPartitionAsync(string component, string direction = "both", string duration = "") =>
        InjectChaosMeshOnAsync(component, "NetworkChaos", new Dictionary<string, object?>
        {
            ["action"] = "partition", ["mode"] = "all", ["direction"] = direction,
        }, duration);

    /// <summary>Cuts the component off from one other component only.</summary>
    public Task<ChaosHandle> NetworkPartitionFromAsync(string component, string other, string direction = "both", string duration = "") =>
        InjectAsync(new Chaoslab.ChaosMeshReq
        {
            Kind = "NetworkChaos",
            SpecJson = Spec(new Dictionary<string, object?> { ["action"] = "partition", ["mode"] = "all", ["direction"] = direction }),
            Duration = duration,
            Component = component,
            TargetComponent = other,
        });

    /// <summary>Adds latency to the component's outgoing traffic.</summary>
    public Task<ChaosHandle> NetworkDelayAsync(string component, string latency, string duration = "") =>
        InjectChaosMeshOnAsync(component, "NetworkChaos", new Dictionary<string, object?>
        {
            ["action"] = "delay", ["mode"] = "all", ["delay"] = new Dictionary<string, object?> { ["latency"] = latency },
        }, duration);

    /// <summary>Drops a percentage of the component's packets.</summary>
    public Task<ChaosHandle> NetworkLossAsync(string component, string lossPercent, string duration = "") =>
        InjectChaosMeshOnAsync(component, "NetworkChaos", new Dictionary<string, object?>
        {
            ["action"] = "loss", ["mode"] = "all", ["loss"] = new Dictionary<string, object?> { ["loss"] = lossPercent },
        }, duration);

    /// <summary>Burns CPU in the component's pods.</summary>
    public Task<ChaosHandle> StressCpuAsync(string component, int workers, int load, string duration = "") =>
        InjectChaosMeshOnAsync(component, "StressChaos", new Dictionary<string, object?>
        {
            ["mode"] = "all",
            ["stressors"] = new Dictionary<string, object?> { ["cpu"] = new Dictionary<string, object?> { ["workers"] = workers, ["load"] = load } },
        }, duration);

    /// <summary>Allocates memory in the component's pods.</summary>
    public Task<ChaosHandle> StressMemoryAsync(string component, int workers, string size, string duration = "") =>
        InjectChaosMeshOnAsync(component, "StressChaos", new Dictionary<string, object?>
        {
            ["mode"] = "all",
            ["stressors"] = new Dictionary<string, object?> { ["memory"] = new Dictionary<string, object?> { ["workers"] = workers, ["size"] = size } },
        }, duration);

    /// <summary>
    /// Makes file operations under <paramref name="path"/> on a component's volume fail with
    /// <paramref name="errno"/> (5 is EIO) for <paramref name="percent"/> of calls.
    /// </summary>
    public Task<ChaosHandle> IoFaultAsync(string component, string volumePath, string path, int errno, int percent, string duration = "")
    {
        var spec = new Dictionary<string, object?>
        {
            ["action"] = "fault", ["mode"] = "all", ["volumePath"] = volumePath, ["errno"] = errno, ["percent"] = percent,
        };
        if (!string.IsNullOrEmpty(path))
        {
            spec["path"] = path;
        }
        return InjectChaosMeshOnAsync(component, "IOChaos", spec, duration);
    }

    // ── generic faults ──

    /// <summary>
    /// Injects a generic fault as <paramref name="req"/> describes it, returning once it is in
    /// effect. Prefer the typed helpers; a scenario declares the fault's capability
    /// (<see cref="Capability.NetworkPartition"/> and so on).
    /// </summary>
    public async Task<Fault> InjectFaultAsync(Chaoslab.FaultReq req) =>
        new Fault(_client, await _client.InjectFaultAsync(req, cancellationToken: Cancelled));

    /// <summary>
    /// Cuts <paramref name="component"/> off from <paramref name="other"/> in
    /// <paramref name="direction"/> (to, from, both); an empty other cuts all of its traffic.
    /// </summary>
    public Task<Fault> PartitionAsync(string component, string other = "", string direction = "both", string duration = "") =>
        InjectFaultAsync(new Chaoslab.FaultReq
        {
            Kind = Capability.NetworkPartition, Component = component, TargetComponent = other,
            Direction = direction, Duration = duration,
        });

    /// <summary>Adds <paramref name="latency"/> ("250ms") to the component's outgoing traffic.</summary>
    public Task<Fault> DelayAsync(string component, string latency, string duration = "") =>
        InjectFaultAsync(new Chaoslab.FaultReq
        {
            Kind = Capability.NetworkDelay, Component = component, Latency = latency, Duration = duration,
        });

    /// <summary>Burns <paramref name="load"/> percent of a CPU per worker, charged to the component's containers.</summary>
    public Task<Fault> StressCpuFaultAsync(string component, int workers = 1, int load = 100, string duration = "") =>
        InjectFaultAsync(new Chaoslab.FaultReq
        {
            Kind = Capability.CpuStress, Component = component, Workers = workers, Load = load, Duration = duration,
        });

    /// <summary>Holds <paramref name="size"/> ("256MB") per worker, charged to the component's containers.</summary>
    public Task<Fault> StressMemoryFaultAsync(string component, string size, int workers = 1, string duration = "") =>
        InjectFaultAsync(new Chaoslab.FaultReq
        {
            Kind = Capability.MemoryStress, Component = component, Workers = workers, Size = size, Duration = duration,
        });

    /// <summary>Freezes the component's containers until the fault is reverted.</summary>
    public Task<Fault> PauseAsync(string component, string duration = "") =>
        InjectFaultAsync(new Chaoslab.FaultReq { Kind = Capability.Pause, Component = component, Duration = duration });

    private async Task<ChaosHandle> InjectAsync(Chaoslab.ChaosMeshReq req)
    {
        var handle = await _client.InjectChaosMeshAsync(req, cancellationToken: Cancelled);
        if (!string.IsNullOrEmpty(handle.RenderedYaml))
        {
            await StepAsync($"[dry-run] would apply {req.Kind}:\n{handle.RenderedYaml}");
        }
        return new ChaosHandle(_client, handle, Cancelled);
    }

    internal static string Spec(IDictionary<string, object?> spec) => JsonSerializer.Serialize(spec);

    internal static long UnixNanos(DateTimeOffset t) => (t.UtcTicks - DateTimeOffset.UnixEpoch.UtcTicks) * 100;
}
