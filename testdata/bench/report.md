### Added by the gateway

The latency and the time to first token (TTFT) through the gateway, minus the same percentile of the direct run, in milliseconds.

| Scenario | Target | Added p50 | Added p90 | Added p99 | Added TTFT p50 | Added TTFT p90 | Added TTFT p99 | Error rate | Direct error rate |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| mix-c16 | tollgate | +0.67 | +0.92 | +1.49 | +0.74 | +1.37 | +2.01 | 0.00% | 0.00% |
| mix-c128 | tollgate | +0.44 | +0.67 | +2.49 | +0.60 | +0.94 | +1.81 | 0.00% | 0.00% |
| mix-r200 | tollgate | +0.61 | +0.69 | +1.10 | +0.52 | +0.94 | +1.19 | 0.00% | 0.00% |
| mix-r1000 | tollgate | +0.82 | +1.22 | +2.96 | +0.55 | +1.07 | +3.31 | 0.00% | 0.00% |

### mix-c16

anthropic API, mix stream-small:4,stream-large:4,small:1,large:1, 16 in flight, 103940-byte large request body, 20 s measured. Upstream: fake provider, first token after 300ms, then one token each 20ms.

| Target | Requests | req/s | Error rate | p50 ms | p90 ms | p99 ms | TTFT p50 ms | TTFT p90 ms | TTFT p99 ms | CPU cores | CPU µs/req | Peak RSS MiB |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| direct | 768 | 38.4 | 0.00% | 404.29 | 405.82 | 406.82 | 301.40 | 302.37 | 303.12 | - | - | - |
| tollgate | 768 | 38.4 | 0.00% | 404.96 | 406.75 | 408.31 | 302.13 | 303.74 | 305.13 | 0.07 | 1862 | 57.2 |

### mix-c128

anthropic API, mix stream-small:4,stream-large:4,small:1,large:1, 128 in flight, 103940-byte large request body, 20 s measured. Upstream: fake provider, first token after 300ms, then one token each 20ms.

| Target | Requests | req/s | Error rate | p50 ms | p90 ms | p99 ms | TTFT p50 ms | TTFT p90 ms | TTFT p99 ms | CPU cores | CPU µs/req | Peak RSS MiB |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| direct | 6173 | 308.6 | 0.00% | 403.38 | 405.35 | 407.71 | 301.27 | 302.61 | 304.78 | - | - | - |
| tollgate | 6144 | 307.2 | 0.00% | 403.82 | 406.02 | 410.20 | 301.88 | 303.55 | 306.59 | 0.41 | 1328 | 100.1 |

### mix-r200

anthropic API, mix stream-small:4,stream-large:4,small:1,large:1, 200 requests each second on a fixed schedule, at most 1024 in flight, 103940-byte large request body, 20 s measured. Upstream: fake provider, first token after 300ms, then one token each 20ms.

| Target | Requests | req/s | Error rate | p50 ms | p90 ms | p99 ms | TTFT p50 ms | TTFT p90 ms | TTFT p99 ms | CPU cores | CPU µs/req | Peak RSS MiB |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| direct | 4000 | 200.0 | 0.00% | 403.61 | 405.34 | 406.16 | 301.54 | 302.35 | 303.16 | - | - | - |
| tollgate | 4000 | 200.0 | 0.00% | 404.22 | 406.03 | 407.25 | 302.06 | 303.29 | 304.36 | 0.29 | 1462 | 82.8 |

### mix-r1000

anthropic API, mix stream-small:4,stream-large:4,small:1,large:1, 1000 requests each second on a fixed schedule, at most 1024 in flight, 103940-byte large request body, 20 s measured. Upstream: fake provider, first token after 300ms, then one token each 20ms.

| Target | Requests | req/s | Error rate | p50 ms | p90 ms | p99 ms | TTFT p50 ms | TTFT p90 ms | TTFT p99 ms | CPU cores | CPU µs/req | Peak RSS MiB |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| direct | 20000 | 1000.0 | 0.00% | 402.75 | 404.11 | 405.64 | 301.30 | 301.99 | 303.19 | - | - | - |
| tollgate | 20000 | 1000.0 | 0.00% | 403.57 | 405.33 | 408.60 | 301.85 | 303.06 | 306.50 | 1.27 | 1295 | 165.5 |

### Idle memory

Memory after start and a few test requests, before the first scenario.

| Target | Processes | RSS MiB | PSS MiB |
| --- | ---: | ---: | ---: |
| tollgate | 1 | 19.1 | 19.1 |
