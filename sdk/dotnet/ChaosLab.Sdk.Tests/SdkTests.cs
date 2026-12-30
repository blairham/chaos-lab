// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

using System.Reflection;
using System.Text.Json;
using System.Text.RegularExpressions;

using Google.Protobuf;
using Grpc.Core;

using Xunit;

namespace ChaosLab.Sdk.Tests;

/// <summary>A CallInvoker that records each unary request and answers with a canned response.</summary>
internal sealed class RecordingInvoker : CallInvoker
{
    public List<(string Method, IMessage Request)> Calls { get; } = new();

    public Dictionary<string, IMessage> Responses { get; } = new();

    public override AsyncUnaryCall<TResponse> AsyncUnaryCall<TRequest, TResponse>(
        Method<TRequest, TResponse> method, string? host, CallOptions options, TRequest request)
    {
        Calls.Add((method.Name, (IMessage)request));
        var response = Responses.TryGetValue(method.Name, out var r) ? (TResponse)r : Activator.CreateInstance<TResponse>();
        return new AsyncUnaryCall<TResponse>(
            Task.FromResult(response), Task.FromResult(new Metadata()),
            () => Status.DefaultSuccess, () => new Metadata(), () => { });
    }

    public override TResponse BlockingUnaryCall<TRequest, TResponse>(
        Method<TRequest, TResponse> method, string? host, CallOptions options, TRequest request) =>
        throw new NotSupportedException();

    public override AsyncServerStreamingCall<TResponse> AsyncServerStreamingCall<TRequest, TResponse>(
        Method<TRequest, TResponse> method, string? host, CallOptions options, TRequest request) =>
        throw new NotSupportedException();

    public override AsyncClientStreamingCall<TRequest, TResponse> AsyncClientStreamingCall<TRequest, TResponse>(
        Method<TRequest, TResponse> method, string? host, CallOptions options) =>
        throw new NotSupportedException();

    public override AsyncDuplexStreamingCall<TRequest, TResponse> AsyncDuplexStreamingCall<TRequest, TResponse>(
        Method<TRequest, TResponse> method, string? host, CallOptions options) =>
        throw new NotSupportedException();
}

public class CapabilityTests
{
    /// <summary>The C# constants are exactly caps.go's: a drift on either side fails here.</summary>
    [Fact]
    public void ConstantsMatchCapsGo()
    {
        var caps = File.ReadAllText(Path.Combine(RepoRoot(), "pkg", "chaos", "caps.go"));
        var goNames = Regex.Matches(caps, @"^\s*Cap\w+\s*=\s*""([a-z-]+)""", RegexOptions.Multiline)
            .Select(m => m.Groups[1].Value).ToHashSet();
        var csNames = typeof(Capability).GetFields(BindingFlags.Public | BindingFlags.Static)
            .Where(f => f.IsLiteral).Select(f => (string)f.GetRawConstantValue()!).ToHashSet();
        Assert.NotEmpty(goNames); // the parse must find something, or this proves nothing
        Assert.Equal(goNames.OrderBy(n => n), csNames.OrderBy(n => n));
    }

    [Fact]
    public void LegacyEnumMapsToCanonicalNames()
    {
        Assert.Equal(Capability.InfraFault, Capability.NameOf(Chaoslab.Capability.CapInfraFault));
        Assert.Equal("", Capability.NameOf(Chaoslab.Capability.CapUnspecified));
        Assert.Equal(
            new[] { Capability.ChaosMesh, Capability.PodScoped },
            Capability.NamesOf(new[] { Chaoslab.Capability.CapChaosMesh, Chaoslab.Capability.CapUnspecified, Chaoslab.Capability.CapPodScoped }));
    }

    internal static string RepoRoot()
    {
        for (var dir = new DirectoryInfo(AppContext.BaseDirectory); dir is not null; dir = dir.Parent)
        {
            if (File.Exists(Path.Combine(dir.FullName, "pkg", "chaos", "caps.go")))
            {
                return dir.FullName;
            }
        }
        throw new InvalidOperationException("not inside a chaos-lab checkout");
    }
}

public class WireTests
{
    /// <summary>A name spelled like the deprecated enum goes to the enum field; the rest to required_caps.</summary>
    [Fact]
    public void InfoRoutesCapabilitiesAndCarriesTheEnvironment()
    {
        var rig = Rigs.Of("web").Knob("web.image", "nginx");
        var info = RawScenarioService.Info(new ScenarioDescriptor(
            "S", "d", new[] { "CAP_INFRA_FAULT", Capability.ChaosMesh, "kv-probe" }, rig, new[] { "compose.yaml" }));
        Assert.Equal(new[] { Chaoslab.Capability.CapInfraFault }, info.Required);
        Assert.Equal(new[] { Capability.ChaosMesh, "kv-probe" }, info.RequiredCaps);
        Assert.Equal("nginx", info.Stack.Knobs["web.image"]);
        Assert.Equal(new[] { "compose.yaml" }, info.StackFiles);
    }

    [Fact]
    public void VerdictsAlwaysCarryAChosenStatus()
    {
        var none = BridgeServer.ToProto(null);
        Assert.Equal(Chaoslab.Status.Fail, none.Status);
        Assert.True(none.StatusSet);
        var skip = BridgeServer.ToProto(new Verdict(VerdictStatus.Skip, "s", new[] { "a" }));
        Assert.Equal(Chaoslab.Status.Skip, skip.Status);
        Assert.True(skip.StatusSet);
        Assert.Equal(new[] { "a" }, skip.Steps);
        Assert.Equal(Chaoslab.Status.Fail, BridgeServer.ToProto(new Verdict((VerdictStatus)42, "?", [])).Status);
    }

    [Fact]
    public void RigsBuildsTheDeclaration()
    {
        var r = Rigs.Of("api", "db").Knob("api.replicas", "2").Env("api", new Dictionary<string, string> { ["A"] = "1" });
        Assert.Equal(new[] { "api", "db" }, r.Components);
        Assert.Equal("2", r.Knobs["api.replicas"]);
        Assert.Equal("1", r.EnvOverrides["api"].Env["A"]);
    }
}

public class TargetTests
{
    private static (Target T, RecordingInvoker Inv) NewTarget()
    {
        var inv = new RecordingInvoker();
        return (new Target(new Chaoslab.Target.TargetClient(inv), _ => Task.CompletedTask), inv);
    }

    private static Dictionary<string, JsonElement> SpecOf(IMessage req) =>
        JsonSerializer.Deserialize<Dictionary<string, JsonElement>>(((Chaoslab.ChaosMeshReq)req).SpecJson)!;

    /// <summary>
    /// Helpers name the component and let the Target select its pods from the environment;
    /// a selector of their own would match nothing on a provider with other labels.
    /// </summary>
    [Fact]
    public async Task ChaosHelpersSelectByComponent()
    {
        var (t, inv) = NewTarget();
        await t.NetworkPartitionFromAsync("api", "redis", "to", "5m");
        await t.IoFaultAsync("redis", "/data", "", 5, 100);
        await t.StressCpuAsync("api", 1, 100);
        // Every other helper too: one that kept a selector of its own would select
        // nothing on a provider that labels pods differently.
        await t.PodKillAsync("api");
        await t.PodFailureAsync("api", "30s");
        await t.NetworkPartitionAsync("api");
        await t.NetworkDelayAsync("api", "100ms");
        await t.NetworkLossAsync("api", "50");
        await t.StressMemoryAsync("api", 1, "64MB");
        Assert.Equal(9, inv.Calls.Count);
        var part = (Chaoslab.ChaosMeshReq)inv.Calls[0].Request;
        Assert.Equal(("NetworkChaos", "api", "redis", "5m"), (part.Kind, part.Component, part.TargetComponent, part.Duration));
        Assert.Equal("to", SpecOf(part)["direction"].GetString());
        var io = SpecOf(inv.Calls[1].Request);
        Assert.Equal(("/data", 5, false), (io["volumePath"].GetString(), io["errno"].GetInt32(), io.ContainsKey("path")));
        foreach (var (_, req) in inv.Calls)
        {
            Assert.False(SpecOf(req).ContainsKey("selector"), "a helper wrote its own selector");
            Assert.NotEqual("", ((Chaoslab.ChaosMeshReq)req).Component);
        }
    }

    [Fact]
    public async Task FaultHelpersSendTheirKindAndRevertOnce()
    {
        var (t, inv) = NewTarget();
        inv.Responses["InjectFault"] = new Chaoslab.FaultHandle { Id = "h1", Kind = Capability.Pause };
        await t.PartitionAsync("api", "redis", "to", "1m");
        await t.DelayAsync("api", "250ms");
        await t.StressCpuFaultAsync("api", 2, 80);
        await t.StressMemoryFaultAsync("api", "64MB");
        var pause = await t.PauseAsync("api");
        var sent = inv.Calls.Select(c => (Chaoslab.FaultReq)c.Request).ToList();
        Assert.Equal(
            new[] { Capability.NetworkPartition, Capability.NetworkDelay, Capability.CpuStress, Capability.MemoryStress, Capability.Pause },
            sent.Select(r => r.Kind));
        Assert.All(sent, r => Assert.Equal("api", r.Component));
        Assert.Equal(("redis", "to", "1m"), (sent[0].TargetComponent, sent[0].Direction, sent[0].Duration));
        Assert.Equal("250ms", sent[1].Latency);
        Assert.Equal((2, 80), (sent[2].Workers, sent[2].Load));
        Assert.Equal("64MB", sent[3].Size);
        await pause.RevertAsync();
        await pause.RevertAsync();
        var reverts = inv.Calls.Where(c => c.Method == "RevertFault").ToList();
        Assert.Single(reverts);
        Assert.Equal("h1", ((Chaoslab.FaultHandle)reverts[0].Request).Id);
    }

    [Fact]
    public async Task PodStatusesNeedsATargetThatSendsThem()
    {
        var (t, inv) = NewTarget();
        var list = new Chaoslab.PodList { Pods = { "api-1" } };
        inv.Responses["ListPods"] = list;
        await Assert.ThrowsAsync<InvalidOperationException>(() => t.PodStatusesAsync("api"));
        list.Statuses.Add(new Chaoslab.PodStatus { Name = "api-1", Uid = "u1", Restarts = 2, Ready = true });
        list.Statuses.Add(new Chaoslab.PodStatus { Name = "api-2", Uid = "u2", Reason = "SyncError: exceeded quota" });
        list.Pods.Add("api-2");
        Assert.Equal(
            new[] { new PodStatus("api-1", "u1", 2, true), new PodStatus("api-2", "u2", 0, false) { Reason = "SyncError: exceeded quota" } },
            await t.PodStatusesAsync("api"));
    }

    [Fact]
    public async Task HttpRequestCarriesEverything()
    {
        var (t, inv) = NewTarget();
        inv.Responses["HttpRequest"] = new Chaoslab.HttpResp { Code = 503, Body = ByteString.CopyFromUtf8("down") };
        var r = await t.HttpRequestToAsync("api", "api-2", "POST", "/write", new Dictionary<string, string> { ["X"] = "1" }, [1, 2]);
        var req = (Chaoslab.HttpReq)inv.Calls[0].Request;
        Assert.Equal(("api", "api-2", "POST", "/write", "1", 2), (req.Component, req.Pod, req.Method, req.Path, req.Headers["X"], req.Body.Length));
        Assert.Equal((503, "down"), (r.Code, System.Text.Encoding.UTF8.GetString(r.Body)));
    }

    [Fact]
    public async Task ConsumeKafkaSinceCarriesSinceAndTimeout()
    {
        var (t, inv) = NewTarget();
        inv.Responses["ConsumeKafkaSince"] = new Chaoslab.BoolReply { Value = true };
        var since = DateTimeOffset.UnixEpoch.AddSeconds(1.5);
        Assert.True(await t.ConsumeKafkaSinceAsync("orders", since, "o-1", TimeSpan.FromMilliseconds(2500)));
        var req = (Chaoslab.KafkaConsumeReq)inv.Calls[0].Request;
        Assert.Equal("orders", req.Topic);
        Assert.Equal(1_500_000_000L, req.SinceUnixNanos);
        Assert.Equal("o-1", req.Substr);
        Assert.Equal(2500, req.TimeoutMs);
        Assert.Throws<ArgumentOutOfRangeException>(() => Target.ConsumeRequest("orders", since, "", TimeSpan.Zero));
    }

    [Fact]
    public void UnixNanosCountsFromTheEpoch()
    {
        Assert.Equal(0, Target.UnixNanos(DateTimeOffset.UnixEpoch));
        Assert.Equal(1_500_000_000L, Target.UnixNanos(DateTimeOffset.UnixEpoch.AddSeconds(1.5)));
    }
}
