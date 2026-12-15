// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package scenario

import (
	"testing"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// A zero Verdict used to go out as STATUS_PASS, the proto3 default. It must go
// out as an explicit FAIL, with status_set, so even a host that predates
// status_set fails it.
func TestZeroVerdictIsSentAsFail(t *testing.T) {
	for name, v := range map[string]Verdict{
		"zero":                   {},
		"zero with steps":        {Steps: []string{"a"}},
		"literal PASS, no story": {Status: chaos.Status_STATUS_PASS},
	} {
		pv := v.toProto()
		if pv.GetStatus() != chaos.Status_STATUS_FAIL || !pv.GetStatusSet() || pv.GetSummary() == "" {
			t.Errorf("%s: sent %v, want an explicit FAIL with a summary", name, pv)
		}
	}
}

func TestChosenVerdictsKeepTheirStatus(t *testing.T) {
	tg := &Target{}
	cases := map[string]struct {
		v    Verdict
		want chaos.Status
	}{
		"t.Pass with an empty summary": {tg.Pass(""), chaos.Status_STATUS_PASS},
		"t.Skip":                       {tg.Skip("no"), chaos.Status_STATUS_SKIP},
		"literal PASS with a summary":  {Verdict{Status: chaos.Status_STATUS_PASS, Summary: "ok"}, chaos.Status_STATUS_PASS},
		"literal FAIL, no summary":     {Verdict{Status: chaos.Status_STATUS_FAIL}, chaos.Status_STATUS_FAIL},
	}
	for name, c := range cases {
		pv := c.v.toProto()
		if pv.GetStatus() != c.want || !pv.GetStatusSet() {
			t.Errorf("%s: sent %v, want status %v with status_set", name, pv, c.want)
		}
	}
}
