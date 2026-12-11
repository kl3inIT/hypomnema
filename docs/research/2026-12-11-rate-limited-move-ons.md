# Rate-limited move-ons apart from real Dispatch failures

Issue #2627: a Dispatch whose account hit a 429 or a usage limit ends `failed` with `failure_class = rate_limited`,
and its Task moves on to the next account or chain entry. Counting it as a failure makes subscription models look
far worse than they are. This note checks where Hypomnema counts Dispatch failures and how four references treat a
429 next to real errors.

## Where Hypomnema counts Dispatch failures (main at 16c9080d5)

- `internal/controlplane/orchestration/queries/role_routing.sql:8-18`, `RoleMetrics`: `sum(d.status = 'failed')`,
  rate-limited Dispatches included. It is the only query that counts settled Dispatches by outcome.
- It reaches the owner through `GET /role-routing/metrics` (`api/openapi.yaml`, `RoleMetric`;
  `internal/controlplane/clientapi/role_routing.go:262-278`) and `hypomnema roles metrics`
  (`internal/controlplane/clientcli/profiles.go:229-253`).
- The web shows no Dispatch failure count or share. Checked with `grep -rn "RoleMetric\|role-routing/metrics"
  web/src` (only the generated client) and by reading `web/src/features/machines`, `web/src/features/models` and
  `web/src/features/agents`: Machines shows active Dispatches and the node's unavailable reason; the model pages'
  `failed` figures (`usage-state.ts:167`, `usage-screen.tsx:484`, `usage-by-task.tsx:214`) are the model gateway's
  requests (`gateway.sql`, outcomes `upstream_error`, `transport_error`, `truncated`), not Dispatches; the Agents
  page shows the routing chains, not metrics. The issue's table was read from zm's `dispatches` table directly.

## References

| Reference | What it does with a 429 | Where |
|---|---|---|
| OpenRouter (closed; its provider guide) | Uptime is successful ÷ total requests excluding user errors; "Rate limiting (429) - tracked separately" under "Errors that DON'T affect uptime"; routing weighs 429s as their own signal | openrouter.ai/docs/guides/providers/integration, §10 "Uptime monitoring and traffic routing" (read 2026-12-11) |
| LiteLLM | Counts 429s on their own per deployment (`num_rate_limit_exceptions`, `status_code = '429'`); Prometheus keeps successful and failed fallbacks as their own counters | BerriAI/litellm@7490ecc8 `litellm/proxy/spend_tracking/spend_management_endpoints.py:1052-1141`; `litellm/integrations/prometheus.py:1229-1238` |
| Bifrost | Two success rates: per attempt, and user-facing, where a fallback chain counts as one request; a request whose first attempt failed with `rate_limit_error` and whose retry succeeded is a success, its failed attempt only a `fail_reason` | maximhq/bifrost@0908e82 `framework/logstore/tables.go:329-333`; `framework/logstore/jsonfielddimensions_test.go:18-21,271-274`; `core/schemas/bifrost.go:771-794` |
| Helicone | Counts every non-200 as an error, broken down by status code, so a 429 is a failure but visible by its code | Helicone/helicone@9254d10 `web/components/templates/dashboard/dashboardPage.tsx:281-316`; `web/components/templates/dashboard/panels/errorsPanel.tsx:13-57` |

Three of four keep a 429 out of the failure figure or beside it; Helicone, the exception, still names it by code.

## Decisions

| Decision | From |
|---|---|
| `RoleMetrics` counts a `rate_limited` Dispatch as `rate_limited` ("moved on"), not in `failed`; `failed` keeps start_failed, worker_error, lost, needs_auth and policy_refusal | OpenRouter (429 tracked separately, out of uptime); LiteLLM (`num_rate_limit_exceptions`); Bifrost (a rate-limited attempt inside a request that went on is not a failed request) |
| Done in the query, so `GET /role-routing/metrics`, `hypomnema roles metrics` and any later page read the same numbers | The issue's step 3 (owner, 2026-12-11); LiteLLM and Bifrost count it in the store's query, not in the UI |
| `canceled` and `other` (expired, abandoned, gated) are returned too, so succeeded + failed + rate_limited + canceled + other = attempts | The issue's acceptance, "totals still add up" (owner, 2026-12-11); Helicone shows every outcome by its code rather than hiding any |
| The CLI line prints the failed share as failed ÷ (succeeded + failed), leaving out the move-ons | OpenRouter's uptime denominator, which leaves out 429s |
| No web change: no page shows a Dispatch failure figure today, so nothing on the web counts a move-on as a failure; a new page for these metrics would widen the issue | AGENTS.md "when in doubt about scope, do the smaller thing" |
