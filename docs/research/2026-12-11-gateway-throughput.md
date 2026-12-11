# Gateway throughput: output tokens over the full duration, and what each reference measures

Issue [#2594](https://github.com/kl3inIT/hypomnema/issues/2594). Before this change the gateway's tokens a second was
`completion_tokens / (duration_ms − ttft_ms)`, copied from OmniRoute's `generationThroughput.ts`: it left the time to
first token out and counted the reasoning that came during it in the numerator, which inflated the figure on reasoning
models (muse-ember read 848 tok/s against 46-80 by the full-duration formula the issue measured). This note records
what each reference counts, and which common default the gateway now takes.

Supersedes the "Output tokens a second" row of
[2026-11-18-gateway-and-task-metrics.md](2026-11-18-gateway-and-task-metrics.md), which followed OmniRoute.

Clones read at `.tmp/`: litellm, helicone, bifrost, new-api, OmniRoute, 9router, 9router-go, vllm.

## The comparison

| Reference | Numerator | Denominator (TTFT?) | Aggregate | Short-completion threshold | TTFT / TTFAT |
|---|---|---|---|---|---|
| OpenRouter, "Latency and Performance" | output tokens | full duration, **TTFT included** | "aggregated throughput statistics from eligible completions", no mean or median named | "very short completions are excluded", no number | TTFT (the stream's first token); no TTFAT |
| Artificial Analysis, methodology v3.0 (2026-11-03) | output tokens, **reasoning included** | full duration, from sending to the final token, **TTFT included** | average over workloads, each equally | none stated | TTFT is the first reasoning token for a reasoning model; TTFAT is the first answer token, reasoning time included |
| Bifrost `framework/logstore/rdb.go:2711-2725` | `completion_tokens` | `SUM(latency_ms)`, the whole request, **TTFT included** | ratio of sums per bucket: `SUM(completion_tokens)/(SUM(latency_ms)/1000)` | successful inference rows with `latency > 0` only | no TTFT column in this query |
| new-api `pkg/perf_metrics/metrics.go:44-70,323-331,563-568` | `outputTokens` | `generationMs` = latency − first response time, **TTFT excluded** on streams; the whole latency otherwise | ratio of sums per model, `avgTps` | success samples only | TTFT stored per sample (`TtftMs`); no TTFAT |
| 9router-go `internal/db/usage_group.go:425-508` | `completion_tokens`, else `output_tokens` | `total − ttft` when it is ≥ 50 ms and the rate stays plausible, else the whole `total`, **mixed** | ratio of sums per model and per model+provider | duration ≥ 50 ms; falls back to total above 300 tok/s | TTFT per sample; no TTFAT |
| vLLM benchmarks, `vllm/vllm/benchmarks/serve.py:811` (and `vllm/benchmarks/benchmark_serving_structured_output.py:430`) | `sum(actual_output_lens)`, generated tokens | `dur_s`, the benchmark's whole run, **TTFT included** | ratio of sums over the run | none | mean and median TTFT, TPOT and ITL (`serve.py:813-822`); the first token is a chunk with output text, reasoning, a tool call or an empty generated token (`vllm/vllm/benchmarks/lib/endpoint_request_func.py:404-419`); no TTFAT |
| LiteLLM `litellm/litellm_core_utils/litellm_logging.py:1344,3998` | no throughput metric | — | — | — | `completion_start_time` only, the first chunk |
| Helicone `worker/src/lib/HeliconeProxyRequest/ProxyRequestHandler.ts:207-217` | no throughput metric | — | — | — | TTFT, from the first chunk's arrival time |
| Langfuse, PR [langfuse#14914](https://github.com/langfuse/langfuse/pull/14914) | `outputTokens` | `end − completion_start`, **TTFT excluded** | per row and, in dashboards, over the rows | none | `completion_start` (TTFT); no TTFAT |
| Portkey, "Analytics" docs (`portkey.ai/docs/product/observability/analytics`) | no throughput metric | — | mean latency and its percentiles | — | no TTFT or TTFAT metric documented |
| OmniRoute `open-sse/utils/generationThroughput.ts:1-45` | output tokens | `generationMs = total − ttft`, **TTFT excluded**; none when TTFT is unknown | per request only | generation window ≥ 250 ms, rate ≤ 5,000 tok/s | no TTFT of its own |
| InferenceBench methodology (`inferencebench.dev/methodology`, §Throughput) | provider-reported completion tokens, reasoning included | `t(last_delta) − t(first_delta)`, **TTFT excluded** | published p50/p95 | **responses shorter than 20 output tokens are excluded**; spans < 250 ms and rates > 5,000 tok/s dropped | TTFT and TTFAT columns; sample gates: p50 needs 10 rows |

## What the gateway takes, and why

- **One request:** output tokens, reasoning included, over the request's full duration, TTFT included
  (`Usage.TokensPerSecond`, `internal/controlplane/modelgateway/usage.go`). This is OpenRouter's and Artificial
  Analysis's formula, the two headline standards the issue names, and Bifrost's and vLLM's denominator. It departs
  from OmniRoute, new-api and Langfuse, which subtract TTFT; the issue's problem is exactly that subtraction.
- **An aggregate by provider's model and by account:** all the counted tokens over all their durations, one ratio
  (`Performance.finish` in `internal/controlplane/modelgateway/performance.go`). Bifrost, new-api, 9router-go and
  vLLM benchmark all aggregate this way, and the daily ledger already stores only sums, so a median of per-request
  rates cannot be read from a period older than the 31-day request retention. This departs from the issue's word
  "median": no reference the issue names computes a median of per-request throughput (OpenRouter names neither mean
  nor median; Artificial Analysis averages over workloads), and a ratio is what the four implementations above do.
  A single request's rate stays available per row.
- **Short completions:** left out of the aggregate below `MinThroughputTokens = 20` output tokens
  (`internal/controlplane/modelgateway/usage.go`). OpenRouter excludes "very short completions" without a number;
  InferenceBench is the one methodology read that names one, 20 output tokens. It is a threshold on a different
  formula (InferenceBench subtracts TTFT), so only the number is borrowed, not its denominator.
- **TTFT:** unchanged in meaning for the gateway, the first chunk that carries a token of any kind — reasoning,
  answer text or a tool call — as vLLM's `_choice_has_streamed_output` and Artificial Analysis's first reasoning
  token. A role or metadata chunk no longer starts the clock; before this change any first chunk did.
- **TTFAT:** the time to the first answer delta after streamed reasoning, as Artificial Analysis defines it. It is
  stored only when reasoning deltas came before the answer (`Usage.FirstAnswer`); when the stream shows no reasoning,
  the first answer token is the first token and the column stays NULL, where Artificial Analysis would print the same
  number twice.
- **Inter-token metrics (TPOT, ITL):** vLLM's benchmark reports them because it times every chunk; the gateway keeps
  no per-token timestamps and derives nothing from them. Left out.
