package main

import (
	"bytes"
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ykakade/tollgate/internal/fakeprovider"
)

func TestParseMix(t *testing.T) {
	kinds, err := parseMix("stream-small:4, large:1")
	if err != nil {
		t.Fatal(err)
	}
	if len(kinds) != 2 || kinds[0].name != "stream-small" || !kinds[0].stream || kinds[0].weight != 4 || kinds[1].stream {
		t.Errorf("parseMix() = %+v", kinds)
	}
	for _, bad := range []string{"", "small", "small:0", "huge:1", "small:1,small:2", "small:x"} {
		if _, err := parseMix(bad); err == nil {
			t.Errorf("parseMix(%q) has no error", bad)
		}
	}
}

func TestRequestKinds(t *testing.T) {
	kinds, err := requestKinds(runConfig{api: "anthropic", model: "m", mix: "small:1,stream-large:1", bodyBytes: 5000})
	if err != nil {
		t.Fatal(err)
	}
	if len(kinds[0].body) > 1000 || len(kinds[1].body) < 5000 {
		t.Errorf("body sizes %d and %d, want a small body and a large one", len(kinds[0].body), len(kinds[1].body))
	}
	if !bytes.Contains(kinds[1].body, []byte(`"stream":true`)) || bytes.Contains(kinds[0].body, []byte(`"stream":true`)) {
		t.Errorf("the stream field is wrong: %.80s / %.80s", kinds[0].body, kinds[1].body)
	}
}

func TestPickerIsFixed(t *testing.T) {
	kinds, err := parseMix("small:3,large:1")
	if err != nil {
		t.Fatal(err)
	}
	a, b := newPicker(kinds, 7), newPicker(kinds, 7)
	counts := map[string]int{}
	for range 4000 {
		x, y := a.next(), b.next()
		if x.name != y.name {
			t.Fatal("two pickers with the same seed chose different kinds")
		}
		counts[x.name]++
	}
	if counts["small"] < 2800 || counts["small"] > 3200 {
		t.Errorf("small was chosen %d times of 4000, want about 3000", counts["small"])
	}
}

func TestHeaderList(t *testing.T) {
	var l headerList
	if err := l.Set("x-portkey-provider: anthropic"); err != nil {
		t.Fatal(err)
	}
	if err := l.Set("no-colon"); err == nil {
		t.Error("Set() of a header with no colon has no error")
	}
	if len(l) != 1 || l[0] != (header{"x-portkey-provider", "anthropic"}) || l.String() != "x-portkey-provider: anthropic" {
		t.Errorf("headerList = %+v", l)
	}
}

func TestNiceStep(t *testing.T) {
	for _, tc := range []struct{ in, want float64 }{{0, 0.1}, {-1, 0.1}, {0.07, 0.1}, {0.11, 0.2}, {0.3, 0.5}, {3, 5}, {12, 20}, {0.5, 0.5}} {
		if got := niceStep(tc.in); got != tc.want {
			t.Errorf("niceStep(%v) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

// TestRateRunTTFT runs a mix at a fixed rate against a slow fake
// provider, and checks the time to first token of the streamed requests.
func TestRateRunTTFT(t *testing.T) {
	const first, interval = 40 * time.Millisecond, 5 * time.Millisecond
	srv := httptest.NewServer(fakeprovider.New(fakeprovider.Config{FirstTokenDelay: first, TokenInterval: interval}).Handler())
	defer srv.Close()
	for _, api := range []string{"anthropic", "openai"} {
		res, err := run(context.Background(), runConfig{
			target: "direct", scenario: "mix", url: srv.URL, api: api, model: "m",
			mix: "stream-small:1,small:1", rate: 100, concurrency: 32,
			warmup: 50 * time.Millisecond, duration: 400 * time.Millisecond, timeout: 5 * time.Second,
		})
		if err != nil {
			t.Fatal(err)
		}
		if res.Errors != 0 || res.Requests < 30 || res.Requests > 42 {
			t.Fatalf("%s: %d requests, %d errors (%s), want about 40 and no errors", api, res.Requests, res.Errors, res.FirstError)
		}
		if res.Streamed == 0 || res.Streamed == res.Requests {
			t.Errorf("%s: %d of %d requests streamed, want about half", api, res.Streamed, res.Requests)
		}
		// The first token event comes after the first delay, and before the
		// second token.
		if ms := res.TTFT.P50; ms < 40 || ms > 40+5+20 {
			t.Errorf("%s: TTFT p50 %.1f ms, want about 40 ms", api, ms)
		}
		if res.Latency.P50 < res.TTFT.P50 {
			t.Errorf("%s: latency p50 %.1f ms is less than TTFT p50 %.1f ms", api, res.Latency.P50, res.TTFT.P50)
		}
	}
}

func TestRateRunSaturated(t *testing.T) {
	srv := httptest.NewServer(fakeprovider.New(fakeprovider.Config{FirstTokenDelay: 200 * time.Millisecond}).Handler())
	defer srv.Close()
	res, err := run(context.Background(), runConfig{
		target: "direct", scenario: "full", url: srv.URL, api: "anthropic", model: "m",
		rate: 200, concurrency: 1, duration: 300 * time.Millisecond, timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Errors == 0 || res.FirstError != errSaturated.Error() || res.ErrorRate <= 0.5 {
		t.Errorf("run() = %d errors, rate %.2f, first error %q, want saturation errors", res.Errors, res.ErrorRate, res.FirstError)
	}
}

// TestOverheadReportAndChart runs the same mix direct and through a second
// fake provider address, then checks the report and the chart.
func TestOverheadReportAndChart(t *testing.T) {
	srv := httptest.NewServer(fakeprovider.New(fakeprovider.Config{FirstTokenDelay: 10 * time.Millisecond}).Handler())
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "results.jsonl")
	for _, sc := range []struct {
		name string
		c    int
		rate float64
	}{{"mix-c4", 4, 0}, {"mix-r50", 16, 50}} {
		for _, target := range []string{"direct", "tollgate"} {
			res, err := run(context.Background(), runConfig{
				target: target, scenario: sc.name, url: srv.URL, api: "anthropic", model: "m",
				mix: "stream-small:1,large:1", bodyBytes: 2000, concurrency: sc.c, rate: sc.rate,
				upstream: "fake provider, first token after 10ms", warmup: 20 * time.Millisecond,
				duration: 200 * time.Millisecond, timeout: 5 * time.Second,
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := appendJSON(out, res); err != nil {
				t.Fatal(err)
			}
		}
	}
	var buf bytes.Buffer
	if err := reportCmd([]string{"-in", out}, &buf, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"### Added by the gateway", "| mix-c4 | tollgate |", "### mix-r50", "50 requests each second on a fixed schedule", "TTFT p99 ms", "Upstream: fake provider"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("the report does not contain %q:\n%s", want, buf.String())
		}
	}

	svgPath := filepath.Join(t.TempDir(), "bench.svg")
	if err := chartCmd([]string{"-in", out, "-out", svgPath, "-source", "results.jsonl"}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	svg, err := os.ReadFile(svgPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"<svg ", "Tollgate added at most", "mix-c4", "50 req/s offered", "prefers-color-scheme: dark", "Source: results.jsonl"} {
		if !bytes.Contains(svg, []byte(want)) {
			t.Errorf("the chart does not contain %q", want)
		}
	}
	if _, err := overheadSVG(nil, "", "x"); err == nil {
		t.Error("overheadSVG() with no runs has no error")
	}
}

// TestCommittedChart checks that docs/assets/bench.svg shows the committed
// results in testdata/bench. Run make bench to write both again.
func TestCommittedChart(t *testing.T) {
	const results, chart = "../../testdata/bench/results.jsonl", "../../docs/assets/bench.svg"
	b, err := os.ReadFile(results)
	if errors.Is(err, os.ErrNotExist) {
		t.Skip("no committed results")
	}
	if err != nil {
		t.Fatal(err)
	}
	runs, _, err := parseResults(b)
	if err != nil {
		t.Fatal(err)
	}
	want, err := overheadSVG(runs, "tollgate", "testdata/bench/results.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(chart)
	if err != nil || !bytes.Equal(got, want) {
		t.Errorf("docs/assets/bench.svg does not show testdata/bench/results.jsonl. Run make bench.")
	}
}
