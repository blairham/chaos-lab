// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package exposition_test

import (
	"maps"
	"strings"
	"testing"

	"github.com/blairham/chaos-lab/pkg/exposition"
)

const body = `# HELP reqs_total Requests.
# TYPE reqs_total counter
reqs_total{code="200",method="GET"} 12
reqs_total{code="503"} 3
# TYPE errors_total counter
# TYPE lat histogram
lat_bucket{le="+Inf"} 5
lat_count 5
`

func sel(t *testing.T, text, name string, want map[string]string, lenient bool) (map[string]float64, bool, error) {
	t.Helper()
	return exposition.Select(strings.NewReader(text), name, want, exposition.Options{Lenient: lenient})
}

// present tells a metric with no matching series from one that is not exposed.
func TestSelectReportsWhetherTheMetricIsPresent(t *testing.T) {
	for _, lenient := range []bool{false, true} {
		for _, tc := range []struct {
			want    map[string]string
			values  map[string]float64
			name    string
			present bool
		}{
			{
				name: "reqs_total", want: map[string]string{"code": "200"}, present: true,
				values: map[string]float64{`code="200",method="GET"`: 12},
			},
			{name: "reqs_total", want: map[string]string{"code": "500"}, values: map[string]float64{}, present: true},
			{name: "errors_total", values: map[string]float64{}, present: true},
			{name: "lat_count", values: map[string]float64{"": 5}, present: true},
			{name: "lat_bucket", values: map[string]float64{`le="+Inf"`: 5}, present: true},
			{name: "no_such", values: map[string]float64{}},
			{name: "reqs", values: map[string]float64{}},
		} {
			got, present, err := sel(t, body, tc.name, tc.want, lenient)
			if err != nil || present != tc.present || !maps.Equal(got, tc.values) {
				t.Errorf(
					"lenient=%v %s %v: %v, %v, %v; want %v, %v",
					lenient,
					tc.name,
					tc.want,
					got,
					present,
					err,
					tc.values,
					tc.present,
				)
			}
		}
	}
}

// Each case is one way the two modes differ.
func TestLenientDiffersFromStrict(t *testing.T) {
	for _, tc := range []struct {
		match   map[string]string
		lenient map[string]float64
		what    string
		text    string
	}{
		{what: "a malformed line", text: "foo{a=1} 2\nfoo{a=\"x\"} 3\n", lenient: map[string]float64{`a="x"`: 3}},
		{what: "fields after the timestamp", text: "foo 1 1700000000000 extra\n", lenient: map[string]float64{"": 1}},
		{what: "a timestamp that is not one", text: "foo 1 later\n", lenient: map[string]float64{"": 1}},
	} {
		if _, _, err := sel(t, tc.text, "foo", tc.match, false); err == nil {
			t.Errorf("%s: strict parsed it", tc.what)
		}
		got, _, err := sel(t, tc.text, "foo", tc.match, true)
		if err != nil || !maps.Equal(got, tc.lenient) {
			t.Errorf("%s: lenient = %v, %v; want %v", tc.what, got, err, tc.lenient)
		}
	}

	// An undefined escape: strict drops the backslash, lenient keeps it.
	const esc = `foo{p="a\tb"} 1` + "\n"
	strict, _, _ := sel(t, esc, "foo", nil, false)
	lenient, _, _ := sel(t, esc, "foo", nil, true)
	if _, ok := strict[`p="atb"`]; !ok {
		t.Errorf("strict escape: %v", strict)
	}
	if _, ok := lenient[`p="a\\tb"`]; !ok {
		t.Errorf("lenient escape: %v", lenient)
	}

	// An empty matcher value matches an absent label only when lenient.
	const absent = "foo{a=\"1\"} 1\n"
	if got, _, _ := sel(t, absent, "foo", map[string]string{"b": ""}, false); len(got) != 0 {
		t.Errorf("strict matched an absent label: %v", got)
	}
	if got, _, _ := sel(t, absent, "foo", map[string]string{"b": ""}, true); len(got) != 1 {
		t.Errorf("lenient did not match an absent label: %v", got)
	}
}

func TestSelectNeedsAName(t *testing.T) {
	if _, _, err := sel(t, body, "", nil, true); err == nil {
		t.Fatal("an empty name was accepted")
	}
}

func TestCanonicalRoundTrips(t *testing.T) {
	labels := map[string]string{"b": "x\"y\\z\nw", "a": "1"}
	got := exposition.Canonical(labels)
	if got != `a="1",b="x\"y\\z\nw"` {
		t.Fatalf("Canonical = %s", got)
	}
	s, err := exposition.ParseSample("m{" + got + "} 1 42")
	if err != nil || !maps.Equal(s.Labels, labels) || s.Name != "m" || s.TimestampMs != 42 {
		t.Fatalf("ParseSample = %+v, %v", s, err)
	}
}

func FuzzSelect(f *testing.F) {
	f.Add(body, "reqs_total", true)
	f.Fuzz(func(_ *testing.T, text, name string, lenient bool) {
		_, _, _ = exposition.Select(
			strings.NewReader(text),
			name,
			map[string]string{"a": ""}, //nolint:errcheck // must not panic
			exposition.Options{Lenient: lenient},
		)
	})
}
