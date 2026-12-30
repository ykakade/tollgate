# ADR 0042: Buffer log lines and drop them when the reader stops

- Status: Accepted
- Date: 2026-12-30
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
When the reader works again, the writer writes one `WARN` line `log lines dropped` in its own write after the successful chunk.
The line has a `dropped` field with the number of lines that the writer lost since the last warning.

One eighth of the buffer is for `WARN` and `ERROR` lines.
Access log lines use the other seven eighths.
If the part for `WARN` and `ERROR` lines is also full, the writer drops those lines too and counts them.

If a write to standard error fails, the writer discards the unwritten bytes and continues.
It counts the lost lines in `tollgate_log_lines_dropped_total` too.
It does not retry the same bytes in a loop.

At shutdown, `Close` stops new writes and waits up to 2 s for the buffer to empty.
Deferred `Close` calls run on every exit path of `runServe`: a normal drain, a start error, a signal and a panic.
The runtime does not run deferred calls after `SIGKILL` or after a crash in another goroutine.

Messages that `main.go` prints with `fmt.Fprintf` after the logger exists go through the same buffer.
Then their order with the log lines stays the same.

## Alternatives

1. Write directly while the reader works, and use the buffer only when a direct write would block. A review measured this with 43 `SIGKILL` crashes for each build at load average 36, and matched the request ID of each complete answer with the log lines that a healthy reader received:

   | Build | Answers | Answers without a log line |
   | --- | ---: | ---: |
   | main | 79,230 | 11 |
   | 83d6738, buffer only | 75,545 | 17 |
   | 2d0ea2c, direct writes | 81,304 | 14 |

   The difference is within chance. Direct writes add platform variants, a private descriptor and `select` calls. For the lowest risk, use only the buffer.
2. Set `O_NONBLOCK` on standard error. Other processes that share the file description then get `EAGAIN` from their writes.
3. Write each access log line in a separate goroutine without a bound. Many blocked goroutines and unbounded memory then replace the blocked mutex.
4. Drop lines in `Server.finish`. Other log calls can still block, and the logger would depend on the server.
5. Write to a file and rotate it. A stopped reader of standard error is no longer a problem, but operators lose the log on standard error, and the change needs new configuration and disk management.
6. One buffer with no reserved part. A burst of access log lines could drop the warnings that describe the fault.

## Consequences

- A stopped reader of standard error no longer stops requests. Lines drop when the buffer is full.
- The process holds up to 4 MiB of log lines in memory.
- If the process gets `SIGKILL` or stops in a crash, the lines in the buffer do not arrive.
- Main already lost a line in some crashes: a client can see a full response before `finish` writes its log line. The buffer adds the lines that wait in memory at the crash.
- If the reader stays stopped at shutdown, `Close` returns after 2 s and the other lines do not arrive.
- A failed write to standard error loses its unwritten lines and counts them in `tollgate_log_lines_dropped_total`.
- A drop warning can come before buffered lines that the reader did not drain yet.
- A failed drop warning line is not counted in `tollgate_log_lines_dropped_total`.
- The buffer does not split, mix or reorder lines. A join of lines in one write is possible.
