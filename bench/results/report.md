### anthropic-c1

anthropic API, not streamed, 1 in flight, 145-byte request body, 15 s measured.

| Target | Requests | p50 ms | p90 ms | p99 ms | p99.9 ms | Added p50 ms | Added p99 ms | CPU µs/req | Errors |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| direct | 99565 | 0.148 | 0.172 | 0.251 | 0.560 | - | - | - | 0 |
| tollgate | 44625 | 0.330 | 0.381 | 0.583 | 1.529 | +0.182 | +0.332 | 395 | 0 |
| litellm | 2468 | 5.977 | 6.400 | 6.900 | 8.868 | +5.828 | +6.649 | 5883 | 0 |
| litellm-4w | 2387 | 6.025 | 7.261 | 7.704 | 8.028 | +5.877 | +7.453 | 6121 | 0 |

### anthropic-stream-c1

anthropic API, streamed, 1 in flight, 144-byte request body, 15 s measured.

| Target | Requests | p50 ms | p90 ms | p99 ms | p99.9 ms | Added p50 ms | Added p99 ms | TTFB p50 ms | CPU µs/req | Errors |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| direct | 61685 | 0.250 | 0.295 | 0.367 | 0.725 | - | - | 0.150 | - | 0 |
| tollgate | 31083 | 0.525 | 0.584 | 0.751 | 1.408 | +0.276 | +0.383 | 0.354 | 561 | 0 |
| litellm | 1692 | 8.731 | 10.839 | 11.757 | 13.046 | +8.482 | +11.390 | 6.150 | 8599 | 0 |
| litellm-4w | 1642 | 8.881 | 11.130 | 12.743 | 14.023 | +8.632 | +12.376 | 7.188 | 8867 | 0 |

### anthropic-100k-c1

anthropic API, not streamed, 1 in flight, 103940-byte request body, 15 s measured.

| Target | Requests | p50 ms | p90 ms | p99 ms | p99.9 ms | Added p50 ms | Added p99 ms | CPU µs/req | Errors |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| direct | 24830 | 0.572 | 0.724 | 1.212 | 1.382 | - | - | - | 0 |
| tollgate | 9234 | 1.555 | 1.949 | 4.251 | 7.350 | +0.984 | +3.039 | 1724 | 0 |
| litellm | 2270 | 6.509 | 6.984 | 7.541 | 7.836 | +5.937 | +6.329 | 6335 | 0 |
| litellm-4w | 2191 | 6.583 | 7.822 | 8.368 | 10.854 | +6.012 | +7.155 | 6581 | 0 |

### openai-c1

openai API, not streamed, 1 in flight, 137-byte request body, 15 s measured.

| Target | Requests | p50 ms | p90 ms | p99 ms | p99.9 ms | Added p50 ms | Added p99 ms | CPU µs/req | Errors |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| direct | 96649 | 0.149 | 0.175 | 0.247 | 0.561 | - | - | - | 0 |
| tollgate | 42419 | 0.345 | 0.396 | 0.588 | 1.246 | +0.196 | +0.341 | 422 | 0 |
| litellm | 2638 | 5.610 | 6.024 | 6.463 | 6.758 | +5.461 | +6.216 | 5481 | 0 |
| litellm-4w | 2568 | 5.643 | 6.631 | 7.071 | 7.447 | +5.494 | +6.824 | 5654 | 0 |

### anthropic-c64

anthropic API, not streamed, 64 in flight, 145-byte request body, 15 s measured.

| Target | req/s | % of direct | p50 ms | p99 ms | CPU cores | CPU µs/req | Peak RSS MiB | Peak PSS MiB | Errors |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| direct | 226079 | - | 0.212 | 1.168 | - | - | - | - | 0 |
| tollgate | 53674 | 23.7% | 0.908 | 5.671 | 3.84 | 72 | 150.1 | 150.0 | 0 |
| litellm | 167 | 0.1% | 373.436 | 398.151 | 1.00 | 6017 | 425.0 | 419.6 | 0 |
| litellm-4w | 593 | 0.3% | 93.596 | 161.830 | 3.98 | 6714 | 2001.7 | 1839.7 | 0 |

### anthropic-stream-c64

anthropic API, streamed, 64 in flight, 144-byte request body, 15 s measured.

| Target | req/s | % of direct | p50 ms | p99 ms | CPU cores | CPU µs/req | Peak RSS MiB | Peak PSS MiB | Errors |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| direct | 79612 | - | 0.521 | 4.155 | - | - | - | - | 0 |
| tollgate | 42109 | 52.9% | 1.217 | 6.488 | 3.84 | 92 | 146.4 | 146.4 | 0 |
| litellm | 107 | 0.1% | 567.779 | 672.202 | 1.01 | 9434 | 469.2 | 463.7 | 0 |
| litellm-4w | 359 | 0.5% | 193.594 | 265.066 | 3.65 | 10197 | 2054.0 | 1892.0 | 0 |

### openai-c64

openai API, not streamed, 64 in flight, 137-byte request body, 15 s measured.

| Target | req/s | % of direct | p50 ms | p99 ms | CPU cores | CPU µs/req | Peak RSS MiB | Peak PSS MiB | Errors |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| direct | 229356 | - | 0.210 | 1.142 | - | - | - | - | 0 |
| tollgate | 54825 | 23.9% | 0.899 | 5.428 | 3.89 | 71 | 148.7 | 148.7 | 0 |
| litellm | 177 | 0.1% | 350.172 | 432.430 | 1.00 | 5670 | 469.2 | 463.8 | 0 |
| litellm-4w | 618 | 0.3% | 96.388 | 152.470 | 3.90 | 6302 | 2056.8 | 1894.7 | 0 |

### Idle memory

Memory after start and a few test requests, before the first scenario.

| Target | Processes | RSS MiB | PSS MiB |
| --- | ---: | ---: | ---: |
| tollgate | 1 | 22.6 | 22.6 |
| litellm | 1 | 408.7 | 403.3 |
| litellm-4w | 6 | 1983.3 | 1821.4 |
