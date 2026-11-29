package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

func chartCmd(args []string, stderr io.Writer) error {
	fs := flag.NewFlagSet("loadgen chart", flag.ContinueOnError)
	fs.SetOutput(stderr)
	in := fs.String("in", "", "The result file of the runs.")
	out := fs.String("out", "", "The SVG file to write.")
	target := fs.String("target", "", "The gateway to show. The default is the first target that is not direct.")
	source := fs.String("source", "", "The source file name in the chart footer. The default is the -in value.")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *in == "" || *out == "" {
		return errors.New("the -in and -out flags are necessary")
	}
	if *source == "" {
		*source = *in
	}
	b, err := os.ReadFile(*in)
	if err != nil {
		return fmt.Errorf("read results: %w", err)
	}
	runs, _, err := parseResults(b)
	if err != nil {
		return err
	}
	svg, err := overheadSVG(runs, *target, *source)
	if err != nil {
		return err
	}
	if err := os.WriteFile(*out, svg, 0o644); err != nil { //nolint:gosec // The chart is a public document.
		return fmt.Errorf("write chart: %w", err)
	}
	return nil
}

// chartGroup is one scenario of the chart: the run of the gateway and the
// direct run.
type chartGroup struct {
	gw, base Result
}

// overheadSVG draws the time to first token that the gateway adds in each
// overhead scenario, as grouped bars: p50 over p99. It uses the style of
// docs/assets/sticky-replay.svg, with its own light and dark colors.
func overheadSVG(runs []Result, target, source string) ([]byte, error) {
	var groups []chartGroup
	for _, r := range runs {
		if r.Target == baseline || !isOverhead(r) || r.Streamed == 0 {
			continue
		}
		if target == "" {
			target = r.Target
		}
		if r.Target != target {
			continue
		}
		base := findRun(runs, r.Scenario, baseline)
		if base == nil || base.Streamed == 0 {
			continue
		}
		groups = append(groups, chartGroup{r, *base})
	}
	if len(groups) == 0 {
		return nil, errors.New("the results have no overhead scenario with streamed requests and a direct run")
	}

	const (
		width     = 720
		left      = 150 // the start of the bars
		right     = 130 // the room for the value labels
		top       = 104
		barH      = 18
		barGap    = 2
		groupGap  = 26
		axisSteps = 4
	)
	p50 := func(g chartGroup) float64 { return g.gw.TTFT.P50 - g.base.TTFT.P50 }
	p99 := func(g chartGroup) float64 { return g.gw.TTFT.P99 - g.base.TTFT.P99 }
	maxV, maxP50 := 0.0, math.Inf(-1)
	for _, g := range groups {
		maxV = math.Max(maxV, math.Max(p50(g), p99(g)))
		maxP50 = math.Max(maxP50, p50(g))
	}
	step := niceStep(maxV / axisSteps)
	scaleMax := step * axisSteps
	plotW := float64(width - left - right)
	x := func(v float64) float64 { return left + math.Max(v, 0)/scaleMax*plotW }
	groupH := 2*barH + barGap
	plotH := len(groups)*groupH + (len(groups)-1)*groupGap
	height := top + plotH + 84

	name := capitalize(target)
	title := fmt.Sprintf("%s added at most %.2f ms to the median time to first token", name, maxP50)
	var b strings.Builder
	p := func(format string, args ...any) { fmt.Fprintf(&b, format, args...); b.WriteByte('\n') }
	p(`<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="%d" viewBox="0 0 %d %d" role="img" aria-labelledby="title desc" font-family="system-ui, -apple-system, 'Segoe UI', sans-serif">`, width, height, width, height)
	p(`<title id="title">%s</title>`, esc(title))
	var desc []string
	for _, g := range groups {
		desc = append(desc, fmt.Sprintf("%s: %+.2f ms at p50 and %+.2f ms at p99, direct TTFT p50 %.1f ms", g.gw.Scenario, p50(g), p99(g), g.base.TTFT.P50))
	}
	p(`<desc id="desc">Time to first token through %s minus the time to first token direct to the fake provider. %s.</desc>`, esc(target), esc(strings.Join(desc, "; ")))
	p(`<style>
.surface{fill:#fcfcfb}.t1{fill:#0b0b0b}.t2{fill:#52514e}.t3{fill:#898781}
.grid{stroke:#e1e0d9;stroke-width:1}.base{stroke:#c3c2b7;stroke-width:1}
.on{fill:#2a78d6}.off{fill:#eb6834}
@media (prefers-color-scheme: dark){
.surface{fill:#1a1a19}.t1{fill:#f0efec}.t2{fill:#c3c2b7}
.grid{stroke:#2c2c2a}.base{stroke:#383835}
.on{fill:#3987e5}.off{fill:#d95926}}
text{font-size:12px}.title{font-size:16px;font-weight:600}.num{font-variant-numeric:tabular-nums}
</style>`)
	p(`<rect class="surface" width="%d" height="%d" rx="8"/>`, width, height)
	p(`<text class="t1 title" x="20" y="32">%s</text>`, esc(title))
	p(`<text class="t2" x="20" y="52">Time to first token through %s minus direct to the same fake provider, in ms.</text>`, esc(name))
	// Legend.
	p(`<rect class="on" x="20" y="68" width="12" height="12" rx="2"/><text class="t2" x="38" y="78">Added at p50</text>`)
	p(`<rect class="off" x="140" y="68" width="12" height="12" rx="2"/><text class="t2" x="158" y="78">Added at p99</text>`)
	// Grid and axis.
	for i := 0; i <= axisSteps; i++ {
		v := step * float64(i)
		gx := x(v)
		cls := "grid"
		if i == 0 {
			cls = "base"
		}
		p(`<line class="%s" x1="%.1f" y1="%d" x2="%.1f" y2="%d"/>`, cls, gx, top-8, gx, top+plotH+8)
		p(`<text class="t3 num" x="%.1f" y="%d" text-anchor="middle">%s</text>`, gx, top+plotH+24, strconv.FormatFloat(v, 'f', -1, 64))
	}
	bar := func(cls string, y int, v float64) {
		w := x(v) - left
		if w < 0.5 {
			return
		}
		r := math.Min(4, w)
		p(`<path class="%s" d="M%d %d H%.1f Q%.1f %d %.1f %.1f V%.1f Q%.1f %d %.1f %d H%d Z"/>`,
			cls, left, y, left+w-r, left+w, y, left+w, float64(y)+r, float64(y+barH)-r, left+w, y+barH, left+w-r, y+barH, left)
	}
	for i, g := range groups {
		y := top + i*(groupH+groupGap)
		p(`<text class="t1" x="20" y="%d">%s</text>`, y+13, esc(g.gw.Scenario))
		p(`<text class="t3" x="20" y="%d">%s</text>`, y+barH+barGap+13, esc(shortLoad(g.gw)))
		a, z := p50(g), p99(g)
		bar("on", y, a)
		bar("off", y+barH+barGap, z)
		p(`<text class="t1 num" x="%.1f" y="%d">%+.2f ms</text>`, x(a)+6, y+13, a)
		p(`<text class="t2 num" x="%.1f" y="%d">%+.2f ms</text>`, x(z)+6, y+barH+barGap+13, z)
	}
	upstream := groups[0].base.Upstream
	if upstream == "" {
		upstream = "the fake provider"
	}
	p(`<text class="t3" x="20" y="%d">%s. Direct TTFT p50 %.0f ms. One machine, loopback network.</text>`, height-28, esc(capitalize(upstream)), groups[0].base.TTFT.P50)
	p(`<text class="t3" x="20" y="%d">Source: %s, made by make bench. See docs/benchmark.md.</text>`, height-12, esc(source))
	p(`</svg>`)
	return []byte(b.String()), nil
}

// shortLoad is the load of r in a few words.
func shortLoad(r Result) string {
	if r.Rate > 0 {
		return fmt.Sprintf("%g req/s offered", r.Rate)
	}
	return fmt.Sprintf("%d in flight", r.Concurrency)
}

// niceStep returns the smallest of 1, 2 or 5 times a power of 10 that is
// at least v. It returns 0.1 for a v of 0 or less.
func niceStep(v float64) float64 {
	if v <= 0 {
		return 0.1
	}
	exp := math.Pow(10, math.Floor(math.Log10(v)))
	for _, m := range []float64{1, 2, 5, 10} {
		if s := m * exp; s >= v*(1-1e-9) {
			// Round off float noise such as 0.30000000000000004.
			r, _ := strconv.ParseFloat(strconv.FormatFloat(s, 'g', 6, 64), 64)
			return r
		}
	}
	return 10 * exp
}

func capitalize(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	return string(unicode.ToUpper(r)) + s[n:]
}

var svgEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")

func esc(s string) string { return svgEscaper.Replace(s) }
