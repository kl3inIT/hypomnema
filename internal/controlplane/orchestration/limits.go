package orchestration

import (
	"time"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Timers and limits of the Dispatch lifecycle (issue #19, PR 2 design). Where
// a value comes from a reference it is named; the others are inferred.
const (
	// QueueTimeout: a Dispatch no node accepted by then expires (inferred).
	QueueTimeout = 5 * time.Minute
	// LeaseDuration: a node renews its lease about every LeaseDuration/3
	// (Omnigent pings every 30 s and drops a host after three missed).
	LeaseDuration = 90 * time.Second
	// StopTimeout: a stop the node acknowledged but did not confirm by then
	// becomes stop_unknown (inferred).
	StopTimeout = 30 * time.Second
	// StallAfter: a running Dispatch with no progress for this long is
	// escalated, never killed (inferred; Coder cancels a silent model stream
	// after 10 min). Progress is a tool that succeeded, read from the
	// transcript, not any sign of life (issue #359, OpenMausBot's
	// okToolCalls); the timer is the backstop behind the two guards below.
	StallAfter = 15 * time.Minute
	// StalledErrors: a running Dispatch whose worker called the same tool
	// with the same input and got the same error this many times in a row is
	// stopped and ends failed (issue #359; OpenHands' action_error threshold
	// of 3, OpenMausBot's "3 identical errors").
	StalledErrors = 3
	// StalledAttempts: a Task whose last this many Dispatches each ended
	// failed with tool results and none of them a success fails for good
	// instead of being retried (issue #359; OpenMausBot's two continuations
	// without a successful tool call).
	StalledAttempts = 2
	// MaxDuration: a Dispatch running this long is escalated (inferred).
	MaxDuration = 4 * time.Hour
	// UnknownTimeout: an unknown Dispatch whose node neither reattached nor
	// settled it within this long is reaped as lost (issue #1941; River's
	// JobRescuerRescueAfterDefault of 1 h, internal/maintenance/job_rescuer.go:30,
	// and Coder's hung-job reaper, coderd/jobreaper/detector.go:24-29).
	UnknownTimeout = time.Hour
	// SilentHandoverAfter: with the switch silent_handover on, an unknown Dispatch its node may release ends after the
	// node was silent this long, instead of after UnknownTimeout: the node's own limit, 15 min
	// (internal/node/daemon SilenceLimit), and 2 min for its release (issue #2929; client-go's leader election waits
	// longer than the holder, leaderelection.go:83-84).
	SilentHandoverAfter = 17 * time.Minute
	// SilentCancelAfter: a cancel pending on an unknown or stop_unknown Dispatch ends after the same silence, with the
	// switch off too (silentcancel.go).
	SilentCancelAfter = SilentHandoverAfter
	// ReleasePermissionEvery is how often the control plane computes which workers a silent node may release, and
	// ReleasePermissionMaxAge how old such an answer may be; an older one permits nothing (issue #2929).
	ReleasePermissionEvery  = 30 * time.Second
	ReleasePermissionMaxAge = time.Minute
	// SilentNodesHold: with this many nodes with unsettled work silent, the control plane is the likelier cause, and
	// nothing is handed over early (issue #2929; Kubernetes stops evicting when most zones are down,
	// node_lifecycle_controller.go:1277-1282). A node counts until SilentNodeHoldsFor after its last contact.
	SilentNodesHold    = 2
	SilentNodeHoldsFor = time.Hour
	// NodeSilences: the early ending of a Task's Dispatch that fails the Task, so that a Task that takes its nodes
	// down is handed over once (issue #2929; Hatchet's retry_count, tasks.sql:521-530).
	NodeSilences = 2
	// MaxReattaches: how many times a Dispatch may reattach after losing its
	// lease before a further reconnect settles it as lost and releases it
	// (issue #1941; max epoch is 1 + MaxReattaches).
	MaxReattaches = 3
	// ZombieNoProgressAfter: a running Dispatch that is not waiting on a
	// question and has made no semantic tool progress for this long is
	// stopped, and ends as lost once its stop is confirmed; an unknown one
	// ends as lost when its node would reattach it (issues #1941, #2956; OpenClaw's watchdog separates transport liveness from
	// semantic progress, session-controller.watchdog.ts:67-68).
	ZombieNoProgressAfter = MaxDuration
	// BreakerFailures: the counted failure that fails the Task (Orca
	// DISPATCH_CIRCUIT_BREAK_FAILURES).
	BreakerFailures = 3
	// BackoffBase and BackoffMax bound the wait before a retry: BackoffBase ×
	// 2^(n−1), at most BackoffMax, ±BackoffJitter (inferred).
	BackoffBase   = 30 * time.Second
	BackoffMax    = 10 * time.Minute
	BackoffJitter = 0.2
	// RateLimitCooldown: how long an account cools down when a rate limit gives
	// no reset time (inferred). AntigravityRateLimitCooldown matches the gateway's
	// 30s Antigravity default wait (antigravity_adapter.go antigravityRateWait, issue #2866).
	RateLimitCooldown            = time.Minute
	AntigravityRateLimitCooldown = 30 * time.Second
	// UsageLimitCooldown: how long an account whose worker said its quota is used up cools down when it names no
	// reset, and SuspendedCooldown one Google suspended for its terms (issue #1956): the waits the model gateway
	// rests an Antigravity account for the same words (modelgateway antigravityQuotaWait, from omp and the opencode
	// plugin; antigravitySuspended, from 9router-go).
	UsageLimitCooldown = 30 * time.Minute
	// NeedsAuthCooldown is how long a worker's account whose sign-in was refused rests when its Task goes on without
	// it: the hour the gateway rests one (modelgateway quotaCooldown; issue #2895).
	NeedsAuthCooldown = time.Hour
	SuspendedCooldown = 24 * time.Hour
	// RateLimitEntryRetries: consecutive rate_limited Dispatches on the same
	// chain entry before the scheduler advances to the next entry instead of
	// retrying it again when its reset passes (issue #1827). From:
	// hermes-agent's RATE_LIMIT_RETRIES = 1 (one initial attempt plus one
	// retry on the same credential before falling back,
	// agent/auxiliary_rate_limit_backoff.py:19-20, e93b3da9a8), 9router-go's
	// ComboMemberAttemptCap (internal/db/combo_attempt_cap.go:3-26, 5659531),
	// and CLIProxyAPI's requestRetry cap (sdk/cliproxy/auth/conductor_lifecycle.go:19-34,
	// c5e4a6d6).
	RateLimitEntryRetries = 2
	// RateLimitEntryMaxWait: accumulated rate_limited wait on one chain entry
	// across consecutive retries before advancing to the next entry (issue
	// #1827). From: CLIProxyAPI's maxRetryInterval
	// (sdk/cliproxy/auth/conductor_lifecycle.go:19-34, c5e4a6d6) and
	// hermes-agent's RATE_LIMIT_RETRY_AFTER_CAP
	// (agent/auxiliary_rate_limit_backoff.py:24-26, e93b3da9a8); 10 minutes
	// matches BackoffMax (inferred).
	RateLimitEntryMaxWait = 10 * time.Minute
	// WorkerErrorFallbacks: how many times a Task whose Dispatch ended worker_error moves to the next entry of its
	// chain before it fails (issue #1997). From: oh-my-opencode runtime_fallback max_fallback_attempts: 3
	// (docs/reference/configuration.md:1130-1166); applying it to a run that stops without finishing is inference.
	WorkerErrorFallbacks = 3
	// MaxTaskAttempts: a Task whose Dispatches ended failed or abandoned this many times in a row, whatever their
	// class, fails (issue #2766), so a long role chain walked entry by entry does not multiply the calls one Task makes.
	// From OmniRoute's maxGlobalAttempts: 30, a cap on the attempts of one request across all its targets and
	// fallbacks (open-sse/services/comboConfig.ts:140, combo/executeTargetAttempt.ts:187-190), and omp's
	// retry.maxRetries, whose count a success resets. Reopening or following up the Task resets it, as failure_count.
	MaxTaskAttempts = 30
	// WorkerErrorFirstProgress: a role-routed Dispatch that made no progress at all this long after it started is
	// stopped, and ends worker_error once its stop is confirmed (issues #1997, #2956). From: oh-my-opencode
	// runtime_fallback first_prompt_timeout_seconds: 300.
	WorkerErrorFirstProgress = 5 * time.Minute
	// WorkerErrorEntryCooldown: how long a chain entry whose Dispatch ended worker_error is skipped by the other
	// Tasks of its role and kind (issue #1997). From: oh-my-opencode runtime_fallback cooldown_seconds: 60.
	WorkerErrorEntryCooldown = time.Minute
	// TaskExpiryPenaltyWindow ranks down nodes where this Task went unclaimed (Nomad's rescheduling penalty).
	TaskExpiryPenaltyWindow = time.Hour
	// ExpiriesBeforeUnavailable within NodeExpiryWindow escalate node_unavailable (Nezha's windowed offline rule).
	ExpiriesBeforeUnavailable = 3
	NodeExpiryWindow          = 30 * time.Minute
	// StartFailuresBeforeUnavailable: Tasks in a row whose start failed on a node and that then started on another
	// mark the node (issue #2261; the number is ExpiriesBeforeUnavailable's, the proof Spark's HealthTracker counts
	// only failures of task sets that then succeeded, HealthTracker.scala:264-286).
	StartFailuresBeforeUnavailable = 3
	// ReceiptRetention and ReceiptKeep bound the receipts kept (Orca).
	ReceiptRetention = 30 * 24 * time.Hour
	ReceiptKeep      = 10000
	// ItemRetention: a Dispatch's transcript items are dropped this long after it
	// settled (OpenClaw's pruneAfter of 30 days, applied to items; the Task,
	// its result and its evidence stay).
	ItemRetention = 30 * 24 * time.Hour
	// HousekeepFirst and HousekeepEvery pace the retention clean-up, off the scheduler's wakes (issue #2921): a minute
	// after the start (9router-go usage_retention_loop.go), then ten minutes after the end of a pass (Coder
	// dbpurge.go).
	HousekeepFirst = time.Minute
	HousekeepEvery = 10 * time.Minute
	// HousekeepItems, HousekeepDispatches and HousekeepReceipts bound what one transaction of the clean-up removes or
	// marks, so that it holds the writer briefly (Hermes's 200 rows, maintenance.py; Gitea's 100 tasks, cleanup.go;
	// Coder's 1,000, dbpurge.go).
	HousekeepItems      = 200
	HousekeepDispatches = 100
	HousekeepReceipts   = 1000
	// HousekeepPauseMin and HousekeepPauseMax bound the random pause between two batches, which leaves the writer to
	// others (River river_shared_maintenance.go).
	HousekeepPauseMin = 50 * time.Millisecond
	HousekeepPauseMax = time.Second
	// ReminderFirst and ReminderEvery: an open question to the owner is
	// escalated after ReminderFirst, then every ReminderEvery (inferred; no
	// reference reminds). A Gate never expires (Orca, Omnara).
	ReminderFirst = time.Hour
	ReminderEvery = 24 * time.Hour
	// CoordinatorQuestionWait: a question to the coordinator left open this long wakes the coordinator once more,
	// and one still open as long again after that is forwarded to the owner (issue #2091; oh-my-opencode re-injects
	// an idle session's prompt a capped number of times, docs/guide/orchestration.md:178).
	CoordinatorQuestionWait = time.Hour
	// QuestionInboxAfter: a question to the coordinator left open this long gets an item in the owner's Inbox, which
	// closes when it is answered (issue #2557; the owner's ten minutes, 2026-12-10).
	QuestionInboxAfter = 10 * time.Minute
	// MaxQuestionText, MaxAnswerText and MaxOptions bound a question and its
	// answer (inferred; Omnara caps an answer at 50 KB). A question's bounds
	// are declared in nodeproto, which the worker's tools check too (issue
	// #1518).
	MaxQuestionText = nodeproto.MaxQuestionText
	MaxAnswerText   = 4000
	MaxOptions      = nodeproto.MaxOptions
	// MaxMoreQuestions and MaxQuestionHeader bound the decisions a question
	// holds after its first, so 3 in all, and each one's header (issue #1219):
	// Codex's request_user_input asks 1-3 (request_user_input_spec.rs:72) and
	// opencode's header is at most 30 characters (schema/src/question.ts:13).
	MaxMoreQuestions  = nodeproto.MaxMoreQuestions
	MaxQuestionHeader = nodeproto.MaxQuestionHeader
	// MaxFollowUpText bounds a follow-up's note (issue #666; inferred: a
	// review's findings pasted whole run longer than an answer, so it takes
	// the client API's bound of an answer's text, 20,000).
	MaxFollowUpText = 20000
	// EventPageDefault and EventPageMax bound one page of the event log (Omnara).
	EventPageDefault = 100
	EventPageMax     = 500
	// RunPageDefault and RunPageMax bound one page of Runs (Omnara's PageLimit).
	RunPageDefault = 50
	RunPageMax     = 100
	// BotGuaranteeDefault: a Bot's guaranteed share, in unsettled Dispatches
	// across every node, unless the Bot sets its own (issue #731; the Bot's
	// limit, BotDispatchesDefault, until 2026-11-17). The owner's Runs without
	// a Bot are one more group with this guarantee (inferred: no reference has
	// that case). From: Kueue's nominalQuota (clusterqueue_types.go:318-329),
	// YARN's capacity; 4 the owner's, 2026-11-16.
	BotGuaranteeDefault = 4
	// MaxDispatchesLimit bounds a node's optional cap and a Bot's guarantee, as
	// the client API bounds a new node's (api/openapi.yaml, NewNode).
	MaxDispatchesLimit = 64
	// Automatic VPA Initial resource sizing constants (issue #2287).
	// From Kubernetes Vertical Pod Autoscaler (VPA):
	//   - VPASafetyMarginFraction: SafetyMarginFraction = 0.15 (pkg/recommender/config/config.go:127,
	//     pkg/recommender/logic/estimator.go:114-125).
	//   - VPARequestPercentile: what a worker is placed by, its series' typical use (issue #2700). VPA's own
	//     percentiles are lowerBound 0.5, target 0.9 and upperBound 0.95 (pkg/recommender/config/config.go:130-136);
	//     0.6 is the replay's result: of the candidates p50, p60, p70 and p90 over the 8 days of Dispatches to
	//     2026-12-13, it is the densest whose summed peaks never crossed a node's slice at the real load (#2700, PR).
	//   - VPACeilingPercentile: each worker's own memory ceiling, its series' high mark, VPA's upperBound percentile
	//     UpperBoundMemoryPercentile = 0.95 (config.go:136), with the same safety margin (logic/recommender.go:146-148),
	//     sent only above the node's default (nodeproto.DefaultScopeMemory), as Nomad sets a task's memory_max apart
	//     from the memory it is placed by (scheduler/feasible/rank.go:380-399, drivers/shared/executor/utils.go:182-196).
	//   - VPAHistoryWindow: 8 days (DefaultMemoryAggregationIntervalCount = 8 * 24h,
	//     pkg/recommender/model/aggregations_config.go:67-70,85-87; HistoryLength = "8d", config.go:146).
	//   - VPADecayHalfLife: 24h (DefaultMemoryHistogramDecayHalfLife = DefaultCPUHistogramDecayHalfLife = 24h,
	//     pkg/recommender/model/aggregations_config.go:74,77; decaying_histogram.go:37,119).
	//   - VPAOOMBumpUpRatio / VPAOOMMinBumpUpBytes: 1.2x, min +100 MiB (DefaultOOMBumpUpRatio = 1.2,
	//     DefaultOOMMinBumpUp = 100 MiB, aggregations_config.go:79-81, model/container.go:206-231).
	//   - VPAMinCPUMillis / VPAMinMemoryBytes: cold-start & lower floor (PodMinCPUMillicores = 25,
	//     PodMinMemoryMb = 250, config.go:128-129, logic/recommender.go:86-98, logic/estimator.go:207-223,
	//     util/histogram.go:160-163).
	//   - VPAMaxCPUMillis / VPAMaxMemoryBytes: hard upper ceiling (inferred; VPA global MaxAllowed capping,
	//     pkg/recommender/routines/capping_post_processor.go:27-49) so a single worker cannot starve nodes.
	VPASafetyMarginFraction = 0.15
	VPARequestPercentile    = 0.6
	VPACeilingPercentile    = 0.95
	VPAHistoryWindow        = 8 * 24 * time.Hour
	VPADecayHalfLife        = 24 * time.Hour
	VPAOOMBumpUpRatio       = 1.2
	VPAOOMMinBumpUpBytes    = 100 << 20
	VPAMinCPUMillis         = 25
	VPAMinMemoryBytes       = 250 << 20
	VPAMaxCPUMillis         = 8000
	VPAMaxMemoryBytes       = 16 << 30
	// NodeOfflineAfter: a node not heard from for this long is not connected
	// (Omnara, docs/agents/failure-handling.mdx).
	NodeOfflineAfter = 30 * time.Second
	// ScheduleEvery: the scheduler's pass when nothing wakes it (Orca DEFAULT_POLL_MS).
	ScheduleEvery = 2 * time.Second
	// NodeMemoryFloor: a node whose fresh stats show less memory available
	// than this takes no new Conversation (issue #731). From the kubelet's hard
	// eviction threshold memory.available < 100Mi, which taints the node
	// memory-pressure:NoSchedule (kubelet/eviction/defaults_linux.go:22-27);
	// 1 GiB, room for one worker CLI and its build, the owner's, 2026-11-17.
	NodeMemoryFloor = 1 << 30
	// LoadCPUThreshold and LoadMemoryThreshold, in percent: a node takes a new worker only while its measured load,
	// the estimates of what was placed on it since, and the new worker's estimate stay within these shares of its
	// allocatable CPU and memory (issue #2287 part 5). From Koordinator's LoadAware defaultUsageThresholds
	// (pkg/scheduler/apis/config/v1/defaults.go:40-43), checked as its filterNodeUsage does
	// (pkg/scheduler/plugins/loadaware/load_aware.go:316-344).
	LoadCPUThreshold    = 65
	LoadMemoryThreshold = 95
	// EstimateCPUPercent and EstimateMemoryPercent: a worker its node has not measured yet counts at its request times
	// these. From Koordinator's defaultEstimatedScalingFactors (defaults.go:45-48), applied to a pod's request
	// (loadaware/estimator/default_estimator.go:86-116).
	EstimateCPUPercent    = 85
	EstimateMemoryPercent = 70
	// NodeStatsExpire: a node whose last stats are this old takes no new worker, though it is connected. From
	// Koordinator's defaultNodeMetricExpirationSeconds (defaults.go:33), refused as isNodeMetricExpired
	// (loadaware/helper.go:35-39, load_aware.go:200-204).
	NodeStatsExpire = 180 * time.Second
	// StatsWindow: placement averages a node's heartbeats of this long, so one spike does not decide, and counts a
	// worker made within this long before the node's last stats at its estimate. From koordlet, which reports a
	// node's usage averaged over a window (statesinformer/impl/states_nodemetric.go:339-352) every 60 s
	// (states_nodemetric.go:67), and the scheduler, which estimates a pod placed within that report interval
	// (loadaware/pod_assign_cache.go:638-642); Trimaran reads a node's Average likewise
	// (scheduler-plugins pkg/trimaran/targetloadpacking/targetloadpacking.go:131-160).
	StatsWindow = 60 * time.Second
	// UnplaceableAfter: a ready Task with no node or account for this long is
	// escalated (inferred).
	UnplaceableAfter = 5 * time.Minute
	// TellBlockedEvery is how often the control plane looks for blocked work to push to the owner. The waits before a
	// push are the owner's (2026-12-27, issue #3023): a chat whose turn ended in an error, a Task that cannot start
	// (UnplaceableAfter), and work that stands still, stalled, at the review limit or finished and held.
	TellBlockedEvery    = time.Minute
	TellFailedTurnAfter = 10 * time.Minute
	TellHeldAfter       = 60 * time.Minute
	// TellFinishedAgain: finished pull requests still held are told of again only with a new one, and not before.
	TellFinishedAgain = 24 * time.Hour
	// blockedTurnWindow bounds how far back failed turns are looked for (inferred).
	blockedTurnWindow = 7 * 24 * time.Hour
	// heldRequestFresh is how old the last read of a pull request may be for it to be told of: more than
	// lookupRetryAfter, after which a read that failed is tried again (inferred).
	heldRequestFresh = 15 * time.Minute
	// EntryFullWait: how long a ready Task waits for a slot on a chain entry whose accounts are only busy with other
	// workers, each at agyWorkersPerAccount, before it goes down its chain as a rate-limited entry does (issue #2067).
	// From 9router-go's bounded wait for an Antigravity account's slot, antigravityQueueWait = 2 * time.Minute, after
	// which the request fails over to the combo's next model (internal/handlers/chat/antigravity_connlimit.go:31-33).
	EntryFullWait = 2 * time.Minute
	// AccountCoolingAlert: a rate limit this long, with every other account of
	// the runtime also cooling, is escalated (inferred).
	AccountCoolingAlert = time.Hour
)

// backoff is the wait before the n-th retry; r is a random number in [0, 1).
func backoff(n int, r float64) time.Duration {
	d := BackoffBase
	for i := 1; i < n && d < BackoffMax; i++ {
		d *= 2
	}

	d = min(d, BackoffMax)

	return time.Duration(float64(d) * (1 - BackoffJitter + 2*BackoffJitter*r))
}
