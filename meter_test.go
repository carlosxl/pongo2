package pongo2_test

import (
	"errors"
	"runtime"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/carlosxl/pongo2/v6"
)

var errStop = errors.New("meter: stop")

// recordingMeter counts what an execution charges and stops past its limits.
type recordingMeter struct {
	iterations, maxIterations int
	values, maxValueBytes     int
	output, maxOutputBytes    int
	calls                     []string
	refuse                    func(name string, topLevel bool) bool
}

func (m *recordingMeter) ChargeIteration() error {
	m.iterations++
	if m.maxIterations > 0 && m.iterations > m.maxIterations {
		return errStop
	}
	return nil
}

func (m *recordingMeter) ChargeValue(bytes int) error {
	m.values += bytes
	if m.maxValueBytes > 0 && m.values > m.maxValueBytes {
		return errStop
	}
	return nil
}

func (m *recordingMeter) ChargeOutput(bytes int) error {
	m.output += bytes
	if m.maxOutputBytes > 0 && m.output > m.maxOutputBytes {
		return errStop
	}
	return nil
}

func (m *recordingMeter) CheckCall(name string, topLevel bool) error {
	if topLevel {
		m.calls = append(m.calls, name)
	} else {
		m.calls = append(m.calls, "~"+name)
	}
	if m.refuse != nil && m.refuse(name, topLevel) {
		return errStop
	}
	return nil
}

type order struct{ Items []string }

func (o order) Count() int { return len(o.Items) }

func execMetered(t *testing.T, tpl string, ctx pongo2.Context, meter pongo2.Meter) (string, error) {
	t.Helper()
	template, err := pongo2.FromString(tpl)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	var out strings.Builder
	err = template.ExecuteWriterUnbufferedMetered(ctx, &out, meter)
	return out.String(), err
}

func TestMeterChargesIterationsAndStops(t *testing.T) {
	meter := &recordingMeter{maxIterations: 3}
	_, err := execMetered(t, `{% for i in items %}{{ i }}{% endfor %}`, pongo2.Context{"items": []int{1, 2, 3, 4, 5}}, meter)
	if err == nil || !strings.Contains(err.Error(), errStop.Error()) {
		t.Fatalf("want the meter's stop, got %v", err)
	}
	if meter.iterations != 4 {
		t.Fatalf("iterations charged: %d", meter.iterations)
	}
}

func TestMeterChargesAWidthFilterBeforeItBuildsTheValue(t *testing.T) {
	meter := &recordingMeter{maxValueBytes: 1000}
	_, err := execMetered(t, `{{ "x"|center:100000000 }}`, nil, meter)
	if err == nil || !strings.Contains(err.Error(), errStop.Error()) {
		t.Fatalf("want the meter's stop, got %v", err)
	}
	if meter.values != 100000000 {
		t.Fatalf("charged %d before building", meter.values)
	}
}

func TestMeterChargesPlusAndOutput(t *testing.T) {
	meter := &recordingMeter{}
	out, err := execMetered(t, `{{ a + b }}`, pongo2.Context{"a": "abc", "b": "de"}, meter)
	if err != nil || out != "abcde" {
		t.Fatalf("got %q, %v", out, err)
	}
	if meter.values < 5 || meter.output != 5 {
		t.Fatalf("values %d output %d", meter.values, meter.output)
	}
}

func TestMeterStopsOutput(t *testing.T) {
	meter := &recordingMeter{maxOutputBytes: 10}
	_, err := execMetered(t, `{% for i in items %}0123456789{% endfor %}`, pongo2.Context{"items": []int{1, 2}}, meter)
	if err == nil {
		t.Fatal("want the meter's stop")
	}
}

func TestMeterTellsTopLevelCallsFromTheRest(t *testing.T) {
	meter := &recordingMeter{}
	ctx := pongo2.Context{
		"top":   func(s string) string { return s },
		"order": order{Items: []string{"a", "b"}},
	}
	_, err := execMetered(t, `{{ top("x") }}{{ order.Count() }}{{ order.Count }}{{ missing(1) }}`, ctx, meter)
	if err != nil {
		t.Fatalf("unexpected: %v", err)
	}
	want := []string{"top", "~Count", "~Count", "missing"}
	if strings.Join(meter.calls, ",") != strings.Join(want, ",") {
		t.Fatalf("calls %v, want %v", meter.calls, want)
	}
}

func TestMeterRefusesACall(t *testing.T) {
	meter := &recordingMeter{refuse: func(_ string, topLevel bool) bool { return !topLevel }}
	_, err := execMetered(t, `{{ order.Count() }}`, pongo2.Context{"order": order{}}, meter)
	if err == nil || !strings.Contains(err.Error(), errStop.Error()) {
		t.Fatalf("want the meter's refusal, got %v", err)
	}
}

func TestNoMeterIsTodaysExecution(t *testing.T) {
	template := pongo2.Must(pongo2.FromString(`{% for i in items %}{{ i }}{% endfor %}{{ "x"|center:5 }}`))
	var out strings.Builder
	if err := template.ExecuteWriterUnbufferedMetered(pongo2.Context{"items": []int{1, 2}}, &out, nil); err != nil {
		t.Fatal(err)
	}
	if out.String() != "12  x  " {
		t.Fatalf("got %q", out.String())
	}
}

func TestMeterSeesAFunctionAssignedThroughWithAsNotADirectCall(t *testing.T) {
	meter := &recordingMeter{refuse: func(_ string, topLevel bool) bool { return !topLevel }}
	_, err := execMetered(t, `{% with f=top %}{{ f }}{% endwith %}`, pongo2.Context{"top": func() string { return "x" }}, meter)
	if err == nil || !strings.Contains(err.Error(), errStop.Error()) {
		t.Fatalf("want the meter's refusal, got %v", err)
	}
	if strings.Join(meter.calls, ",") != "~top" {
		t.Fatalf("calls %v", meter.calls)
	}
}

func TestMeterRefusesACallOfAValueBeforeResolvingIt(t *testing.T) {
	for _, tpl := range []string{`{{ data.items.append(1) }}`, `{% with f=data.name %}{{ f(1) }}{% endwith %}`} {
		meter := &recordingMeter{refuse: func(_ string, topLevel bool) bool { return !topLevel }}
		_, err := execMetered(t, tpl, pongo2.Context{"data": map[string]any{"items": []any{1}, "name": "x"}}, meter)
		if err == nil || !strings.Contains(err.Error(), errStop.Error()) {
			t.Fatalf("%s: want the meter's refusal, got %v", tpl, err)
		}
	}
}

// A block that renders its body into its own buffer (spaceless, filter,
// ifchanged) is metered as it renders: the loop inside stops at the output
// limit instead of filling the buffer until the block ends.
func TestMeterStopsOutputInsideABufferingBlock(t *testing.T) {
	for name, tpl := range map[string]string{
		"spaceless": `{% spaceless %}{% for i in items %}0123456789{% endfor %}{% endspaceless %}`,
		"filter":    `{% filter lower %}{% for i in items %}0123456789{% endfor %}{% endfilter %}`,
		"ifchanged": `{% for j in once %}{% ifchanged %}{% for i in items %}0123456789{% endfor %}{% endifchanged %}{% endfor %}`,
	} {
		t.Run(name, func(t *testing.T) {
			meter := &recordingMeter{maxOutputBytes: 100}
			items := make([]int, 10000)
			_, err := execMetered(t, tpl, pongo2.Context{"items": items, "once": []int{1}}, meter)
			if err == nil {
				t.Fatal("want the meter's stop")
			}
			if meter.iterations > 20 {
				t.Fatalf("the loop ran %d iterations past a 100-byte output limit; it must stop as it crosses it", meter.iterations)
			}
		})
	}
}

func TestMeterIterationRefusalIsReportedAtTheLoopsLine(t *testing.T) {
	meter := &recordingMeter{maxIterations: 3}
	_, err := execMetered(t, "<p>a</p>\n<p>b</p>\n{% for i in items %}{% for j in items %}.{% endfor %}{% endfor %}",
		pongo2.Context{"items": []int{1, 2, 3}}, meter)
	var perr *pongo2.Error
	if !errors.As(err, &perr) {
		t.Fatalf("want a pongo2 error, got %v", err)
	}
	if perr.Line != 3 {
		t.Fatalf("line: want 3, got %d", perr.Line)
	}
	if !errors.Is(perr.OrigError, errStop) {
		t.Fatalf("want the meter's stop as the cause, got %v", perr.OrigError)
	}
}

// allocatedBy is the number of bytes f allocates on the heap.
func allocatedBy(f func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// A filter whose result can grow far past its input (join repeats its
// separator once per item; stringformat pads every verb to its width) is
// charged before it builds the result, so the meter refuses it before the
// bytes exist.
func TestMeterChargesAGrowingFilterBeforeItBuildsTheValue(t *testing.T) {
	for name, tc := range map[string]struct {
		tpl    string
		charge int
	}{
		// 5,000 runes joined by a 5,000-byte separator: 5,000 + 4,999 × 5,000
		// bytes, after the 5,000 bytes ljust charged.
		"join": {`{% with s="x"|ljust:5000 %}{{ s|join:s }}{% endwith %}`, 5000 + 25000000},
		// Ten verbs, each naming the one argument again and padding it to a
		// width of 1,000,000.
		"stringformat": {`{{ 1|stringformat:"` + strings.Repeat("%1000000[1]d", 10) + `" }}`, 10 * (1 + 1000000)},
	} {
		t.Run(name, func(t *testing.T) {
			meter := &recordingMeter{maxValueBytes: 20000}
			var err error
			allocated := allocatedBy(func() {
				_, err = execMetered(t, tc.tpl, nil, meter)
			})
			if err == nil || !strings.Contains(err.Error(), errStop.Error()) {
				t.Fatalf("want the meter's stop, got %v", err)
			}
			if meter.values != tc.charge {
				t.Fatalf("charged %d, want %d", meter.values, tc.charge)
			}
			if allocated > 4<<20 {
				t.Fatalf("allocated %d bytes before the meter refused the value", allocated)
			}
		})
	}
}

func TestMeterChargesAGrowingFilterAboutWhatItBuilds(t *testing.T) {
	for tpl, want := range map[string]string{
		`{{ items|join:"--" }}`:        "ab--c",
		`{{ "héllo"|join:"," }}`:       "h,é,l,l,o",
		`{{ 5|stringformat:"%03d!" }}`: "005!",
	} {
		meter := &recordingMeter{}
		out, err := execMetered(t, tpl, pongo2.Context{"items": []string{"ab", "c"}}, meter)
		if err != nil || out != want {
			t.Fatalf("%s: got %q, %v", tpl, out, err)
		}
		if meter.values < len(want) || meter.values > 2*len(want) {
			t.Fatalf("%s: charged %d for %d bytes", tpl, meter.values, len(want))
		}
	}
}

// A macro's body and a block's super render into their own buffer before
// the result is printed; under a meter that buffer is charged as output as
// it fills, so a loop inside stops at the output limit.
func TestMeterStopsOutputInsideAMacroOrBlockSuper(t *testing.T) {
	set := pongo2.NewSet("meter", pongo2.NewFSLoader(fstest.MapFS{
		"base.html":  {Data: []byte(`{% block b %}{% for i in items %}0123456789{% endfor %}{% endblock %}`)},
		"child.html": {Data: []byte(`{% extends "base.html" %}{% block b %}{{ block.Super }}{% endblock %}`)},
		"macro.html": {Data: []byte(`{% macro m() %}{% for i in items %}0123456789{% endfor %}{% endmacro %}{{ m() }}`)},
	}))
	for _, name := range []string{"macro.html", "child.html"} {
		t.Run(name, func(t *testing.T) {
			template, err := set.FromFile(name)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			meter := &recordingMeter{maxOutputBytes: 1000}
			// Unmetered, the body would build 10,000,000 bytes.
			items := make([]int, 1000000)
			var out strings.Builder
			err = template.ExecuteWriterUnbufferedMetered(pongo2.Context{"items": items}, &out, meter)
			if err == nil || !strings.Contains(err.Error(), errStop.Error()) {
				t.Fatalf("want the meter's stop, got %v", err)
			}
			if meter.iterations > 200 {
				t.Fatalf("the loop ran %d iterations past a 1000-byte output limit; it must stop as it crosses it", meter.iterations)
			}
		})
	}
}

// The templates extends and import name run in the execution's own context,
// so their loops are charged like the rest (the Meter godoc states it; include
// and ssi are the ones outside the meter).
func TestMeterCoversTheTemplatesExtendsAndImportName(t *testing.T) {
	loop := `{% for i in items %}.{% endfor %}`
	set := pongo2.NewSet("meter", pongo2.NewFSLoader(fstest.MapFS{
		"base.html":    {Data: []byte(`{% block b %}{% endblock %}` + loop)},
		"extends.html": {Data: []byte(`{% extends "base.html" %}{% block b %}{% endblock %}`)},
		"lib.html":     {Data: []byte(`{% macro m() export %}` + loop + `{% endmacro %}`)},
		"imports.html": {Data: []byte(`{% import "lib.html" m %}{{ m() }}`)},
	}))
	for _, name := range []string{"extends.html", "imports.html"} {
		t.Run(name, func(t *testing.T) {
			template, err := set.FromFile(name)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			meter := &recordingMeter{maxIterations: 2}
			var out strings.Builder
			err = template.ExecuteWriterUnbufferedMetered(pongo2.Context{"items": make([]int, 1000)}, &out, meter)
			if err == nil || !strings.Contains(err.Error(), errStop.Error()) {
				t.Fatalf("want the meter's stop, got %v", err)
			}
			if meter.iterations != 3 {
				t.Fatalf("iterations charged: %d", meter.iterations)
			}
		})
	}
}

// A refusal on the variable path (a call the meter refuses, or the value a
// call returned) stays the meter's own error, so the caller can tell a
// budget it set from any other failure.
func TestMeterRefusalOnTheVariablePathIsTheMetersError(t *testing.T) {
	ctx := pongo2.Context{
		"top":  func() string { return "x" },
		"echo": func(s string) string { return s },
		"big":  func() string { return strings.Repeat("x", 10000) },
	}
	for name, tc := range map[string]struct {
		tpl   string
		meter *recordingMeter
		msg   string
	}{
		"CheckCall": {
			`{{ top() }}`,
			&recordingMeter{refuse: func(string, bool) bool { return true }},
			"[Error (where: execution) in <string> | Line 1 Col 4 near 'top'] meter: stop",
		},
		"ChargeValue": {
			`{{ big() }}`,
			&recordingMeter{maxValueBytes: 100},
			"[Error (where: execution) in <string> | Line 1 Col 4 near 'big'] meter: stop",
		},
		"in an argument": {
			`{{ echo(big()) }}`,
			&recordingMeter{maxValueBytes: 100},
			"[Error (where: execution) in <string> | Line 1 Col 4 near 'echo'] [Error (where: execution) in <string> | Line 1 Col 9 near 'big'] meter: stop",
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := execMetered(t, tc.tpl, ctx, tc.meter)
			if !errors.Is(err, errStop) {
				t.Fatalf("want an error that is the meter's stop, got %v", err)
			}
			var perr *pongo2.Error
			if !errors.As(err, &perr) || !errors.Is(perr.OrigError, errStop) {
				t.Fatalf("want the meter's stop as the OrigError, got %v", err)
			}
			if err.Error() != tc.msg {
				t.Fatalf("message:\n got %s\nwant %s", err.Error(), tc.msg)
			}
		})
	}
}

// EstimateSize sizes a pongo2.Value however the caller's data holds it: by
// value in a map (not addressable), or through an interface holding a
// pointer to it.
func TestEstimateSizeOfAValueTheDataHolds(t *testing.T) {
	for name, tc := range map[string]struct {
		data any
		want int
	}{
		"in a map":                     {map[string]pongo2.Value{"a": *pongo2.AsValue("xyz")}, 1 + 3},
		"in a slice":                   {[]pongo2.Value{*pongo2.AsValue("xyz")}, 3},
		"pointed to from an interface": {[]any{pongo2.AsValue("abcd")}, 4},
		"pointed to":                   {[]*pongo2.Value{pongo2.AsValue("abcd")}, 4},
	} {
		t.Run(name, func(t *testing.T) {
			if got := pongo2.EstimateSize(pongo2.AsValue(tc.data)); got != tc.want {
				t.Fatalf("EstimateSize = %d, want %d", got, tc.want)
			}
		})
	}
}

// A metered execution sizes the same data without panicking.
func TestMeterSizesAValueTheContextHoldsInAMap(t *testing.T) {
	meter := &recordingMeter{}
	ctx := pongo2.Context{"fields": func() map[string]pongo2.Value { return map[string]pongo2.Value{"a": *pongo2.AsValue("xyz")} }}
	out, err := execMetered(t, `{% if fields() %}ok{% endif %}`, ctx, meter)
	if err != nil || out != "ok" {
		t.Fatalf("got %q, %v", out, err)
	}
	if meter.values != 4 {
		t.Fatalf("charged %d, want 4", meter.values)
	}
}

// The filter tag applies its filters to its body as the filter expression
// does, so they are charged the same way: a growing one before it builds.
func TestMeterChargesTheFilterTagsFilters(t *testing.T) {
	meter := &recordingMeter{maxValueBytes: 20000}
	var err error
	allocated := allocatedBy(func() {
		_, err = execMetered(t, `{% with s="x"|ljust:5000 %}{% filter join:s %}{{ s }}{% endfilter %}{% endwith %}`, nil, meter)
	})
	if err == nil || !errors.Is(err, errStop) {
		t.Fatalf("want the meter's stop, got %v", err)
	}
	if allocated > 4<<20 {
		t.Fatalf("allocated %d bytes before the meter refused the value", allocated)
	}

	meter = &recordingMeter{}
	out, err := execMetered(t, `{% filter upper %}abc{% endfilter %}`, nil, meter)
	if err != nil || out != "ABC" {
		t.Fatalf("got %q, %v", out, err)
	}
	if meter.values != 3 {
		t.Fatalf("charged %d, want 3", meter.values)
	}
}
