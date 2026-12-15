// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package chaos

import "fmt"

// VerdictUnset reports whether v carries no deliberately chosen status, so the
// host must fail it closed rather than read the proto3 default (STATUS_PASS = 0)
// as a pass.
//
// A current SDK sets status_set on every verdict, so its verdicts are never
// unset here (it has already turned an author's unset verdict into a FAIL). An
// older plugin never sends status_set, and for it the only shape that cannot be
// told apart from "never assigned" is PASS with an empty summary: that one fails
// closed, while a legacy PASS that carries a summary still passes. Steps are not
// consulted, because the Go SDK fills them from the run's recorded steps even
// when the author returned a zero Verdict.
func VerdictUnset(v *Verdict) bool {
	if v == nil {
		return true
	}
	return !v.GetStatusSet() && v.GetStatus() == Status_STATUS_PASS && v.GetSummary() == ""
}

// KnownStatus reports whether s is one of the Status values this build knows.
// Anything else came from a plugin built against a newer (or corrupt) proto and
// is treated like a FAIL by every exit-code decision.
func KnownStatus(s Status) bool {
	_, ok := Status_name[int32(s)]
	return ok
}

// StatusName renders a verdict status for people and for the run history:
// PASS / FAIL / SKIP, or UNKNOWN(<n>) for a value outside the enum.
func StatusName(s Status) string {
	switch s {
	case Status_STATUS_PASS:
		return "PASS"
	case Status_STATUS_FAIL:
		return "FAIL"
	case Status_STATUS_SKIP:
		return "SKIP"
	default:
		return fmt.Sprintf("UNKNOWN(%d)", int32(s))
	}
}
