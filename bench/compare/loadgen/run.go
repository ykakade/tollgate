package main

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// runConfig holds the flags of "loadgen run".
type runConfig struct {
	target, scenario string
	url, api, model  string
	key              string
	stream           bool
	concurrency      int
	bodyBytes        int
	mix              string
	rate             float64
	upstream         string
	headers          headerList
	warmup, duration time.Duration
	timeout          time.Duration
	pid              int
	out              string
}

// Result is one result line of "loadgen run". The report reads it.
type Result struct {
	Kind          string    `json:"kind"`
	Target        string    `json:"target"`
	Scenario      string    `json:"scenario"`
	API           string    `json:"api"`
	Stream        bool      `json:"stream"`
	Mix           string    `json:"mix,omitempty"`
	Rate          float64   `json:"rate,omitempty"`
	Concurrency   int       `json:"concurrency"`
	BodyBytes     int       `json:"body_bytes"`
	Upstream      string    `json:"upstream,omitempty"`
	Seconds       float64   `json:"seconds"`
	Requests      int       `json:"requests"`
	Errors        int       `json:"errors"`
	Saturated     int       `json:"saturated,omitempty"`
	ErrorRate     float64   `json:"error_rate"`
	FirstError    string    `json:"first_error,omitempty"`
	RPS           float64   `json:"rps"`
	Histogram25US []int     `json:"histogram_25us,omitempty"`
	SampleMS      []float64 `json:"sample_ms"`
	Latency       Stats     `json:"latency_ms"`
	TTFB          Stats     `json:"ttfb_ms"`
	Streamed      int       `json:"streamed_requests,omitempty"`
	TTFT          Stats     `json:"ttft_ms"`
	Process       *ProcLoad `json:"process,omitempty"`
	Time          time.Time `json:"time"`
}

// sample is the timing of one request. ttft is 0 if the request is not
// streamed.
type sample struct {
	ttfb, ttft, total time.Duration
	stream            bool
}

// header is one extra request header of the -header flag.
type header struct{ name, value string }

// headerList is the value of the repeatable -header flag.
type headerList []header

func (l *headerList) String() string {
	var parts []string
	for _, h := range *l {
		parts = append(parts, h.name+": "+h.value)
	}
	return strings.Join(parts, ", ")
}

func (l *headerList) Set(v string) error {
	name, value, ok := strings.Cut(v, ":")
	name = strings.TrimSpace(name)
	if !ok || name == "" {
		return fmt.Errorf("the header %q must have the form 'Name: value'", v)
	}
	*l = append(*l, header{name, strings.TrimSpace(value)})
	return nil
}

// reqKind is one kind of request in a mix.
type reqKind struct {
	name   string
	stream bool
	weight int
	body   []byte
}

// mixKinds are the request kinds of the -mix flag. A large request has the
// extra prompt text of -body-bytes.
var mixKinds = map[string]struct{ stream, large bool }{
	"small":        {false, false},
	"large":        {false, true},
	"stream-small": {true, false},
	"stream-large": {true, true},
}

// parseMix reads a -mix value such as "stream-small:4,large:1". The weight
// of a kind is its share of the requests.
func parseMix(s string) ([]reqKind, error) {
	var kinds []reqKind
	for part := range strings.SplitSeq(s, ",") {
		name, w, ok := strings.Cut(strings.TrimSpace(part), ":")
		weight, err := strconv.Atoi(w)
		k, known := mixKinds[name]
		if !ok || err != nil || weight < 1 || !known {
			return nil, fmt.Errorf("the -mix item %q must be kind:weight with a positive weight, and kind small, large, stream-small or stream-large", part)
		}
		if slices.ContainsFunc(kinds, func(r reqKind) bool { return r.name == name }) {
			return nil, fmt.Errorf("the -mix kind %q is in the list two times", name)
		}
		kinds = append(kinds, reqKind{name: name, stream: k.stream, weight: weight})
	}
	return kinds, nil
}

// requestKinds returns the kinds of request to send, with their bodies.
// Without -mix, there is one kind from -stream and -body-bytes.
func requestKinds(c runConfig) ([]reqKind, error) {
	kinds := []reqKind{{name: "single", stream: c.stream, weight: 1}}
	if c.mix != "" {
		var err error
		if kinds, err = parseMix(c.mix); err != nil {
			return nil, err
		}
	}
	for i := range kinds {
		extra := c.bodyBytes
		if c.mix != "" && !mixKinds[kinds[i].name].large {
			extra = 0
		}
		body, err := requestBody(c.api, c.model, kinds[i].stream, extra)
		if err != nil {
			return nil, err
		}
		kinds[i].body = body
	}
	return kinds, nil
}

// picker chooses the kind of each request by weight. The seed makes the
// sequence of kinds the same in each run, so the direct run and the
// gateway run send the same requests.
type picker struct {
	kinds []reqKind
	total int
	rng   *rand.Rand
}

func newPicker(kinds []reqKind, seed uint64) *picker {
	p := &picker{kinds: kinds, rng: rand.New(rand.NewPCG(seed, 0x746f6c6c67617465))} //nolint:gosec // A fixed sequence is the point.
	for _, k := range kinds {
		p.total += k.weight
	}
	return p
}

func (p *picker) next() *reqKind {
	n := p.rng.IntN(p.total)
	for i := range p.kinds {
		if n < p.kinds[i].weight {
			return &p.kinds[i]
		}
		n -= p.kinds[i].weight
	}
	return &p.kinds[len(p.kinds)-1]
}

func runCmd(ctx context.Context, args []string, stderr io.Writer) error {
	var c runConfig
	fs := flag.NewFlagSet("loadgen run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&c.target, "target", "", "Name of the system under test, for example tollgate.")
	fs.StringVar(&c.scenario, "scenario", "", "Name of the scenario, for example anthropic-c1.")
	fs.StringVar(&c.url, "url", "", "Base URL of the system under test, for example http://127.0.0.1:8080.")
	fs.StringVar(&c.api, "api", "anthropic", "API format: anthropic or openai.")
	fs.StringVar(&c.model, "model", "", "Model name in the request body.")
	fs.StringVar(&c.key, "key", "bench", "API key to send.")
	fs.BoolVar(&c.stream, "stream", false, "Ask for a streaming response.")
	fs.IntVar(&c.concurrency, "c", 1, "Number of requests in flight. With -rate, the largest number of requests in flight.")
	fs.IntVar(&c.bodyBytes, "body-bytes", 0, "Size of extra prompt text in each request body, in bytes. With -mix, only the large kinds have it.")
	fs.StringVar(&c.mix, "mix", "", "Mix of request kinds as kind:weight items, for example stream-small:4,stream-large:4,small:1,large:1. It replaces -stream.")
	fs.Float64Var(&c.rate, "rate", 0, "Send this number of requests each second, on a fixed schedule. 0 keeps -c requests in flight instead.")
	fs.Var(&c.headers, "header", "Extra request header as 'Name: value', for a gateway that reads its settings from headers. Repeat the flag for more headers.")
	fs.StringVar(&c.upstream, "upstream", "", "Description of the upstream for the result, for example its delays.")
	fs.DurationVar(&c.warmup, "warmup", 3*time.Second, "Time to send requests before the measurement starts.")
	fs.DurationVar(&c.duration, "duration", 15*time.Second, "Time of the measurement.")
	fs.DurationVar(&c.timeout, "timeout", 60*time.Second, "Time limit of one request.")
	fs.IntVar(&c.pid, "pid", 0, "PID of the proxy process. loadgen samples the memory and CPU of its process tree. 0 turns sampling off.")
	fs.StringVar(&c.out, "out", "-", "File to append the result line to. - writes to standard output.")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if c.target == "" || c.scenario == "" || c.url == "" || c.model == "" {
		return errors.New("the -target, -scenario, -url and -model flags are necessary")
	}
	if c.api != "anthropic" && c.api != "openai" {
		return fmt.Errorf("the -api flag must be anthropic or openai, not %q", c.api)
	}
	if c.concurrency < 1 || c.duration <= 0 || c.warmup < 0 || c.bodyBytes < 0 || c.rate < 0 {
		return errors.New("the -c and -duration flags must be positive, and -warmup, -body-bytes and -rate must not be negative")
	}

	res, err := run(ctx, c)
	if err != nil {
		return err
	}
	fmt.Fprintf(stderr, "%s %s: %d requests, %d errors, %.0f req/s, p50 %.3f ms, p99 %.3f ms, TTFT p50 %.3f ms\n",
		res.Target, res.Scenario, res.Requests, res.Errors, res.RPS, res.Latency.P50, res.Latency.P99, res.TTFT.P50)
	return appendJSON(c.out, res)
}

// run sends requests for c.warmup plus c.duration, and keeps the
// requests that start in the measurement window. Without c.rate, it keeps
// c.concurrency requests in flight and also drops the requests that end
// after the window. With c.rate, it starts requests on a fixed schedule
// and waits for the requests of the window to end.
func run(ctx context.Context, c runConfig) (*Result, error) {
	kinds, err := requestKinds(c)
	if err != nil {
		return nil, err
	}
	path := "/v1/messages"
	if c.api == "openai" {
		path = "/v1/chat/completions"
	}
	endpoint := strings.TrimSuffix(c.url, "/") + path

	client := &http.Client{
		Timeout: c.timeout,
		Transport: &http.Transport{
			DialContext:         (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
			MaxIdleConns:        c.concurrency * 2,
			MaxIdleConnsPerHost: c.concurrency * 2,
			IdleConnTimeout:     90 * time.Second,
			DisableCompression:  true,
		},
	}
	defer client.CloseIdleConnections()

	start := time.Now()
	mStart := start.Add(c.warmup)
	mEnd := mStart.Add(c.duration)

	var sampler *procSampler
	if c.pid > 0 {
		sampler, err = startSampler(ctx, procFS(), c.pid, 100*time.Millisecond, mStart)
		if err != nil {
			return nil, err
		}
	}

	var (
		mu        sync.Mutex
		samples   []sample
		errCount  int
		lateCount int
		firstErr  string
	)
	addErr := func(err error) {
		mu.Lock()
		errCount++
		if errors.Is(err, errSaturated) {
			lateCount++
		}
		if firstErr == "" {
			firstErr = err.Error()
		}
		mu.Unlock()
	}
	if c.rate > 0 {
		samples = runRate(ctx, client, endpoint, c, kinds, start, mStart, mEnd, addErr)
	} else {
		samples = runClosed(ctx, client, endpoint, c, kinds, mStart, mEnd, addErr)
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("the run stopped: %w", err)
	}

	bodyBytes := 0
	for _, k := range kinds {
		bodyBytes = max(bodyBytes, len(k.body))
	}
	res := &Result{
		Kind:        "run",
		Target:      c.target,
		Scenario:    c.scenario,
		API:         c.api,
		Stream:      c.mix == "" && c.stream,
		Mix:         c.mix,
		Rate:        c.rate,
		Concurrency: c.concurrency,
		BodyBytes:   bodyBytes,
		Upstream:    c.upstream,
		Seconds:     c.duration.Seconds(),
		Requests:    len(samples),
		Errors:      errCount,
		Saturated:   lateCount,
		FirstError:  firstErr,
		RPS:         float64(len(samples)) / c.duration.Seconds(),
		Time:        start.UTC().Truncate(time.Second),
	}
	if n := len(samples) + errCount; n > 0 {
		res.ErrorRate = float64(errCount) / float64(n)
	}
	totals := make([]time.Duration, len(samples))
	ttfbs := make([]time.Duration, len(samples))
	var ttfts []time.Duration
	for i, s := range samples {
		totals[i], ttfbs[i] = s.total, s.ttfb
		if s.stream {
			ttfts = append(ttfts, s.ttft)
		}
	}
	for _, t := range totals[:min(8, len(totals))] {
		res.SampleMS = append(res.SampleMS, float64(t)/float64(time.Millisecond))
	}
	// At c=1 retain 25 us bins up to 1 ms, followed by an overflow bin.
	// Counting occurs after the timed window, on the already collected samples.
	if c.concurrency == 1 {
		res.Histogram25US = make([]int, 41)
		for _, elapsed := range totals {
			bin := min(int(elapsed/(25*time.Microsecond)), 40)
			res.Histogram25US[bin]++
		}
	}
	res.Latency = summarize(totals)
	res.TTFB = summarize(ttfbs)
	res.Streamed = len(ttfts)
	res.TTFT = summarize(ttfts)
	if sampler != nil {
		res.Process = sampler.stop(len(samples))
	}
	return res, nil
}

// runClosed keeps c.concurrency requests in flight. Each worker sends its
// next request when the previous one ends.
func runClosed(ctx context.Context, client *http.Client, endpoint string, c runConfig, kinds []reqKind, mStart, mEnd time.Time, addErr func(error)) []sample {
	runCtx, cancel := context.WithDeadline(ctx, mEnd)
	defer cancel()
	var (
		mu      sync.Mutex
		samples []sample
		wg      sync.WaitGroup
	)
	for w := range c.concurrency {
		wg.Go(func() {
			var local []sample
			var buf bytes.Buffer
			chunk := make([]byte, 16<<10)
			pick := newPicker(kinds, uint64(w)) //nolint:gosec // w is not negative.
			for runCtx.Err() == nil {
				k := pick.next()
				t0 := time.Now()
				s, err := doRequest(runCtx, client, endpoint, c, k, t0, &buf, chunk)
				t1 := time.Now()
				if runCtx.Err() != nil && t1.After(mEnd) {
					break
				}
				if t0.Before(mStart) || t1.After(mEnd) {
					continue
				}
				if err != nil {
					addErr(err)
					continue
				}
				local = append(local, s)
			}
			mu.Lock()
			samples = append(samples, local...)
			mu.Unlock()
		})
	}
	wg.Wait()
	return samples
}

// job is one request of the fixed schedule.
type job struct {
	at   time.Time
	kind *reqKind
}

// errSaturated is the error of a request that the load generator could not
// start on time, because c.concurrency requests were in flight and queued.
var errSaturated = errors.New("the load generator could not start the request on time, because the -c limit of requests was in flight")

// runRate starts c.rate requests each second on a fixed schedule, with at
// most c.concurrency in flight. The timings start at the scheduled time,
// not at the send time, so a slow target cannot hide its queue.
func runRate(ctx context.Context, client *http.Client, endpoint string, c runConfig, kinds []reqKind, start, mStart, mEnd time.Time, addErr func(error)) []sample {
	reqCtx, cancel := context.WithDeadline(ctx, mEnd.Add(c.timeout))
	defer cancel()
	jobs := make(chan job, c.concurrency)
	interval := time.Duration(float64(time.Second) / c.rate)
	go func() {
		defer close(jobs)
		pick := newPicker(kinds, 0)
		for i := 0; ; i++ {
			at := start.Add(time.Duration(i) * interval)
			if !at.Before(mEnd) {
				return
			}
			if d := time.Until(at); d > 0 {
				t := time.NewTimer(d)
				select {
				case <-reqCtx.Done():
					t.Stop()
					return
				case <-t.C:
				}
			}
			select {
			case jobs <- job{at, pick.next()}:
			default:
				if !at.Before(mStart) {
					addErr(errSaturated)
				}
			}
		}
	}()
	var (
		mu      sync.Mutex
		samples []sample
		wg      sync.WaitGroup
	)
	for range c.concurrency {
		wg.Go(func() {
			var local []sample
			var buf bytes.Buffer
			chunk := make([]byte, 16<<10)
			for j := range jobs {
				s, err := doRequest(reqCtx, client, endpoint, c, j.kind, j.at, &buf, chunk)
				if j.at.Before(mStart) {
					continue
				}
				if err != nil {
					addErr(err)
					continue
				}
				local = append(local, s)
			}
			mu.Lock()
			samples = append(samples, local...)
			mu.Unlock()
		})
	}
	wg.Wait()
	return samples
}

// doRequest sends one request of kind k and reads the whole response. The
// timings start at start. It returns an error if the status is not 200 or
// the body does not have the end marker of the API.
func doRequest(ctx context.Context, client *http.Client, endpoint string, c runConfig, k *reqKind, start time.Time, buf *bytes.Buffer, chunk []byte) (sample, error) {
	s := sample{stream: k.stream}
	marker, deltaMark := "Tollgate fake provider", ""
	switch {
	case k.stream && c.api == "openai":
		marker, deltaMark = "[DONE]", `"delta":{"content":`
	case k.stream:
		marker, deltaMark = "message_stop", "event: content_block_delta"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(k.body))
	if err != nil {
		return s, fmt.Errorf("make request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if c.api == "anthropic" {
		req.Header.Set("X-Api-Key", c.key)
		req.Header.Set("Anthropic-Version", "2023-06-01")
	} else {
		req.Header.Set("Authorization", "Bearer "+c.key)
	}
	for _, h := range c.headers {
		req.Header.Set(h.name, h.value)
	}
	resp, err := client.Do(req)
	if err != nil {
		return s, fmt.Errorf("send request: %w", err)
	}
	defer resp.Body.Close()

	// Read in chunks, to see the first body byte and the first deltaMark event.
	buf.Reset()
	for {
		n, rerr := resp.Body.Read(chunk)
		if n > 0 {
			now := time.Since(start)
			if s.ttfb == 0 {
				s.ttfb = now
			}
			from := max(0, buf.Len()-len(deltaMark))
			buf.Write(chunk[:n])
			if deltaMark != "" && s.ttft == 0 && bytes.Contains(buf.Bytes()[from:], []byte(deltaMark)) {
				s.ttft = now
			}
		}
		if rerr != nil {
			err = rerr
			break
		}
	}
	s.total = time.Since(start)
	if err != nil && !errors.Is(err, io.EOF) {
		return s, fmt.Errorf("read response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return s, fmt.Errorf("status %d: %.200s", resp.StatusCode, buf.String())
	}
	if !bytes.Contains(buf.Bytes(), []byte(marker)) {
		return s, fmt.Errorf("the response does not contain %q: %.200s", marker, buf.String())
	}
	if deltaMark != "" && s.ttft == 0 {
		return s, fmt.Errorf("the stream has no deltaMark event %q: %.200s", deltaMark, buf.String())
	}
	return s, nil
}

// contextLine is the text that fills the extra prompt of -body-bytes. It
// looks like a source file, as in the context of a coding agent.
const contextLine = "func add(a, b int) int { return a + b } // context line for the benchmark\n"

// requestBody returns the JSON body of one request.
func requestBody(api, model string, stream bool, extra int) ([]byte, error) {
	const question = "Write a Go function that adds two numbers."
	pad := ""
	if extra > 0 {
		pad = strings.Repeat(contextLine, extra/len(contextLine)+1)[:extra]
	}
	type msg struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}
	if api == "anthropic" {
		return json.Marshal(struct {
			Model     string `json:"model"`
			MaxTokens int    `json:"max_tokens"`
			Stream    bool   `json:"stream,omitempty"`
			System    string `json:"system,omitempty"`
			Messages  []msg  `json:"messages"`
		}{model, 256, stream, pad, []msg{{"user", question}}})
	}
	msgs := []msg{{"user", question}}
	if pad != "" {
		msgs = append([]msg{{"system", pad}}, msgs...)
	}
	return json.Marshal(struct {
		Model     string `json:"model"`
		MaxTokens int    `json:"max_tokens"`
		Stream    bool   `json:"stream,omitempty"`
		Messages  []msg  `json:"messages"`
	}{model, 256, stream, msgs})
}

// Stats are latency percentiles in milliseconds.
type Stats struct {
	Mean float64 `json:"mean"`
	P50  float64 `json:"p50"`
	P95  float64 `json:"p95"`
	P90  float64 `json:"p90"`
	P99  float64 `json:"p99"`
	P999 float64 `json:"p999"`
	Max  float64 `json:"max"`
}

// summarize returns the percentiles of d with the nearest-rank method. It
// sorts d.
func summarize(d []time.Duration) Stats {
	if len(d) == 0 {
		return Stats{}
	}
	slices.Sort(d)
	var sum time.Duration
	for _, v := range d {
		sum += v
	}
	ms := func(v time.Duration) float64 { return float64(v) / float64(time.Millisecond) }
	rank := func(p float64) time.Duration {
		i := int(p*float64(len(d))+0.999999) - 1
		return d[max(0, min(i, len(d)-1))]
	}
	return Stats{
		Mean: ms(sum / time.Duration(len(d))),
		P50:  ms(rank(0.50)),
		P90:  ms(rank(0.90)),
		P95:  ms(rank(0.95)),
		P99:  ms(rank(0.99)),
		P999: ms(rank(0.999)),
		Max:  ms(d[len(d)-1]),
	}
}

// appendJSON appends v as one JSON line to the file path, or writes it to
// standard output if path is "-".
func appendJSON(path string, v any) error {
	line, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("encode result: %w", err)
	}
	line = append(line, '\n')
	if path == "-" {
		_, err = os.Stdout.Write(line)
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) //nolint:gosec // The operator gives the path of the result file.
	if err != nil {
		return fmt.Errorf("open result file: %w", err)
	}
	if _, err := f.Write(line); err != nil {
		return errors.Join(fmt.Errorf("write result file: %w", err), f.Close())
	}
	return f.Close()
}
