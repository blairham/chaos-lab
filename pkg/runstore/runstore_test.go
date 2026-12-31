// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package runstore

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestAppendAndRecentNewestFirst(t *testing.T) {
	s := New(t.TempDir())

	for _, name := range []string{"A", "B", "C"} {
		if err := s.Append(Record{Scenario: name, Target: "compose", Status: "PASS", Summary: name + " ok"}); err != nil {
			t.Fatal(err)
		}
	}

	got, err := s.Recent(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("len = %d, want 3", len(got))
	}
	// Newest first: C, B, A.
	if got[0].Scenario != "C" || got[2].Scenario != "A" {
		t.Errorf("order = %s,%s,%s, want C,B,A", got[0].Scenario, got[1].Scenario, got[2].Scenario)
	}
	if got[0].AtUnix == 0 {
		t.Error("Append should stamp AtUnix")
	}
}

func TestRecentLimit(t *testing.T) {
	s := New(t.TempDir())
	for _, n := range []string{"A", "B", "C", "D"} {
		_ = s.Append(Record{Scenario: n})
	}
	got, _ := s.Recent(2)
	if len(got) != 2 || got[0].Scenario != "D" || got[1].Scenario != "C" {
		t.Errorf("Recent(2) = %+v, want [D C]", got)
	}
}

func TestRecentMissingFile(t *testing.T) {
	got, err := New(t.TempDir()).Recent(10)
	if err != nil {
		t.Fatalf("missing file should not error: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("want empty, got %d", len(got))
	}
}

// The summary is plugin-controlled. One oversize line used to fail Recent outright
// (bufio.Scanner: token too long), emptying the whole history over one record.
func TestRecentSkipsAnOversizeLine(t *testing.T) {
	dir := t.TempDir()
	s := New(dir)
	if err := s.Append(Record{Scenario: "before"}); err != nil {
		t.Fatal(err)
	}
	huge, err := json.Marshal(Record{Scenario: "huge", Summary: strings.Repeat("x", 2*maxLineBytes)})
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(dir, "history.jsonl"), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, werr := f.Write(append(huge, '\n')); werr != nil {
		t.Fatal(werr)
	}
	_ = f.Close()
	if aerr := s.Append(Record{Scenario: "after"}); aerr != nil {
		t.Fatal(aerr)
	}

	got, err := s.Recent(0)
	if err != nil {
		t.Fatalf("Recent: %v", err)
	}
	if len(got) != 2 || got[0].Scenario != "after" || got[1].Scenario != "before" {
		t.Fatalf("Recent = %+v, want [after before] with the oversize line skipped", got)
	}
}

// A line exactly at the bound still decodes; the bound is not off by one.
func TestReadRecordsKeepsALineAtTheBound(t *testing.T) {
	line := `{"scenario":"edge"}`
	got, err := readRecords(bufio.NewReaderSize(strings.NewReader(line+"\n"+line), 16), len(line))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d records, want 2 (with and without a trailing newline)", len(got))
	}
	if got, _ := readRecords(bufio.NewReaderSize(strings.NewReader(line+"\n"), 16), len(line)-1); len(got) != 0 {
		t.Fatalf("a line one byte over the bound decoded: %+v", got)
	}
}

// Append caps the summary, so a new record is never the line Recent must skip.
func TestAppendCapsTheSummary(t *testing.T) {
	s := New(t.TempDir())
	if err := s.Append(Record{Scenario: "big", Summary: strings.Repeat("é", maxSummaryBytes)}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Recent(0)
	if err != nil || len(got) != 1 {
		t.Fatalf("Recent = %v, %v", got, err)
	}
	if n := len(got[0].Summary); n > maxSummaryBytes || !utf8.ValidString(got[0].Summary) {
		t.Fatalf(
			"summary is %d bytes (valid UTF-8: %v), want at most %d",
			n,
			utf8.ValidString(got[0].Summary),
			maxSummaryBytes,
		)
	}
}

// One invalid byte must not empty the summary: the old byte-at-a-time trim
// re-validated the whole prefix each step and never reached a valid one while the
// bad byte stayed in it, so it trimmed to "".
func TestTruncateUTF8KeepsTextAroundAnInvalidByte(t *testing.T) {
	in := "\xff" + strings.Repeat("a", 100)
	got := truncateUTF8(in, 50)
	if len(got) != 50 || !utf8.ValidString(got) || !strings.HasPrefix(got, "�") {
		t.Fatalf("truncateUTF8 = %q (%d bytes), want U+FFFD then a's, 50 bytes", got, len(got))
	}
	if got := truncateUTF8(strings.Repeat("é", 10), 5); got != "éé" {
		t.Fatalf("a cut inside a rune = %q, want %q", got, "éé")
	}
	if got := truncateUTF8("ok\xff", 10); got != "ok�" {
		t.Fatalf("short invalid = %q, want it repaired", got)
	}
}

// Records written before a field existed still load, and a run without a mode
// writes no mode key, so older readers see the same line they always did.
func TestOlderRecordsLoadAndModeIsOmitted(t *testing.T) {
	dir := t.TempDir()
	old := `{"scenario":"A","target":"attach:kind-dev","status":"PASS","summary":"ok","at_unix":1}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "history.jsonl"), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	s := New(dir)
	if err := s.Append(
		Record{Scenario: "B", Target: "kind-compose", Provider: "kind-compose", Mode: "local", Status: "PASS"},
	); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(Record{Scenario: "C", Target: "example", Status: "PASS"}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Recent(0)
	if err != nil || len(got) != 3 {
		t.Fatalf("got %+v, %v", got, err)
	}
	if got[2].Scenario != "A" || got[2].Mode != "" || got[2].Backend() != "attach:kind-dev" {
		t.Errorf("older record = %+v", got[2])
	}
	if got[1].Mode != "local" {
		t.Errorf("mode = %q, want local", got[1].Mode)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "history.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if !strings.Contains(lines[1], `"mode":"local"`) || strings.Contains(lines[2], `"mode"`) {
		t.Errorf("mode key: %s / %s", lines[1], lines[2])
	}
}
