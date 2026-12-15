// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package scenario

import "testing"

func TestTargetParams(t *testing.T) {
	tg := &Target{params: map[string]string{"symbol": "ACME-1", "empty": ""}}

	if got := tg.Param("symbol"); got != "ACME-1" {
		t.Fatalf("Param(symbol) = %q, want ACME-1", got)
	}
	if got := tg.Param("missing"); got != "" {
		t.Fatalf("Param(missing) = %q, want \"\"", got)
	}

	if got := tg.ParamOr("symbol", "def"); got != "ACME-1" {
		t.Fatalf("ParamOr(symbol) = %q, want ACME-1", got)
	}
	if got := tg.ParamOr("missing", "def"); got != "def" {
		t.Fatalf("ParamOr(missing) = %q, want def", got)
	}
	if got := tg.ParamOr("empty", "def"); got != "def" {
		t.Fatalf("ParamOr(empty) = %q, want def (empty value falls back)", got)
	}
}

func TestTargetParamsCopyIsIsolated(t *testing.T) {
	tg := &Target{params: map[string]string{"k": "v"}}
	cp := tg.Params()
	cp["k"] = "mutated"
	cp["new"] = "added"
	if tg.Param("k") != "v" {
		t.Fatalf("Params() returned a live map: mutating the copy changed the target")
	}
	if _, ok := tg.params["new"]; ok {
		t.Fatalf("Params() returned a live map: adding to the copy leaked into the target")
	}
}

func TestTargetParamsNil(t *testing.T) {
	tg := &Target{} // no params set (e.g. TUI run)
	if got := tg.Param("anything"); got != "" {
		t.Fatalf("Param on nil params = %q, want \"\"", got)
	}
	if got := tg.ParamOr("anything", "def"); got != "def" {
		t.Fatalf("ParamOr on nil params = %q, want def", got)
	}
	if got := tg.Params(); len(got) != 0 {
		t.Fatalf("Params() on nil = %v, want empty", got)
	}
}
