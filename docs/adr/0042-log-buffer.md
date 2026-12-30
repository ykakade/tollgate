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

A buffer in front of standard error alone changes behavior with a healthy reader.
A line can stay in the buffer when a client sees its response, so `SIGKILL` or a panic in another goroutine can lose it.
The file flags of standard error belong to the file description.
Other processes can share those flags, so `tollgate` must not set `O_NONBLOCK` on standard error.

## Decision

Put a bounded writer between the `slog` JSON handler and standard error.
The buffer holds 4 MiB.
The writer uses the buffer only while standard error does not accept a line at once.

For a regular file, `Write` writes the line to the file before it returns.
For a pipe on Linux and Darwin, `Write` sends one line of at most `PIPE_BUF` bytes without blocking.
On Linux it opens a private nonblocking descriptor for the pipe through `/proc/self/fd` before the first line.
If that open fails, and on Darwin, it checks with `poll` that the pipe is writable before the write.
These paths do not change the file flags of standard error.
A line that is larger than `PIPE_BUF` uses the buffer.
Terminals, Windows and other platforms use the buffer, so flow control on a terminal cannot block a request.

When the output takes a direct write, the line is in the file or pipe before `Write` returns, as before.
A healthy reader then has the same behavior as the old code: a client that saw a complete response does not lose the line because it waits in a buffer.

When the output does not accept a line, `Write` copies the line into the buffer and returns at once.
A single goroutine writes the buffered lines to standard error in order.
It joins lines that wait in one write.
The writer does not split, mix or reorder lines.

When the buffer is full, the writer drops the new line.
It counts the line in `tollgate_log_lines_dropped_total`.
It counts the lines of a failed write in the same counter too.
When standard error accepts a write again, the writer adds one `WARN` line `log lines dropped` with a `dropped` field.
The field is the number of lines that the writer dropped or lost since the last warning.

One eighth of the buffer is for `WARN` and `ERROR` lines.
Access log lines use the other seven eighths.
If the part for `WARN` and `ERROR` lines is also full, the writer drops those lines too and counts them.

If a write to standard error fails, the writer discards the unwritten bytes and continues.
It does not retry the same bytes in a loop.

At shutdown, `Close` stops new writes and waits up to 2 s for the buffer to empty.
Deferred `Close` calls run on every exit path of `runServe`: a normal drain, a start error, a signal and a panic.
The runtime does not run deferred calls after `SIGKILL` or after a crash in another goroutine.

Messages that `main.go` prints with `fmt.Fprintf` after the logger exists go through the same writer.
Then their order with the log lines stays the same.

## Alternatives

1. Always buffer every line. A healthy reader can lose buffered lines on `SIGKILL` or on a panic in another goroutine.
2. Set `O_NONBLOCK` on standard error. Other processes that share the file description then get `EAGAIN` from their writes.
3. Write each access log line in a separate goroutine without a bound. Many blocked goroutines and unbounded memory then replace the blocked mutex.
4. Drop lines in `Server.finish`. Other log calls can still block, and the logger would depend on the server.
5. Write to a file and rotate it. A stopped reader of standard error is no longer a problem, but operators lose the log on standard error, and the change needs new configuration and disk management.
6. One buffer with no reserved part. A burst of access log lines could drop the warnings that describe the fault.

## Consequences

- A stopped reader of standard error no longer stops requests. Lines drop when the buffer is full.
- With a healthy reader, a regular file gets the line before `Write` returns. A Linux or Darwin pipe gets the line before `Write` returns when the line is at most `PIPE_BUF` bytes and the pipe is writable.
- Terminals, Windows, other platforms and lines larger than `PIPE_BUF` can lose a line on `SIGKILL` or on a panic in another goroutine, because the line can be in the buffer.
- The process holds up to 4 MiB of log lines in memory.
- If the process gets `SIGKILL` or stops in a crash, the lines in the buffer do not arrive.
- If the reader stays stopped at shutdown, `Close` returns after 2 s and the other lines do not arrive.
- A failed write to standard error loses its lines and counts them in `tollgate_log_lines_dropped_total`.
- The buffer does not split, mix or reorder lines. A join of lines in one write is possible.
- A write of a line up to `PIPE_BUF` after `poll` can still block if another process fills the same pipe between the check and the write.
