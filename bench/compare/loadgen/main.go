// Command loadgen is the load generator of the proxy benchmark in
// BENCHMARKS.md and the gateway overhead benchmark in docs/benchmark.md. It
// has four subcommands:
//
//	loadgen run     sends requests at a fixed concurrency or a fixed rate
//	                and appends one JSON result line to a file.
//	loadgen mem     appends the idle memory of a process tree to a file.
//	loadgen report  reads the result lines and prints Markdown tables.
//	loadgen chart   reads the result lines and writes an SVG chart of the
//	                time to first token that a gateway adds.
//
// The run and mem subcommands read /proc, so the memory and CPU columns
// work only on Linux. bench/run.sh and bench/overhead.sh start the
// processes and call loadgen.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
)

const helpText = `loadgen is the load generator of the Tollgate proxy benchmark.

Usage:
  loadgen run    [flags]   Send requests and append one result line.
  loadgen mem    [flags]   Append the idle memory of a process tree.
  loadgen report [flags]   Show the results as Markdown tables.
  loadgen chart  [flags]   Write an SVG chart of the added time to first token.

To see the flags of a command, run "loadgen <command> -h".
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := dispatch(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	if err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintf(os.Stderr, "loadgen stopped because of an error: %v\n", err)
		}
		os.Exit(1)
	}
}

func dispatch(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		fmt.Fprint(stderr, helpText)
		return flag.ErrHelp
	}
	switch args[0] {
	case "run":
		return runCmd(ctx, args[1:], stderr)
	case "mem":
		return memCmd(args[1:], stderr)
	case "report":
		return reportCmd(args[1:], stdout, stderr)
	case "chart":
		return chartCmd(args[1:], stderr)
	case "help", "-h", "-help", "--help":
		fmt.Fprint(stdout, helpText)
		return nil
	default:
		fmt.Fprint(stderr, helpText)
		return fmt.Errorf("unknown command %q", args[0])
	}
}
