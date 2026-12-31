// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package host

import (
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// fakeStream replays a fixed list of events, then ends with end (io.EOF when nil).
type fakeStream struct {
	end error
	evs []*chaos.RunEvent
}

func (f *fakeStream) Recv() (*chaos.RunEvent, error) {
	if len(f.evs) == 0 {
		if f.end != nil {
			return nil, f.end
		}
		return nil, io.EOF
	}
	ev := f.evs[0]
	f.evs = f.evs[1:]
	return ev, nil
}

type recSink struct{ steps, logs []string }

func (r *recSink) Step(s string)      { r.steps = append(r.steps, s) }
func (r *recSink) Log(c, line string) { r.logs = append(r.logs, c+": "+line) }

func step(s string) *chaos.RunEvent {
	return &chaos.RunEvent{Kind: &chaos.RunEvent_Step{Step: &chaos.Step{Text: s}}}
}

func verdict(st chaos.Status, summary string) *chaos.RunEvent {
	return &chaos.RunEvent{
		Kind: &chaos.RunEvent_Verdict{Verdict: &chaos.Verdict{Status: st, Summary: summary, StatusSet: true}},
	}
}

// A plugin that dies mid-run used to yield (nil, err), so the CLI recorded
// nothing. It must yield a FAIL result carrying the error, plus the error.
func TestCollectCrashMidRunReturnsAFailResult(t *testing.T) {
	boom := errors.New("transport is closing")
	res, err := collect("S", &fakeStream{evs: []*chaos.RunEvent{step("killing api")}, end: boom}, nil, DefaultName)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want it to wrap %v", err, boom)
	}
	if res == nil || res.Status != chaos.Status_STATUS_FAIL || !strings.Contains(res.Summary, "transport is closing") {
		t.Fatalf("res = %+v, want a FAIL whose summary carries the error", res)
	}
	if len(res.Steps) != 1 || res.Steps[0] != "killing api" {
		t.Errorf("steps = %v, want the steps received before the crash", res.Steps)
	}
}

func TestCollectFirstVerdictIsFinal(t *testing.T) {
	sink := &recSink{}
	res, err := collect("S", &fakeStream{evs: []*chaos.RunEvent{
		step("a"),
		verdict(chaos.Status_STATUS_PASS, "recovered"),
		step("after the verdict"),
		verdict(chaos.Status_STATUS_PASS, "again"),
	}}, sink, DefaultName)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != chaos.Status_STATUS_PASS || res.Summary != "recovered" {
		t.Errorf("res = %+v, want the FIRST verdict (PASS, recovered)", res)
	}
	if len(sink.steps) != 1 {
		t.Errorf("sink steps = %v, want the post-verdict step dropped", sink.steps)
	}
	if len(sink.logs) != 1 || !strings.Contains(sink.logs[0], "ignored 2 event(s)") {
		t.Errorf("sink logs = %v, want one note that 2 events were ignored", sink.logs)
	}
}

// Last-verdict-wins let a FAIL be overwritten by a later PASS. Either order of
// contradictory verdicts is a FAIL.
func TestCollectContradictoryVerdictsFail(t *testing.T) {
	for name, evs := range map[string][]*chaos.RunEvent{
		"fail then pass": {verdict(chaos.Status_STATUS_FAIL, "lost an order"), verdict(chaos.Status_STATUS_PASS, "ok")},
		"pass then fail": {verdict(chaos.Status_STATUS_PASS, "ok"), verdict(chaos.Status_STATUS_FAIL, "lost an order")},
		"pass then skip": {verdict(chaos.Status_STATUS_PASS, "ok"), verdict(chaos.Status_STATUS_SKIP, "n/a")},
	} {
		res, err := collect("S", &fakeStream{evs: evs}, nil, DefaultName)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != chaos.Status_STATUS_FAIL || !strings.Contains(res.Summary, "contradictory verdicts") {
			t.Errorf("%s: res = %+v, want a contradictory-verdicts FAIL", name, res)
		}
	}
}

// A legacy plugin's zero Verdict (status 0, no summary, no status_set) used to be
// recorded as PASS.
func TestCollectUnsetVerdictFailsClosed(t *testing.T) {
	zero := &chaos.RunEvent{Kind: &chaos.RunEvent_Verdict{Verdict: &chaos.Verdict{}}}
	res, err := collect("S", &fakeStream{evs: []*chaos.RunEvent{zero}}, nil, DefaultName)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != chaos.Status_STATUS_FAIL {
		t.Errorf("res = %+v, want FAIL for a verdict with no status set", res)
	}
	legacy := &chaos.RunEvent{Kind: &chaos.RunEvent_Verdict{Verdict: &chaos.Verdict{Summary: "recovered"}}}
	res, _ = collect("S", &fakeStream{evs: []*chaos.RunEvent{legacy}}, nil, DefaultName)
	if res.Status != chaos.Status_STATUS_PASS {
		t.Errorf("legacy PASS with a summary: res = %+v, want PASS", res)
	}
}

func TestCollectNoVerdictFails(t *testing.T) {
	res, err := collect("S", &fakeStream{evs: []*chaos.RunEvent{step("a")}}, nil, DefaultName)
	if err != nil || res.Status != chaos.Status_STATUS_FAIL || res.Summary != "no verdict received" {
		t.Errorf("res, err = %+v, %v; want FAIL no verdict received", res, err)
	}
}

// A stream that breaks AFTER the verdict changes nothing: the verdict is final.
func TestCollectBreakAfterVerdictKeepsVerdict(t *testing.T) {
	res, err := collect(
		"S",
		&fakeStream{evs: []*chaos.RunEvent{verdict(chaos.Status_STATUS_PASS, "ok")}, end: errors.New("eof-ish")},
		nil, DefaultName,
	)

	if err != nil || res.Status != chaos.Status_STATUS_PASS {
		t.Errorf("res, err = %+v, %v; want the PASS verdict and no error", res, err)
	}
}

// A skip names the reasons the target gave for what it lacks, and only those.
func TestWhyMissingQuotesTheTargetsReasons(t *testing.T) {
	ti := &chaos.TargetInfo{Unavailable: map[string]string{
		chaos.CapContainerUsage: "prometheus has no samples", "other": "not asked",
	}}
	if got := whyMissing(ti, []string{"chaos-mesh", chaos.CapContainerUsage}); got !=
		" (container-usage: prometheus has no samples)" {
		t.Errorf("whyMissing = %q", got)
	}
	if got := whyMissing(&chaos.TargetInfo{}, []string{"chaos-mesh"}); got != "" {
		t.Errorf("whyMissing with no reasons = %q, want empty", got)
	}
}
