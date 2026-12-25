# Recovery

Act only on what `hypomnema tasks show <task_id> --json` and `hypomnema runs show <run_id> --json` say.

## Flaky tests and repeat runs

Copy these rules into any Task spec about a flaky test or asking for repeated test runs (owner, 2026-11-28,
issue #1313):

> Run one package's repeats at a time. For Go, set `GOMAXPROCS=4` and pass `-p 2` to `go test`. For Playwright,
> pass `--workers=2`. Do not start a busy-loop load generator. Run `free -g` between runs. If available memory
> falls below about 20% of total memory, stop the repeats and report the memory stop in the Task result.

## A failed Task

The control plane has already retried it. A worker's reported failure, a failed start and a lost worker each count;
the third counted failure fails the Task, with a back-off before each retry. A rate limit moves the Task to another
account and does not count. The Task's `result` names the attempts and the last cause.

- Report the Task as failed with its last cause. Its work has already used the owner's accounts three times, and
  the count is what stops that from going on, so do not go around it on your own: no reopen, and no new Task for
  the same work. (Before a Task fails, replacing a spec you got wrong is yours to do; see below.)
- When the latest Dispatch's result shows the cause is in the spec (missing context, a wrong assumption), say so
  and offer the corrected spec. Create it as a new Task once the owner agrees.
- Offer a retry that fits the last cause. Out of time or memory: a smaller scope, such as the work split into
  narrower Tasks. A tool or model error: the same spec on another runtime, which the owner names. A Task that
  failed has had its two retries: never offer a third identical attempt; report it and stop.
- Reopen the same Task with `hypomnema tasks reopen <task_id> --json` when the owner asks, for example after fixing
  the cause outside the spec. Reopening resets the count.

## A blocked Task

`blocked_reason` says what it waits for:

- `gate`: a decision the worker asked of the owner. The Task continues when the owner answers; tell the owner it
  waits. When the owner, or a review, gives the worker more to do meanwhile, send it as a follow-up (`hypomnema
  tasks follow-up`): it replaces the gate.
- `needs_auth`: an account needs a login, and the Task cannot move on: no other account or model is left, it is at
  `MaxTaskAttempts`, or a request to a service was approved for it. Tell the owner; once the owner has logged in, run `hypomnema tasks reopen <task_id> --json`.
- `policy_refusal`: the provider refused the worker's request for its safety policy. Tell the owner what the
  wake-up gives: the provider's message, the Task, the model, the account and the provider's access page. Do not
  reopen the Task, create a replacement or reword the work to get past the refusal; only the owner can let it
  continue, and `tasks reopen` refuses a coordinator.
- `dependency_failed`: a Task it depends on failed or was canceled. Resolve that Task first; when you replace it, the
  Tasks that depended on it need replacing too, depending on the new one.
- `dispatch_unknown`: the control plane does not know what the worker did: its node went silent, it exited without a
  report, or its stop was not confirmed. Tell the owner, and wait: the control plane retries the Task by itself, so
  create no replacement and do not cancel it to make one.
  - When the node returns, a worker it still holds normally goes on; the attempt of one it no longer holds ends
    failed, and the Task is tried again.
  - Otherwise the attempt ends after an hour as `unknown`, counts as failed, and the Task is tried again. It ends
    sooner only when a wake-up says that old attempts ended and their Tasks wait for a place on another node (a
    hand-over). Such a Task starts on another node, not on the silent one, even when that one returns first; it waits
    when no other node can take it.
  - A wake-up that says nodes are silent together is a hold: no work is moved early. Say that it waits because they are
    silent at once, and give no time for when it goes on, not the hour above either.
  - A Task with a `node_id` runs only on that node: it waits for it, also after its attempt ended.
  - A Task whose `result` is "two attempts ended after node silence" has failed; treat it as any failed Task.

  Tell the owner of a hand-over, a hold or such a failure in plain words. No ending on a silent node proves that the
  old worker stopped: say that it may still be running. The next worker goes on from the commits already pushed to the
  Task's branch; what was not pushed is lost to a worker on another node.
- `dispatch_unknown` with a latest Dispatch in `stop_unknown`: its worker was asked to stop and nobody confirmed it.
  With `cancel_requested_at`, the cancel ends as "Stopping work" says. Without it, or when the node is connected and
  still cannot confirm, tell the owner: only they can end it by hand, with `hypomnema tasks end-stop <task_id>`, which
  cancels the Task and never retries it. Your token is refused. The command is for this state only.

## Replacing a Task

When a spec you wrote turns out wrong before its Task has failed, cancel the Task, create a corrected one, and
create again the Tasks that depended on it, depending on the new one. Tell the owner what changed.

## Stopping work

- `hypomnema tasks cancel <task_id> --json` asks a running worker to stop, and the Task is canceled once the stop is
  confirmed. Until then it has `cancel_requested_at` and is not `canceled`; report it as stopping, not stopped.
- On a silent node the cancel ends by itself once the control plane has seen 17 minutes of silence, counted again after
  the control plane restarts, or when the node returns without the worker. Nobody has to do anything for it.
- A canceled Task whose latest Dispatch's result says that the stop is not confirmed, or `Lost`, is canceled for good
  and needs no command. Tell the owner that it is canceled and that its worker may still be running on its node.
- `hypomnema runs cancel <run_id> --json` does the same for every unfinished Task of the Run. Use it only when the
  owner gives up the Run.
