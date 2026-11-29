package main

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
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
	warmup, duration time.Duration
	timeout          time.Duration
	pid              int
	out              string
}

// Result is one result line of "loadgen run". The report reads it.
type Result struct {
	Kind        string    `json:"kind"`
	Target      string    `json:"target"`
	Scenario    string    `json:"scenario"`
	API         string    `json:"api"`
	Stream      bool      `json:"stream"`
	Concurrency int       `json:"concurrency"`
	BodyBytes   int       `json:"body_bytes"`
	Seconds     float64   `json:"seconds"`
	Requests    int       `json:"requests"`
	Errors      int       `json:"errors"`
	FirstError  string    `json:"first_error,omitempty"`
	RPS         float64   `json:"rps"`
	Latency     Stats     `json:"latency_ms"`
	TTFB        Stats     `json:"ttfb_ms"`
	Process     *ProcLoad `json:"process,omitempty"`
	Time        time.Time `json:"time"`
}

// sample is the timing of one request.
type sample struct {
	ttfb, total time.Duration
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
	fs.IntVar(&c.concurrency, "c", 1, "Number of requests in flight.")
	fs.IntVar(&c.bodyBytes, "body-bytes", 0, "Size of extra prompt text in each request body, in bytes.")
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
	if c.concurrency < 1 || c.duration <= 0 || c.warmup < 0 || c.bodyBytes < 0 {
		return errors.New("the -c and -duration flags must be positive, and -warmup and -body-bytes must not be negative")
	}

	res, err := run(ctx, c)
	if err != nil {
		return err
	}
	fmt.Fprintf(stderr, "%s %s: %d requests, %d errors, %.0f req/s, p50 %.3f ms, p99 %.3f ms\n",
		res.Target, res.Scenario, res.Requests, res.Errors, res.RPS, res.Latency.P50, res.Latency.P99)
	return appendJSON(c.out, res)
}

// run sends requests with c.concurrency workers for c.warmup plus
// c.duration. It keeps the requests that start and end in the measurement
// window.
func run(ctx context.Context, c runConfig) (*Result, error) {
	body, err := requestBody(c.api, c.model, c.stream, c.bodyBytes)
	if err != nil {
		return nil, err
	}
	path, marker := "/v1/messages", "Tollgate fake provider"
	if c.api == "openai" {
		path = "/v1/chat/completions"
	}
	if c.stream {
		marker = "message_stop"
		if c.api == "openai" {
			marker = "[DONE]"
		}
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
	runCtx, cancel := context.WithDeadline(ctx, mEnd)
	defer cancel()

	var (
		mu       sync.Mutex
		samples  []sample
		errCount int
		firstErr string
		wg       sync.WaitGroup
	)
	for range c.concurrency {
		wg.Go(func() {
			var local []sample
			var buf bytes.Buffer
			for runCtx.Err() == nil {
				t0 := time.Now()
				s, err := doRequest(runCtx, client, endpoint, c, body, marker, &buf)
				t1 := time.Now()
				if runCtx.Err() != nil && t1.After(mEnd) {
					break
				}
				if t0.Before(mStart) || t1.After(mEnd) {
					continue
				}
				if err != nil {
					mu.Lock()
					errCount++
					if firstErr == "" {
						firstErr = err.Error()
					}
					mu.Unlock()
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
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("the run stopped: %w", err)
	}

	res := &Result{
		Kind:        "run",
		Target:      c.target,
		Scenario:    c.scenario,
		API:         c.api,
		Stream:      c.stream,
		Concurrency: c.concurrency,
		BodyBytes:   len(body),
		Seconds:     c.duration.Seconds(),
		Requests:    len(samples),
		Errors:      errCount,
		FirstError:  firstErr,
		RPS:         float64(len(samples)) / c.duration.Seconds(),
		Time:        start.UTC().Truncate(time.Second),
	}
	totals := make([]time.Duration, len(samples))
	ttfbs := make([]time.Duration, len(samples))
	for i, s := range samples {
		totals[i], ttfbs[i] = s.total, s.ttfb
	}
	res.Latency = summarize(totals)
	res.TTFB = summarize(ttfbs)
	if sampler != nil {
		res.Process = sampler.stop(len(samples))
	}
	return res, nil
}

// doRequest sends one request and reads the whole response. It returns an
// error if the status is not 200 or the body does not contain marker.
func doRequest(ctx context.Context, client *http.Client, endpoint string, c runConfig, body []byte, marker string, buf *bytes.Buffer) (sample, error) {
	var s sample
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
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
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return s, fmt.Errorf("send request: %w", err)
	}
	defer resp.Body.Close()

	buf.Reset()
	var first [1]byte
	n, err := io.ReadFull(resp.Body, first[:])
	s.ttfb = time.Since(start)
	buf.Write(first[:n])
	if err == nil {
		_, err = buf.ReadFrom(resp.Body)
	}
	s.total = time.Since(start)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return s, fmt.Errorf("read response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return s, fmt.Errorf("status %d: %.200s", resp.StatusCode, buf.String())
	}
	if !bytes.Contains(buf.Bytes(), []byte(marker)) {
		return s, fmt.Errorf("the response does not contain %q: %.200s", marker, buf.String())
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
