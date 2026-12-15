// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package chaos

import "testing"

func TestVerdictUnset(t *testing.T) {
	cases := []struct {
		v    *Verdict
		name string
		want bool
	}{
		{nil, "nil", true},
		{&Verdict{}, "zero verdict from a legacy plugin", true},
		{&Verdict{Steps: []string{"a"}}, "zero verdict with steps (Go SDK fills them)", true},
		{&Verdict{Status: Status_STATUS_PASS, Summary: "ok"}, "legacy PASS with a summary", false},
		{&Verdict{Status: Status_STATUS_FAIL}, "legacy FAIL with no summary", false},
		{&Verdict{Status: Status_STATUS_SKIP}, "legacy SKIP with no summary", false},
		{&Verdict{StatusSet: true}, "current SDK, explicit PASS with no summary", false},
	}
	for _, c := range cases {
		if got := VerdictUnset(c.v); got != c.want {
			t.Errorf("%s: VerdictUnset = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestStatusNameAndKnown(t *testing.T) {
	for s, want := range map[Status]string{
		Status_STATUS_PASS: "PASS", Status_STATUS_FAIL: "FAIL", Status_STATUS_SKIP: "SKIP", Status(7): "UNKNOWN(7)",
	} {
		if got := StatusName(s); got != want {
			t.Errorf("StatusName(%d) = %q, want %q", s, got, want)
		}
	}
	if KnownStatus(Status(7)) || !KnownStatus(Status_STATUS_SKIP) {
		t.Error("KnownStatus misclassifies")
	}
}
