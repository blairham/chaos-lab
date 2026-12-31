// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package exposition reads the Prometheus text exposition format, enough to
// answer PodMetric: the value of metric X for the series matching these labels,
// and whether the exposition has metric X at all.
//
// It is a line-level parser rather than github.com/prometheus/common/expfmt,
// whose parser needs a process-wide name validation scheme set before it will
// run. Line by line also covers histograms and summaries: the text format
// exposes them as ordinary series with _bucket, _sum and _count suffixes, so a
// caller that wants a bucket asks for foo_bucket with le="0.5".
//
// It does not read the protobuf format, exemplars or OpenMetrics-only syntax.
package exposition

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
)

// Options says how forgiving Select is.
type Options struct {
	// Lenient reads the way a scraper of third-party exporters wants: a
	// malformed line is skipped rather than failing the scrape, anything after
	// a sample's value is ignored, an escape the format does not define is
	// kept verbatim, and an empty matcher value also matches a label the
	// series does not carry (as a PromQL matcher does). The default, strict,
	// fails on the first malformed line and requires every matcher label.
	Lenient bool
}

// Sample is one parsed series line.
type Sample struct {
	Labels map[string]string
	Name   string
	Value  float64
	// TimestampMs is the sample's own timestamp, 0 when it has none.
	TimestampMs int64
}

// Select reads a text exposition from r and returns name's series whose labels
// include every pair in want, keyed by Canonical of their labels. present says
// whether the exposition has name at all: a series of it, or a HELP or TYPE
// line for it or, for a histogram's or summary's _bucket, _sum and _count, for
// its family. A metric that is present with no matching series is an empty map
// and present true, which a caller must not confuse with a metric that is not
// exposed (a misspelled name).
func Select(
	r io.Reader,
	name string,
	want map[string]string,
	opts Options,
) (values map[string]float64, present bool, err error) {
	if name == "" {
		return nil, false, errors.New("exposition: a metric name is required")
	}
	values = map[string]float64{}
	sc := bufio.NewScanner(r)
	// A metric with many labels can pass the default 64 KiB token.
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#") {
			if declares(line, name) {
				present = true
			}
			continue
		}
		s, err := parse(line, opts.Lenient)
		if err != nil {
			if opts.Lenient {
				continue
			}
			return nil, false, err
		}
		if s.Name != name {
			continue
		}
		present = true
		if matches(s.Labels, want, opts.Lenient) {
			values[Canonical(s.Labels)] = s.Value
		}
	}
	if err := sc.Err(); err != nil {
		return nil, false, fmt.Errorf("exposition: read: %w", err)
	}
	return values, present, nil
}

// ParseSample parses one series line, `name{a="1",b="x\"y"} value [timestamp]`,
// strictly.
func ParseSample(line string) (Sample, error) {
	return parse(line, false)
}

// Canonical renders labels as `a="1",b="2"`, sorted by name, with values
// escaped as the exposition format escapes them; "" when there are none.
func Canonical(labels map[string]string) string {
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var b strings.Builder
	for i, k := range keys {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(k)
		b.WriteString(`="`)
		b.WriteString(labelEscaper.Replace(labels[k]))
		b.WriteByte('"')
	}
	return b.String()
}

var labelEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

// declares reports whether a comment line is a HELP or TYPE for name, or a
// TYPE that makes name one of a histogram's or summary's parts.
func declares(line, name string) bool {
	f := strings.Fields(line)
	if len(f) < 3 || f[0] != "#" || (f[1] != "HELP" && f[1] != "TYPE") {
		return false
	}
	if f[2] == name {
		return true
	}
	if f[1] != "TYPE" || len(f) < 4 || (f[3] != "histogram" && f[3] != "summary") {
		return false
	}
	for _, suffix := range []string{"_bucket", "_sum", "_count"} {
		if name == f[2]+suffix && (suffix != "_bucket" || f[3] == "histogram") {
			return true
		}
	}
	return false
}

func matches(have, want map[string]string, lenient bool) bool {
	for k, v := range want {
		got, ok := have[k]
		if !ok && (!lenient || v != "") {
			return false
		}
		if got != v {
			return false
		}
	}
	return true
}

func parse(line string, lenient bool) (Sample, error) {
	s := Sample{Labels: map[string]string{}}
	i := strings.IndexAny(line, "{ \t")
	if i <= 0 {
		return s, fmt.Errorf("not a sample: %q", line)
	}
	s.Name = line[:i]
	rest := line[i:]
	if rest[0] == '{' {
		var err error
		if rest, err = parseLabels(rest[1:], s.Labels, lenient); err != nil {
			return s, fmt.Errorf("%w in %q", err, line)
		}
	}
	f := strings.Fields(rest)
	if len(f) == 0 || (len(f) > 2 && !lenient) {
		return s, fmt.Errorf("no value in %q", line)
	}
	v, err := strconv.ParseFloat(f[0], 64)
	if err != nil {
		return s, fmt.Errorf("value %q in %q", f[0], line)
	}
	s.Value = v
	if len(f) >= 2 {
		ts, err := strconv.ParseInt(f[1], 10, 64)
		if err != nil && !lenient {
			return s, fmt.Errorf("timestamp %q in %q", f[1], line)
		}
		if err == nil {
			s.TimestampMs = ts
		}
	}
	return s, nil
}

// parseLabels reads `a="1",b="2"}` into into and returns what follows the
// closing brace.
func parseLabels(in string, into map[string]string, lenient bool) (string, error) {
	for {
		in = strings.TrimLeft(in, " \t")
		if strings.HasPrefix(in, "}") {
			return in[1:], nil
		}
		eq := strings.IndexByte(in, '=')
		if eq <= 0 {
			return "", errors.New("label without a value")
		}
		key := strings.TrimSpace(in[:eq])
		in = strings.TrimLeft(in[eq+1:], " \t")
		if !strings.HasPrefix(in, `"`) {
			return "", fmt.Errorf("label %s: value is not quoted", key)
		}
		val, rest, err := unquote(in[1:], lenient)
		if err != nil {
			return "", fmt.Errorf("label %s: %w", key, err)
		}
		into[key] = val
		in = strings.TrimPrefix(strings.TrimLeft(rest, " \t"), ",")
	}
}

// unquote reads an escaped label value up to its closing quote. The format
// defines \\, \" and \n. Strict reads any other \x as x; lenient keeps it as
// written.
func unquote(in string, lenient bool) (val, rest string, err error) {
	var b strings.Builder
	for i := 0; i < len(in); i++ {
		switch c := in[i]; c {
		case '"':
			return b.String(), in[i+1:], nil
		case '\\':
			if i+1 == len(in) {
				return "", "", errors.New("unterminated escape")
			}
			i++
			switch e := in[i]; {
			case e == 'n':
				b.WriteByte('\n')
			case e == '\\', e == '"', !lenient:
				b.WriteByte(e)
			default:
				b.WriteByte('\\')
				b.WriteByte(e)
			}
		default:
			b.WriteByte(c)
		}
	}
	return "", "", errors.New("unterminated value")
}
