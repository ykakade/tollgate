package main

import (
	"bufio"
	"bytes"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
)

// baseline is the target name of the runs without a proxy. The report
// subtracts its latency to get the added latency of each proxy.
const baseline = "direct"

func reportCmd(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("loadgen report", flag.ContinueOnError)
	fs.SetOutput(stderr)
	in := fs.String("in", "", "The result file of the runs.")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *in == "" {
		return errors.New("the -in flag is necessary")
	}
	b, err := os.ReadFile(*in)
	if err != nil {
		return fmt.Errorf("read results: %w", err)
	}
	runs, idle, err := parseResults(b)
	if err != nil {
		return err
	}
	return writeReport(stdout, runs, idle)
}

func parseResults(b []byte) ([]Result, []IdleMem, error) {
	var runs []Result
	var idle []IdleMem
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for n := 1; sc.Scan(); n++ {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var kind struct {
			Kind string `json:"kind"`
		}
		if err := json.Unmarshal(line, &kind); err != nil {
			return nil, nil, fmt.Errorf("line %d: %w", n, err)
		}
		switch kind.Kind {
		case "run":
			var r Result
			if err := json.Unmarshal(line, &r); err != nil {
				return nil, nil, fmt.Errorf("line %d: %w", n, err)
			}
			runs = append(runs, r)
		case "idle":
			var m IdleMem
			if err := json.Unmarshal(line, &m); err != nil {
				return nil, nil, fmt.Errorf("line %d: %w", n, err)
			}
			idle = append(idle, m)
		default:
			return nil, nil, fmt.Errorf("line %d: unknown kind %q", n, kind.Kind)
		}
	}
	return runs, idle, sc.Err()
}

func writeReport(w io.Writer, runs []Result, idle []IdleMem) error {
	var scenarios []string
	for _, r := range runs {
		if !slices.Contains(scenarios, r.Scenario) {
			scenarios = append(scenarios, r.Scenario)
		}
	}
	var sb strings.Builder
	addedTable(&sb, runs, scenarios)
	for _, sc := range scenarios {
		var rows []Result
		var base *Result
		for i := range runs {
			if runs[i].Scenario != sc {
				continue
			}
			rows = append(rows, runs[i])
			if runs[i].Target == baseline {
				base = &runs[i]
			}
		}
		r0 := rows[0]
		if isOverhead(r0) {
			fmt.Fprintf(&sb, "### %s\n\n%s API, mix %s, %s, %d-byte large request body, %.0f s measured.",
				sc, r0.API, r0.Mix, loadText(r0), r0.BodyBytes, r0.Seconds)
			if r0.Upstream != "" {
				fmt.Fprintf(&sb, " Upstream: %s.", r0.Upstream)
			}
			sb.WriteString("\n\n")
			overheadTable(&sb, rows)
			sb.WriteString("\n")
			continue
		}
		mode := "not streamed"
		if r0.Stream {
			mode = "streamed"
		}
		fmt.Fprintf(&sb, "### %s\n\n%s API, %s, %d in flight, %d-byte request body, %.0f s measured.\n\n",
			sc, r0.API, mode, r0.Concurrency, r0.BodyBytes, r0.Seconds)
		if r0.Concurrency == 1 {
			latencyTable(&sb, rows, base)
		} else {
			throughputTable(&sb, rows, base)
		}
		sb.WriteString("\n")
	}
	if len(idle) > 0 {
		sb.WriteString("### Idle memory\n\nMemory after start and a few test requests, before the first scenario.\n\n")
		sb.WriteString("| Target | Processes | RSS MiB | PSS MiB |\n| --- | ---: | ---: | ---: |\n")
		for _, m := range idle {
			fmt.Fprintf(&sb, "| %s | %d | %.1f | %.1f |\n", m.Target, m.Processes, m.RSSMiB, m.PSSMiB)
		}
	}
	_, err := io.WriteString(w, sb.String())
	return err
}

func latencyTable(sb *strings.Builder, rows []Result, base *Result) {
	stream := rows[0].Stream
	sb.WriteString("| Target | Requests | p50 ms | p95 ms | p99 ms | p99.9 ms | Added p50 ms | Added p99 ms |")
	sep := "| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |"
	if stream {
		sb.WriteString(" TTFB p50 ms |")
		sep += " ---: |"
	}
	sb.WriteString(" CPU µs/req | Errors |\n" + sep + " ---: | ---: |\n")
	for _, r := range rows {
		fmt.Fprintf(sb, "| %s | %d | %.3f | %.3f | %.3f | %.3f | %s | %s |", r.Target, r.Requests,
			r.Latency.P50, r.Latency.P95, r.Latency.P99, r.Latency.P999,
			added(r, base, func(s Stats) float64 { return s.P50 }),
			added(r, base, func(s Stats) float64 { return s.P99 }))
		if stream {
			fmt.Fprintf(sb, " %.3f |", r.TTFB.P50)
		}
		fmt.Fprintf(sb, " %s | %d |\n", cpuPerReq(r), r.Errors)
	}
}

func throughputTable(sb *strings.Builder, rows []Result, base *Result) {
	sb.WriteString("| Target | req/s | % of direct | p50 ms | p99 ms | CPU cores | CPU µs/req | Peak RSS MiB | Peak PSS MiB | Errors |\n")
	sb.WriteString("| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |\n")
	for _, r := range rows {
		pct := "-"
		if base != nil && r.Target != baseline && base.RPS > 0 {
			pct = fmt.Sprintf("%.1f%%", 100*r.RPS/base.RPS)
		}
		cores, rss, pss := "-", "-", "-"
		if p := r.Process; p != nil {
			cores = fmt.Sprintf("%.2f", p.CPUCores)
			rss = fmt.Sprintf("%.1f", p.PeakRSSMiB)
			pss = fmt.Sprintf("%.1f", p.PeakPSSMiB)
		}
		fmt.Fprintf(sb, "| %s | %.0f | %s | %.3f | %.3f | %s | %s | %s | %s | %d |\n", r.Target, r.RPS, pct,
			r.Latency.P50, r.Latency.P99, cores, cpuPerReq(r), rss, pss, r.Errors)
	}
}

// added returns the latency of r minus the latency of base, or "-".
func added(r Result, base *Result, f func(Stats) float64) string {
	if base == nil || r.Target == baseline {
		return "-"
	}
	return fmt.Sprintf("%+.3f", f(r.Latency)-f(base.Latency))
}

func cpuPerReq(r Result) string {
	if r.Process == nil {
		return "-"
	}
	return fmt.Sprintf("%.0f", r.Process.CPUMicrosPerReq)
}

// isOverhead reports whether r is from the gateway overhead benchmark,
// which sends a mix of requests or a fixed rate.
func isOverhead(r Result) bool { return r.Mix != "" || r.Rate > 0 }

// loadText describes the load of r.
func loadText(r Result) string {
	if r.Rate > 0 {
		return fmt.Sprintf("%g requests each second on a fixed schedule, at most %d in flight", r.Rate, r.Concurrency)
	}
	return fmt.Sprintf("%d in flight", r.Concurrency)
}

// overheadTable shows the latency and TTFT percentiles of each target of
// one overhead scenario.
func overheadTable(sb *strings.Builder, rows []Result) {
	sb.WriteString("| Target | Requests | req/s | Error rate | p50 ms | p95 ms | p99 ms | TTFT p50 ms | TTFT p95 ms | TTFT p99 ms | CPU cores | CPU µs/req | Peak RSS MiB |\n")
	sb.WriteString("| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |\n")
	for _, r := range rows {
		cores, rss := "-", "-"
		if p := r.Process; p != nil {
			cores = fmt.Sprintf("%.2f", p.CPUCores)
			rss = fmt.Sprintf("%.1f", p.PeakRSSMiB)
		}
		fmt.Fprintf(sb, "| %s | %d | %.1f | %s | %.2f | %.2f | %.2f | %s | %s | %s | %s | %s | %s |\n",
			r.Target, r.Requests, r.RPS, percent(r.ErrorRate), r.Latency.P50, r.Latency.P95, r.Latency.P99,
			ttft(r, r.TTFT.P50), ttft(r, r.TTFT.P95), ttft(r, r.TTFT.P99), cores, cpuPerReq(r), rss)
	}
}

// addedTable shows, for each overhead scenario and each target, the
// latency and TTFT of the target minus the latency and TTFT of the direct
// run.
func addedTable(sb *strings.Builder, runs []Result, scenarios []string) {
	var lines []string
	for _, sc := range scenarios {
		base := findRun(runs, sc, baseline)
		for _, r := range runs {
			if r.Scenario != sc || r.Target == baseline || !isOverhead(r) || base == nil {
				continue
			}
			d := func(a, b float64) string { return fmt.Sprintf("%+.2f", a-b) }
			dt := func(a, b float64) string {
				if r.Streamed == 0 || base.Streamed == 0 {
					return "-"
				}
				return d(a, b)
			}
			lines = append(lines, fmt.Sprintf("| %s | %s | %s | %s | %s | %s | %s | %s | %s | %s |", sc, r.Target,
				d(r.Latency.P50, base.Latency.P50), d(r.Latency.P95, base.Latency.P95), d(r.Latency.P99, base.Latency.P99),
				dt(r.TTFT.P50, base.TTFT.P50), dt(r.TTFT.P95, base.TTFT.P95), dt(r.TTFT.P99, base.TTFT.P99),
				percent(r.ErrorRate), percent(base.ErrorRate)))
		}
	}
	if len(lines) == 0 {
		return
	}
	sb.WriteString("### Added by the gateway\n\nThe latency and the time to first token (TTFT) through the gateway, minus the same percentile of the direct run, in milliseconds.\n\n")
	sb.WriteString("| Scenario | Target | Added p50 | Added p95 | Added p99 | Added TTFT p50 | Added TTFT p95 | Added TTFT p99 | Error rate | Direct error rate |\n")
	sb.WriteString("| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |\n")
	sb.WriteString(strings.Join(lines, "\n") + "\n\n")
}

// findRun returns the run of the target in the scenario, or nil.
func findRun(runs []Result, scenario, target string) *Result {
	for i := range runs {
		if runs[i].Scenario == scenario && runs[i].Target == target {
			return &runs[i]
		}
	}
	return nil
}

func ttft(r Result, v float64) string {
	if r.Streamed == 0 {
		return "-"
	}
	return fmt.Sprintf("%.2f", v)
}

func percent(v float64) string { return fmt.Sprintf("%.2f%%", 100*v) }
