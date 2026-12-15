// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package chaos

// Enum values 2 and 3 are frozen from the contract chaos-lab descends from,
// where they named two domain capabilities. A plugin built against it still
// sends them, so they keep mapping onto their original strings: an environment
// that advertises those strings (EnvironmentDescriptor.capability_names) runs
// such a plugin unchanged. Nothing in chaos-lab itself requires or advertises
// them.
const (
	legacyCap2 = "venue-fault"
	legacyCap3 = "order-seeding"
)
