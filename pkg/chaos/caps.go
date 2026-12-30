// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package chaos

// Canonical capability strings. Capabilities are free-form strings compared as
// sets by the host's SKIP gate: the host never needs their meanings. Core
// reserves these names (most are the string forms of the legacy enum);
// extensions and environments mint their own.
const (
	CapInfraFault    = "infra-fault"
	CapStateDump     = "state-dump"
	CapConfigFault   = "config-fault"
	CapKafkaAdmin    = "kafka-admin"
	CapMetricsScrape = "metrics-scrape"
	CapChaosMesh     = "chaos-mesh"
	CapPodScoped     = "pod-scoped"

	// CapExec is "this target can run a command inside a component".
	//
	// String-only, with no enum twin: the enum is deprecated and every SDK
	// already sends strings, so a new name needs no proto change.
	//
	// Name it rather than borrowing another capability: a scenario that execs
	// but declares nothing advertises itself as runnable everywhere, and then
	// dies mid-run on UNIMPLEMENTED after its environment was stood up.
	CapExec = "exec"

	// CapContainerUsage is "this target can read a container's CPU and memory
	// as the platform measures them" (ContainerUsage). String-only, like
	// CapExec.
	CapContainerUsage = "container-usage"

	// CapRedis is "this target can read and write the environment's Redis"
	// (RedisSet, RedisSAdd, RedisScan). String-only, like CapExec. Kafka's
	// primitives go by CapKafkaAdmin.
	CapRedis = "redis"

	// CapKillInPlace is "HardKill restarts a component's containers in
	// place": the same instance (same UID), its restart count up. Without it,
	// HardKill replaces the instance or refuses. String-only, like CapExec.
	CapKillInPlace = "kill-in-place"

	// The generic faults (InjectFault). Each is a FaultReq.kind and the
	// capability of the same name. String-only, like CapExec.
	CapNetworkPartition = "network-partition"
	CapNetworkDelay     = "network-delay"
	CapCPUStress        = "cpu-stress"
	CapMemoryStress     = "memory-stress"
	CapPause            = "pause"
)

// FaultKinds are the generic fault kinds, in a fixed order.
var FaultKinds = []string{CapNetworkPartition, CapNetworkDelay, CapCPUStress, CapMemoryStress, CapPause}

// EndpointPrometheus is the EnvironmentDescriptor.endpoints key of the
// Prometheus ContainerUsage reads.
const EndpointPrometheus = "prometheus"

// EndpointKafka and EndpointRedis are the EnvironmentDescriptor.endpoints keys
// of the Kafka bootstrap servers and the Redis server the Kafka and Redis
// primitives use. Their settings (TLS, credentials) are keys beside them,
// "kafka.tls", "redis.password" and so on; the kube Target documents them.
const (
	EndpointKafka = "kafka"
	EndpointRedis = "redis"
)

// capabilityNames maps the deprecated enum onto the canonical strings, so
// older SDKs/bridges that still emit enum values gate identically against
// string-capability targets (and vice versa) during the transition.
var capabilityNames = map[Capability]string{
	Capability_CAP_INFRA_FAULT:    CapInfraFault,
	Capability_CAP_LEGACY_2:       legacyCap2,
	Capability_CAP_LEGACY_3:       legacyCap3,
	Capability_CAP_STATE_DUMP:     CapStateDump,
	Capability_CAP_CONFIG_FAULT:   CapConfigFault,
	Capability_CAP_KAFKA_ADMIN:    CapKafkaAdmin,
	Capability_CAP_METRICS_SCRAPE: CapMetricsScrape,
	Capability_CAP_CHAOS_MESH:     CapChaosMesh,
	Capability_CAP_POD_SCOPED:     CapPodScoped,
}

// CapabilityName returns the canonical string for a legacy enum value
// ("" for unspecified/unknown).
func CapabilityName(c Capability) string { return capabilityNames[c] }

// RequiredNames returns a scenario's effective required capabilities as a
// deduplicated string set: the union of the new string field and the mapped
// legacy enum field (older SDKs fill only the enum).
func RequiredNames(si *ScenarioInfo) []string {
	return unionNames(si.GetRequiredCaps(), si.GetRequired())
}

// TargetCapabilityNames returns a target's effective capabilities as a
// deduplicated string set: the union of the new string field and the mapped
// legacy enum field.
func TargetCapabilityNames(ti *TargetInfo) []string {
	return unionNames(ti.GetCapabilityNames(), ti.GetCapabilities())
}

func unionNames(names []string, legacy []Capability) []string {
	seen := make(map[string]bool, len(names)+len(legacy))
	out := make([]string, 0, len(names)+len(legacy))
	add := func(n string) {
		if n != "" && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	for _, n := range names {
		add(n)
	}
	for _, c := range legacy {
		add(capabilityNames[c])
	}
	return out
}

// MissingCaps returns the required capability strings absent from have.
func MissingCaps(required, have []string) []string {
	set := make(map[string]bool, len(have))
	for _, c := range have {
		set[c] = true
	}
	var missing []string
	for _, r := range required {
		if !set[r] {
			missing = append(missing, r)
		}
	}
	return missing
}

// CapabilityEnum returns the deprecated enum twin of a canonical capability
// string, and false for a name that has none (an extension-minted name, or a
// string-only one such as CapExec).
func CapabilityEnum(name string) (Capability, bool) {
	for c, n := range capabilityNames {
		if n == name {
			return c, true
		}
	}
	return Capability_CAP_UNSPECIFIED, false
}

// NewTargetInfo builds a TargetInfo carrying both capability forms.
//
// builtin is what the target itself implements; extra is what the environment
// adds. Each extra name with an enum twin is also put on the deprecated enum
// field, so a plugin that reads only the enum sees it too.
func NewTargetInfo(name, label string, builtin []Capability, extra []string) *TargetInfo {
	caps := append([]Capability(nil), builtin...)
	var stringOnly []string
	for _, n := range extra {
		if c, ok := CapabilityEnum(n); ok {
			caps = append(caps, c)
		} else {
			stringOnly = append(stringOnly, n)
		}
	}
	ti := &TargetInfo{Name: name, Label: label, Capabilities: caps}
	// Enum-derived names first, then the string-only extras.
	ti.CapabilityNames = unionNames(append(unionNames(nil, caps), stringOnly...), nil)
	return ti
}
