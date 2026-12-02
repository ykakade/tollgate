package main

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/ykakade/tollgate/internal/fakeprovider"
)

func TestSummarize(t *testing.T) {
	var d []time.Duration
	for i := 100; i >= 1; i-- {
		d = append(d, time.Duration(i)*time.Millisecond)
	}
	s := summarize(d)
	want := Stats{Mean: 50.5, P50: 50, P90: 90, P95: 95, P99: 99, P999: 100, Max: 100}
	if s != want {
		t.Errorf("summarize() = %+v, want %+v", s, want)
	}
	if got := summarize(nil); got != (Stats{}) {
		t.Errorf("summarize(nil) = %+v, want zero", got)
	}
}

func TestParseStat(t *testing.T) {
	// The command name has a space and a ')' to check the parser.
	line := "4242 (my (proc) x) S 17 4242 4242 0 -1 4194560 100 0 0 0 250 75 0 0 20 0 4 0 1 2 3\n"
	ppid, ticks, err := parseStat([]byte(line))
	if err != nil {
		t.Fatal(err)
	}
	if ppid != 17 || ticks != 325 {
		t.Errorf("parseStat() = %d, %d, want 17, 325", ppid, ticks)
	}
	if _, _, err := parseStat([]byte("1 (x) S")); err == nil {
		t.Error("parseStat() of a short line has no error")
	}
}

func statLine(pid, ppid int, ticks string) string {
	return strings.Join([]string{strconv.Itoa(pid), "(p)", "S", strconv.Itoa(ppid), "0 0 0 -1 0 0 0 0 0", ticks, "0 0 20 0 1 0 1 2 3"}, " ")
}

func TestTakeSnapshot(t *testing.T) {
	fsys := fstest.MapFS{
		"1/stat":         {Data: []byte(statLine(1, 0, "10 5"))},
		"1/status":       {Data: []byte("Name:\tp\nVmRSS:\t    1024 kB\n")},
		"1/smaps_rollup": {Data: []byte("Rss: 1024 kB\nPss:   512 kB\n")},
		"2/stat":         {Data: []byte(statLine(2, 1, "20 5"))},
		"2/status":       {Data: []byte("VmRSS:\t2048 kB\n")},
		"3/stat":         {Data: []byte(statLine(3, 2, "1 1"))},
		"3/status":       {Data: []byte("VmRSS:\t1 kB\n")},
		"4/stat":         {Data: []byte(statLine(4, 9, "99 99"))},
		"4/status":       {Data: []byte("VmRSS:\t999 kB\n")},
		"self":           {Data: []byte("not a process")},
	}
	s, err := takeSnapshot(fsys, 1)
	if err != nil {
		t.Fatal(err)
	}
	want := snapshot{procs: 3, rssKiB: 3073, pssKiB: 512, cpuTicks: 42}
	if s != want {
		t.Errorf("takeSnapshot() = %+v, want %+v", s, want)
	}
	if _, err := takeSnapshot(fsys, 7); err == nil {
		t.Error("takeSnapshot() of a missing process has no error")
	}
}

func TestRequestBody(t *testing.T) {
	for _, api := range []string{"anthropic", "openai"} {
		b, err := requestBody(api, "m", true, 1000)
		if err != nil {
			t.Fatal(err)
		}
		var v map[string]any
		if err := json.Unmarshal(b, &v); err != nil {
			t.Fatalf("%s body is not JSON: %v", api, err)
		}
		if v["stream"] != true || v["model"] != "m" {
			t.Errorf("%s body = %s", api, b)
		}
		if len(b) < 1000 || len(b) > 1300 {
			t.Errorf("%s body has %d bytes, want about 1000 plus the fields", api, len(b))
		}
	}
}

// TestRunAndReport runs loadgen against the fake provider in each API
// format, with and without streaming, then renders the report.
func TestRunAndReport(t *testing.T) {
	srv := httptest.NewServer(fakeprovider.New(fakeprovider.Config{}).Handler())
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "results.jsonl")
	pid := os.Getpid()
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		pid = 0
	}
	cases := []struct {
		api    string
		stream bool
		c      int
	}{{"anthropic", false, 1}, {"anthropic", true, 1}, {"openai", false, 4}, {"openai", true, 4}}
	for _, tc := range cases {
		for _, target := range []string{"direct", "proxy"} {
			cfg := runConfig{
				target: target, scenario: tc.api + map[bool]string{true: "-stream", false: ""}[tc.stream],
				url: srv.URL, api: tc.api, model: "m", key: "k", stream: tc.stream,
				concurrency: tc.c, warmup: 50 * time.Millisecond, duration: 300 * time.Millisecond,
				timeout: 5 * time.Second, pid: pid, out: out,
			}
			res, err := run(context.Background(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			if res.Requests == 0 || res.Errors != 0 {
				t.Fatalf("%s %s: %d requests, %d errors, first error %q", target, cfg.scenario, res.Requests, res.Errors, res.FirstError)
			}
			if pid != 0 && res.Process == nil {
				t.Errorf("%s %s: no process load", target, cfg.scenario)
			}
			if err := appendJSON(out, res); err != nil {
				t.Fatal(err)
			}
		}
	}
	if pid != 0 {
		if err := memCmd([]string{"-target", "proxy", "-pid", strconv.Itoa(pid), "-out", out}, &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
	}

	var buf bytes.Buffer
	if err := reportCmd([]string{"-in", out}, &buf, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	report := buf.String()
	wants := []string{"### anthropic\n", "### openai-stream\n", "TTFB p50 ms", "% of direct", "| proxy |"}
	// The idle memory step needs /proc, so the report has its section
	// only when the step ran.
	if pid != 0 {
		wants = append(wants, "### Idle memory")
	} else if strings.Contains(report, "### Idle memory") {
		t.Errorf("the report has an idle memory section without an idle memory step:\n%s", report)
	}
	for _, want := range wants {
		if !strings.Contains(report, want) {
			t.Errorf("the report does not contain %q:\n%s", want, report)
		}
	}
}

func TestRunErrors(t *testing.T) {
	srv := httptest.NewServer(fakeprovider.New(fakeprovider.Config{Scenario: "status:529"}).Handler())
	defer srv.Close()
	res, err := run(context.Background(), runConfig{
		target: "direct", scenario: "fail", url: srv.URL, api: "anthropic", model: "m",
		concurrency: 1, duration: 100 * time.Millisecond, timeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Requests != 0 || res.Errors == 0 || !strings.Contains(res.FirstError, "status 529") {
		t.Errorf("run() = %d requests, %d errors, first error %q, want only 529 errors", res.Requests, res.Errors, res.FirstError)
	}
}

func TestDispatch(t *testing.T) {
	var out, errb bytes.Buffer
	if err := dispatch(context.Background(), []string{"nope"}, &out, &errb); err == nil {
		t.Error("dispatch() of an unknown command has no error")
	}
	if err := dispatch(context.Background(), []string{"run", "-api", "x", "-target", "a", "-scenario", "b", "-url", "u", "-model", "m"}, &out, &errb); err == nil {
		t.Error("dispatch() of a bad -api flag has no error")
	}
}
