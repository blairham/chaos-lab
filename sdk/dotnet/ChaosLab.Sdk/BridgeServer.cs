// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

using System.Net.Sockets;

using Grpc.Core;
using Grpc.Net.Client;

using Microsoft.AspNetCore.Builder;
using Microsoft.AspNetCore.Hosting;
using Microsoft.AspNetCore.Server.Kestrel.Core;
using Microsoft.Extensions.DependencyInjection;
using Microsoft.Extensions.Hosting;
using Microsoft.Extensions.Logging;

namespace ChaosLab.Sdk;

/// <summary>
/// A scenario's identity and required capabilities, for List and Describe. <paramref name="Rig"/> is
/// the environment it declares, which a provider stands up for the run; null when it declares none.
/// <paramref name="StackFiles"/> names environment files handed to the provider instead, which take
/// precedence over <paramref name="Rig"/>.
/// </summary>
public sealed record ScenarioDescriptor(
    string Name,
    string Description,
    IReadOnlyList<string> Required,
    Chaoslab.RigSpec? Rig = null,
    IReadOnlyList<string>? StackFiles = null)
{
    /// <summary>
    /// For callers still holding the deprecated <c>Chaoslab.Capability</c> enum. It converts to
    /// canonical names, so the SDK keeps one representation and only the wire knows about
    /// the enum field.
    /// </summary>
    public ScenarioDescriptor(
        string name,
        string description,
        IReadOnlyList<Chaoslab.Capability> required,
        Chaoslab.RigSpec? rig = null,
        IReadOnlyList<string>? stackFiles = null)
        : this(name, description, Capability.NamesOf(required), rig, stackFiles)
    {
    }
}

/// <summary>
/// Runs one scenario. The Target client is already dialed against the host's Target
/// socket; the handler drives it, streams progress, and writes the final Verdict to the
/// stream. A harness with its own scenario model serves through this seam.
///
/// <paramref name="parameters"/> is the opaque bag from <c>chaos-lab run --set k=v</c>;
/// the host never reads it.
/// </summary>
public delegate Task RunHandler(
    string scenarioName,
    IReadOnlyDictionary<string, string> parameters,
    Chaoslab.Target.TargetClient target,
    IServerStreamWriter<Chaoslab.RunEvent> stream,
    ServerCallContext context);

/// <summary>
/// The serving core: hosts the Scenario gRPC service on the bridge's unix socket and
/// dispatches Run to a <see cref="RunHandler"/>. <see cref="BridgeHost"/> builds on it.
/// </summary>
public static class BridgeServer
{
    /// <summary>
    /// Serve the given scenarios using the supplied runner. Blocks until terminated. The
    /// process exits on its own when the bridge that launched it is gone; see
    /// <see cref="HostWatch"/>. A runner's <c>context.CancellationToken</c> is not canceled
    /// then: link it with <see cref="HostWatch.Token"/>, as <see cref="BridgeHost"/> does.
    /// </summary>
    public static async Task ServeAsync(IReadOnlyList<ScenarioDescriptor> descriptors, RunHandler runner)
    {
        var socket = Environment.GetEnvironmentVariable("CHAOSLAB_SCENARIO_SOCKET");
        if (string.IsNullOrEmpty(socket))
        {
            await Console.Error.WriteLineAsync("CHAOSLAB_SCENARIO_SOCKET is not set: run this through the chaos-lab-exec-scenario bridge");
            Environment.Exit(1);
            return;
        }

        // Before anything that can block: a bridge killed while this process starts must not
        // leave it behind.
        HostWatch.Start();

        var builder = WebApplication.CreateBuilder();
        builder.Logging.ClearProviders(); // keep output clean; the bridge routes it to stderr
        builder.WebHost.ConfigureKestrel(o =>
            o.ListenUnixSocket(socket, lo => lo.Protocols = HttpProtocols.Http2));
        builder.Services.AddGrpc();
        builder.Services.AddSingleton(new RawCatalog(descriptors, runner));

        var app = builder.Build();
        app.MapGrpcService<RawScenarioService>();
        await Console.Error.WriteLineAsync($"chaos-sdk: serving {descriptors.Count} scenario(s) on {socket}");
        await app.RunAsync();
    }

    /// <summary>Builds a gRPC channel over the host's Target unix socket.</summary>
    public static GrpcChannel UnixChannel(string endpoint)
    {
        const string scheme = "unix://";
        var path = endpoint.StartsWith(scheme, StringComparison.Ordinal) ? endpoint[scheme.Length..] : endpoint;
        var handler = new SocketsHttpHandler
        {
            ConnectCallback = async (_, ct) =>
            {
                var sock = new Socket(AddressFamily.Unix, SocketType.Stream, ProtocolType.Unspecified);
                await sock.ConnectAsync(new UnixDomainSocketEndPoint(path), ct);
                return new NetworkStream(sock, ownsSocket: true);
            },
        };
        return GrpcChannel.ForAddress(
            "http://localhost",
            new GrpcChannelOptions
            {
                HttpHandler = handler,
                // Unbounded receive: this is a local, trusted unix socket to the chaos-lab host,
                // and one LogLinesSince reply from a busy component can exceed gRPC's 4MB
                // default, which would fail a scenario on plumbing rather than on its assertions.
                MaxReceiveMessageSize = null,
            }
        );
    }

    /// <summary>
    /// Maps an SDK Verdict to the wire's. It always sets <c>StatusSet</c>, so the host knows
    /// the status was chosen. A null verdict (a <c>RunAsync</c> that returned none) and an
    /// undefined <see cref="VerdictStatus"/> are both an explicit FAIL.
    /// </summary>
    public static Chaoslab.Verdict ToProto(Verdict? v)
    {
        if (v is null)
        {
            return new Chaoslab.Verdict
            {
                Status = Chaoslab.Status.Fail,
                Summary = "scenario returned no verdict",
                StatusSet = true,
            };
        }
        var pv = new Chaoslab.Verdict
        {
            Status = v.Status switch
            {
                VerdictStatus.Pass => Chaoslab.Status.Pass,
                VerdictStatus.Skip => Chaoslab.Status.Skip,
                _ => Chaoslab.Status.Fail,
            },
            Summary = v.Summary ?? "",
            StatusSet = true,
        };
        foreach (var step in v.Steps ?? [])
        {
            pv.Steps.Add(step);
        }
        return pv;
    }
}

internal sealed class RawCatalog
{
    public IReadOnlyList<ScenarioDescriptor> Descriptors { get; }
    public IReadOnlyDictionary<string, ScenarioDescriptor> ByName { get; }
    public RunHandler Runner { get; }

    public RawCatalog(IReadOnlyList<ScenarioDescriptor> descriptors, RunHandler runner)
    {
        Descriptors = descriptors;
        ByName = descriptors.ToDictionary(d => d.Name);
        Runner = runner;
    }
}

internal sealed class RawScenarioService : Chaoslab.Scenario.ScenarioBase
{
    private readonly RawCatalog _catalog;

    public RawScenarioService(RawCatalog catalog) => _catalog = catalog;

    public override Task<Chaoslab.ScenarioList> List(Chaoslab.Empty request, ServerCallContext context)
    {
        var list = new Chaoslab.ScenarioList();
        foreach (var d in _catalog.Descriptors)
        {
            list.Scenarios.Add(Info(d));
        }
        return Task.FromResult(list);
    }

    public override Task<Chaoslab.ScenarioInfo> Describe(Chaoslab.DescribeRequest request, ServerCallContext context)
    {
        if (!_catalog.ByName.TryGetValue(request.Name, out var d))
        {
            throw new RpcException(new Status(StatusCode.NotFound, $"no scenario {request.Name}"));
        }
        return Task.FromResult(Info(d));
    }

    public override async Task Run(
        Chaoslab.RunRequest request,
        IServerStreamWriter<Chaoslab.RunEvent> responseStream,
        ServerCallContext context)
    {
        if (!_catalog.ByName.ContainsKey(request.Scenario))
        {
            throw new RpcException(new Status(StatusCode.NotFound, $"no scenario {request.Scenario}"));
        }
        using var channel = BridgeServer.UnixChannel(request.TargetEndpoint);
        // context.CancellationToken fires when the host cancels the run; the runner hands it
        // to the scenario.
        var client = new Chaoslab.Target.TargetClient(channel);
        using var tracked = HostWatch.Track();
        await _catalog.Runner(request.Scenario, request.Params, client, responseStream, context);
    }

    /// <summary>
    /// Fills the wire message. Capabilities go to required_caps, except a name spelled like
    /// the deprecated enum ("CAP_INFRA_FAULT"), which goes to the enum field: sent as a
    /// string it would require a capability nobody offers, and the scenario would skip
    /// everywhere. The host unions both fields onto the same names.
    /// </summary>
    internal static Chaoslab.ScenarioInfo Info(ScenarioDescriptor d)
    {
        var info = new Chaoslab.ScenarioInfo { Name = d.Name, Description = d.Description };
        foreach (var c in d.Required)
        {
            if (Capability.TryParseLegacy(c, out var legacy))
            {
                info.Required.Add(legacy);
            }
            else
            {
                info.RequiredCaps.Add(c);
            }
        }
        if (d.Rig is not null)
        {
            info.Rig = d.Rig;
        }
        if (d.StackFiles is not null)
        {
            info.StackFiles.AddRange(d.StackFiles);
        }
        return info;
    }
}
