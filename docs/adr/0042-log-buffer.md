# ADR 0042: Buffer log lines and drop them when the reader stops

- Status: Accepted
- Date: 2026-12-29
- Supersedes: none

## Context

`tollgate serve` writes each access log line as JSON to standard error from the request goroutine.
`slog` holds one mutex for the handler.
If the reader of standard error stops or becomes slow, the pipe fills.
A write then blocks in the mutex holder, and other requests wait for the same mutex.
Requests stop, although the upstream and the gateway are healthy.

## Decision

Put a bounded writer between the `slog` JSON handler and standard error.
The buffer holds 4 MiB.
`Write` copies one line into the buffer and returns at once.
A single goroutine writes the buffered lines to standard error in order.
It joins lines that wait in one write.
The writer does not split, mix or reorder lines.

When the buffer is full, the writer drops the new line.
It counts the line in `tollgate_log_lines_dropped_total`.
When standard error accepts a write again, the writer adds one `WARN` line `log lines dropped` with a `dropped` field.
The field is the number of lines that the writer dropped since the last warning.

One eighth of the buffer is for `WARN` and `ERROR` lines.
Access log lines use the other seven eighths.
If the part for `WARN` and `ERROR` lines is also full, the writer drops those lines too and counts them.

If a write to standard error fails, the writer discards that chunk and continues.
It does not retry the same bytes in a loop.

At shutdown, `Close` stops new writes and waits up to 2 s for the buffer to empty.
Deferred `Close` calls run on every exit path of `runServe`: a normal drain, a start error, a signal and a panic.
The runtime does not run deferred calls after `SIGKILL` or after a crash in another goroutine.

Messages that `main.go` prints with `fmt.Fprintf` after the logger exists go through the same buffer.
Then their order with the log lines stays the same.

## Alternatives

1. Write each access log line in a separate goroutine without a bound. Many blocked goroutines and unbounded memory then replace the blocked mutex.
2. Drop lines in `Server.finish`. Other log calls can still block, and the logger would depend on the server.
3. Write to a file and rotate it. A stopped reader of standard error is no longer a problem, but operators lose the log on standard error, and the change needs new configuration and disk management.
4. A larger pipe or a log collector. It moves the limit but does not remove it.
5. One buffer with no reserved part. A burst of access log lines could drop the warnings that describe the fault.

## Consequences

- A stopped reader of standard error no longer stops requests. Lines drop when the buffer is full.
- The process holds up to 4 MiB of log lines in memory.
- If the process gets `SIGKILL` or stops in a crash, the lines in the buffer do not arrive.
- If the reader stays stopped at shutdown, `Close` returns after 2 s and the other lines do not arrive.
- A failed write to standard error loses the lines of that chunk, as it did before.
- The buffer does not split, mix or reorder lines. A join of lines in one write is possible.
