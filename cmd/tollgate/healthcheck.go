package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"time"
)

// defaultHealthURL is the health endpoint of a gateway with the default
// listen address. The Docker image uses it in its HEALTHCHECK.
const defaultHealthURL = "http://127.0.0.1:8080/healthz"

// runHealthcheck sends GET to the health endpoint of a running gateway. It
// exists because the Docker image has no shell and no curl.
func runHealthcheck(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlags("healthcheck", "healthcheck [-url url] [-timeout duration]", stderr)
	url := fs.String("url", defaultHealthURL, "The `URL` of the health endpoint.")
	timeout := fs.Duration("timeout", 3*time.Second, "The longest `time` to wait for the answer.")
	if code := parseFlags(fs, args, stderr); code >= 0 {
		return code
	}
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, *url, nil)
	if err != nil {
		fmt.Fprintf(stderr, "The health check URL %q is not valid: %v\n", *url, err)
		return exitUsage
	}
	// No proxy: the endpoint is local, and a proxy from the environment
	// must not answer for the gateway.
	client := &http.Client{Transport: &http.Transport{}}
	resp, err := client.Do(req)
	if err != nil {
		fmt.Fprintf(stderr, "Tollgate is not healthy: %v\n", err)
		return exitError
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(stderr, "Tollgate is not healthy: %s answered %s.\n", *url, resp.Status)
		return exitError
	}
	fmt.Fprintf(stdout, "Tollgate is healthy: %s answered %s.\n", *url, resp.Status)
	return exitOK
}
