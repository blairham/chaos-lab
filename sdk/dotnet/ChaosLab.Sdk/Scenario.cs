// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

namespace ChaosLab.Sdk;

/// <summary>Outcome status of a scenario run.</summary>
public enum VerdictStatus
{
    Pass,
    Fail,
    Skip,
}

/// <summary>The outcome of a scenario run.</summary>
public sealed record Verdict(VerdictStatus Status, string Summary, IReadOnlyList<string> Steps);

/// <summary>
/// A chaos scenario. It touches only <see cref="Target"/>, the generic chaos primitives,
/// so the same scenario runs against any provider's environment.
/// </summary>
public interface IScenario
{
    /// <summary>Stable identifier used by <c>chaos-lab run -s</c>.</summary>
    string Name { get; }

    /// <summary>One-line description shown by <c>chaos-lab list</c>.</summary>
    string Description { get; }

    /// <summary>
    /// Capabilities this scenario needs from the environment, as strings. Use the
    /// <see cref="Capability"/> constants for the core names and a literal for anything an
    /// extension or environment provides. A run whose environment lacks one is skipped
    /// before anything is stood up.
    /// </summary>
    IReadOnlyList<string> Required { get; }

    /// <summary>
    /// The environment this scenario declares (components, knobs, environment overrides),
    /// which a provider stands up for the run; null to use whatever the provider is given.
    /// Build it with <see cref="Rigs"/>.
    /// </summary>
    Chaoslab.Stack? Rig => null;

    /// <summary>
    /// Environment files (a compose file, for example) handed to the provider as they are.
    /// They take precedence over <see cref="Rig"/>.
    /// </summary>
    IReadOnlyList<string> StackFiles => Array.Empty<string>();

    /// <summary>Drive the target and return a verdict.</summary>
    Task<Verdict> RunAsync(Target target, CancellationToken ct = default);
}

/// <summary>
/// Builds a <see cref="Chaoslab.Stack"/>: <c>Rigs.Of("web", "cache").Knob("web.image",
/// "nginx").Env("web", new() { ["GREETING"] = "hi" })</c>. A provider that runs compose
/// renders it with chaos-lab's sdk/go/rig, whose package doc lists the knobs.
/// </summary>
public static class Rigs
{
    /// <summary>A rig of the named components.</summary>
    public static Chaoslab.Stack Of(params string[] components)
    {
        var r = new Chaoslab.Stack();
        r.Components.AddRange(components);
        return r;
    }

    /// <summary>Sets one knob, named <c>component.knob</c>.</summary>
    public static Chaoslab.Stack Knob(this Chaoslab.Stack r, string key, string value)
    {
        r.Knobs[key] = value;
        return r;
    }

    /// <summary>Sets one component's environment variables, replacing any set before.</summary>
    public static Chaoslab.Stack Env(this Chaoslab.Stack r, string component, IReadOnlyDictionary<string, string> env)
    {
        var o = new Chaoslab.EnvOverride();
        foreach (var (k, v) in env)
        {
            o.Env[k] = v;
        }
        r.EnvOverrides[component] = o;
        return r;
    }
}

/// <summary>
/// The core capability names, mirroring chaos-lab's pkg/chaos/caps.go. They are constants for
/// spelling safety only: a capability an extension or environment mints is an ordinary string.
/// </summary>
public static class Capability
{
    /// <summary>Kill, stop and scale components.</summary>
    public const string InfraFault = "infra-fault";

    /// <summary>Dump a component's state.</summary>
    public const string StateDump = "state-dump";

    /// <summary>Change a component's configuration at run time.</summary>
    public const string ConfigFault = "config-fault";

    /// <summary>Produce to and administer Kafka topics.</summary>
    public const string KafkaAdmin = "kafka-admin";

    /// <summary>Read a component's metrics.</summary>
    public const string MetricsScrape = "metrics-scrape";

    /// <summary>Chaos Mesh experiments: network, stress, IO, time and container faults.</summary>
    public const string ChaosMesh = "chaos-mesh";

    /// <summary>Address one instance (pod) of a replicated component.</summary>
    public const string PodScoped = "pod-scoped";

    /// <summary>Run a command inside a component.</summary>
    public const string Exec = "exec";

    /// <summary>Read a container's CPU and memory as the platform measures them.</summary>
    public const string ContainerUsage = "container-usage";

    /// <summary>Read and write the environment's Redis. Kafka's primitives go by <see cref="KafkaAdmin"/>.</summary>
    public const string Redis = "redis";

    /// <summary>HardKill restarts a component's containers in place rather than replacing them.</summary>
    public const string KillInPlace = "kill-in-place";

    /// <summary>The network-partition fault (<see cref="Target.PartitionAsync"/>).</summary>
    public const string NetworkPartition = "network-partition";

    /// <summary>The network-delay fault (<see cref="Target.DelayAsync"/>).</summary>
    public const string NetworkDelay = "network-delay";

    /// <summary>The cpu-stress fault (<see cref="Target.StressCpuFaultAsync"/>).</summary>
    public const string CpuStress = "cpu-stress";

    /// <summary>The memory-stress fault (<see cref="Target.StressMemoryFaultAsync"/>).</summary>
    public const string MemoryStress = "memory-stress";

    /// <summary>The pause fault (<see cref="Target.PauseAsync"/>).</summary>
    public const string Pause = "pause";

    // The deprecated enum onto the canonical names: the C# twin of caps.go's capabilityNames.
    private static readonly IReadOnlyDictionary<Chaoslab.Capability, string> LegacyNames =
        new Dictionary<Chaoslab.Capability, string>
        {
            [Chaoslab.Capability.CapInfraFault] = InfraFault,
            [Chaoslab.Capability.CapLegacy2] = "venue-fault",
            [Chaoslab.Capability.CapLegacy3] = "order-seeding",
            [Chaoslab.Capability.CapStateDump] = StateDump,
            [Chaoslab.Capability.CapConfigFault] = ConfigFault,
            [Chaoslab.Capability.CapKafkaAdmin] = KafkaAdmin,
            [Chaoslab.Capability.CapMetricsScrape] = MetricsScrape,
            [Chaoslab.Capability.CapChaosMesh] = ChaosMesh,
            [Chaoslab.Capability.CapPodScoped] = PodScoped,
        };

    /// <summary>The canonical name for a deprecated enum value, or "" for unspecified or unknown.</summary>
    public static string NameOf(Chaoslab.Capability c) =>
        LegacyNames.TryGetValue(c, out var name) ? name : "";

    /// <summary>
    /// Deprecated enum values as canonical names, dropping unknown ones: an empty capability
    /// would be one no environment can ever offer.
    /// </summary>
    public static IReadOnlyList<string> NamesOf(IEnumerable<Chaoslab.Capability> caps) =>
        caps.Select(NameOf).Where(n => n.Length > 0).ToArray();

    /// <summary>
    /// Parses an enum spelling ("CAP_INFRA_FAULT") back to its value, so a name pasted from
    /// the deprecated enum means what it says instead of a capability nobody offers.
    /// </summary>
    internal static bool TryParseLegacy(string s, out Chaoslab.Capability c)
    {
        foreach (var (value, name) in LegacyNames)
        {
            if (string.Equals(s, "CAP_" + name.Replace('-', '_').ToUpperInvariant(), StringComparison.Ordinal))
            {
                c = value;
                return true;
            }
        }
        c = Chaoslab.Capability.CapUnspecified;
        return false;
    }
}
