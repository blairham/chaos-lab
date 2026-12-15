// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package chaos

import (
	"reflect"
	"testing"
)

// Older SDKs emit only the enum; new SDKs only strings. Both forms must gate
// identically — the union maps enums onto the canonical strings and dedups.
func TestRequiredNamesUnionsEnumAndStrings(t *testing.T) {
	si := &ScenarioInfo{
		Required:     []Capability{Capability_CAP_INFRA_FAULT, Capability_CAP_CHAOS_MESH},
		RequiredCaps: []string{CapInfraFault, "kv-probe"},
	}
	got := RequiredNames(si)
	want := []string{CapInfraFault, "kv-probe", CapChaosMesh}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("RequiredNames = %v, want %v", got, want)
	}
}

func TestTargetCapabilityNamesMapsLegacyEnum(t *testing.T) {
	ti := &TargetInfo{Capabilities: []Capability{
		Capability_CAP_INFRA_FAULT,
		Capability_CAP_LEGACY_3,
	}}
	got := TargetCapabilityNames(ti)
	want := []string{CapInfraFault, "order-seeding"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("TargetCapabilityNames = %v, want %v", got, want)
	}
}

// The transition matrix: an enum-only scenario gates correctly against a
// string-only target, and vice versa.
func TestGatingCrossFormEquivalence(t *testing.T) {
	enumScenario := &ScenarioInfo{Required: []Capability{Capability_CAP_INFRA_FAULT}}
	stringTarget := &TargetInfo{CapabilityNames: []string{CapInfraFault}}
	if m := MissingCaps(RequiredNames(enumScenario), TargetCapabilityNames(stringTarget)); len(m) != 0 {
		t.Fatalf("enum scenario vs string target: unexpected missing %v", m)
	}

	stringScenario := &ScenarioInfo{RequiredCaps: []string{CapKafkaAdmin}}
	enumTarget := &TargetInfo{Capabilities: []Capability{Capability_CAP_KAFKA_ADMIN}}
	if m := MissingCaps(RequiredNames(stringScenario), TargetCapabilityNames(enumTarget)); len(m) != 0 {
		t.Fatalf("string scenario vs enum target: unexpected missing %v", m)
	}

	// And a genuinely missing capability is reported.
	needy := &ScenarioInfo{RequiredCaps: []string{"kv-probe"}}
	if m := MissingCaps(RequiredNames(needy), TargetCapabilityNames(enumTarget)); len(m) != 1 || m[0] != "kv-probe" {
		t.Fatalf("expected [kv-probe] missing, got %v", m)
	}
}

// A plugin built against the contract chaos-lab descends from sends enum 2 and
// 3. They must keep reading as their original strings, or an environment that
// advertises those strings would SKIP every such plugin.
func TestLegacyEnumValuesKeepTheirStrings(t *testing.T) {
	si := &ScenarioInfo{Required: []Capability{Capability_CAP_LEGACY_2, Capability_CAP_LEGACY_3}}
	got := RequiredNames(si)
	want := []string{"venue-fault", "order-seeding"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("RequiredNames = %v, want %v", got, want)
	}
}
