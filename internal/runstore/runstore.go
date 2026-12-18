// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package runstore persists chaos-lab run results to a local append-only history
// file, so the CLI and TUI can show what's been run (the local analog of the old
// chaos-board's ConfigMap run history).
package runstore

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

// Record is one persisted run outcome.
type Record struct {
	Scenario string `json:"scenario"`
	// Target is the provider's name, or attach:<context>.
	Target string `json:"target"`
	// The backend: what the scenario ran on. Records written before these
	// fields existed have only Target.
	Provider        string `json:"provider,omitempty"`
	ProviderVersion string `json:"provider_version,omitempty"`
	TargetKind      string `json:"target_kind,omitempty"` // the Target's name ("kube")
	Environment     string `json:"environment,omitempty"` // the Target's label
	// Mode is the config mode the run was started with (-mode or the
	// default-mode); empty for a run that named its provider.
	Mode string `json:"mode,omitempty"`
	// Missing are the required capabilities a SKIP lacked.
	Missing []string `json:"missing,omitempty"`
	// Plugins is what chaos-lab.lock pinned when the run started: every
	// registry plugin by address, version and digest. Empty when the project
	// requires none.
	Plugins []Plugin `json:"plugins,omitempty"`
	Status  string   `json:"status"` // PASS / FAIL / SKIP / ERROR (the environment was lost)
	Summary string   `json:"summary"`
	AtUnix  int64    `json:"at_unix"`
}

// At returns the record's time.
func (r Record) At() time.Time { return time.Unix(r.AtUnix, 0) }

// Backend is what the run ran on as one word: provider/target, the provider
// alone when no Target was built, or Target for an older record.
func (r Record) Backend() string {
	switch {
	case r.Provider == "":
		return r.Target
	case r.TargetKind == "":
		return r.Provider
	}
	return r.Provider + "/" + r.TargetKind
}

// Store is an append-only JSONL history file.
type Store struct {
	path string
}

// New returns a Store backed by <dir>/history.jsonl.
func New(dir string) *Store {
	return &Store{path: filepath.Join(dir, "history.jsonl")}
}

// Open returns a Store backed by the history file at path.
func Open(path string) *Store { return &Store{path: path} }

// DefaultDir is ~/.chaos-lab (falls back to the working dir's .chaos-lab).
func DefaultDir() string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".chaos-lab")
	}
	return ".chaos-lab"
}

// Append records one run outcome (best-effort; creates the dir/file as needed).
func (s *Store) Append(r Record) error {
	if r.AtUnix == 0 {
		r.AtUnix = time.Now().Unix()
	}
	// 0750/0600: local run history, written and read by the same user's TUI only.
	if err := os.MkdirAll(filepath.Dir(s.path), 0o750); err != nil {
		return err
	}
	f, err := os.OpenFile(s.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	r.Summary = CapSummary(r.Summary)
	line, err := json.Marshal(r)
	if err != nil {
		_ = f.Close() //nolint:errcheck // nothing was written
		return err
	}
	// Close reports a failed append as much as Write does.
	if _, werr := f.Write(append(line, '\n')); werr != nil {
		_ = f.Close() //nolint:errcheck // the write error is the one to report
		return werr
	}
	return f.Close()
}

// maxLineBytes bounds one history line Recent will decode. A longer line is
// SKIPPED, not fatal: the summary is whatever a plugin put in its verdict, so one
// runaway verdict used to fail Recent outright (bufio.Scanner's token-too-long)
// and empty the whole history view over a single record.
const maxLineBytes = 1 << 20

// maxSummaryBytes caps the summary Append writes, so a new record can never be
// the oversize line Recent has to skip.
const maxSummaryBytes = 64 << 10

// CapSummary cuts a summary to the size every store writes (runstore's history line,
// clusterstore's result ConfigMap), without splitting a rune.
func CapSummary(s string) string { return truncateUTF8(s, maxSummaryBytes) }

// Recent returns up to limit records, newest first. A missing file yields none.
func (s *Store) Recent(limit int) ([]Record, error) {
	f, err := os.Open(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer func() { _ = f.Close() }() //nolint:errcheck // read-only

	all, err := readRecords(bufio.NewReader(f), maxLineBytes)
	if err != nil {
		return nil, err
	}

	// Newest first.
	out := make([]Record, 0, len(all))
	for i := len(all) - 1; i >= 0; i-- {
		out = append(out, all[i])
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

// readRecords decodes one Record per line, skipping a line that is not a record
// or that is longer than maxLine (drained to its newline without being held).
func readRecords(rd *bufio.Reader, maxLine int) ([]Record, error) {
	var all []Record
	var line []byte
	oversize := false
	for {
		chunk, err := rd.ReadSlice('\n')
		switch {
		case oversize:
			// still draining a line already rejected
		case len(line)+len(chunk) > maxLine+1: // +1: the newline is not content
			oversize, line = true, line[:0]
		default:
			line = append(line, chunk...)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if !oversize && len(line) > 0 {
			var r Record
			if json.Unmarshal(line, &r) == nil {
				all = append(all, r)
			}
		}
		line, oversize = line[:0], false
		if errors.Is(err, io.EOF) {
			return all, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

// truncateUTF8 cuts s to at most n bytes without splitting a rune, in linear
// time. Invalid bytes become U+FFFD first (what json.Marshal would write anyway),
// so one bad byte costs one replacement character rather than the whole summary;
// the cut then backs off at most three bytes to the start of a rune.
func truncateUTF8(s string, n int) string {
	if len(s) <= n && utf8.ValidString(s) {
		return s
	}
	s = strings.ToValidUTF8(s, "\uFFFD")
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// Plugin is one pinned registry plugin a run had available.
type Plugin struct {
	Address string `json:"address"`
	Version string `json:"version"`
	Digest  string `json:"digest"`
}
