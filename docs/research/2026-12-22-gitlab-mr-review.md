# GitLab merge request review: ours and others

2026-12-22. Research only. "Inference" marks what was not read in code or docs.

## Today
- `queueVerdictStatus` returns before queueing when the status is off (`internal/controlplane/orchestration/reviewstatus.go:112`); GitLab defaults to off (`:80`, `hosts.go:280`).
- `postReviewComments` also returns for every kind but GitHub (`reviewstatus.go`, same file). Comment posting is wired to the GitHub App alone (`internal/controlplane/pullrequests/pullrequests.go:195`).
- So two things couple comments to the status: a GitHub repository with the status off gets no comments either.
- Verdicts and the findings ledger are still recorded (`reviewfindings.go`), so dedup and fixed/withdrawn states already exist for GitLab.
- A merge request no worker made is not reviewed on GitLab: outside review starts from GitHub deliveries (`reviewgate.go:130`). Inference from reading the callers.
- The status stays off (owner, 2026-12-07, #2265). Nothing here turns it on.

## Table

| | Summary | Line comments and off-diff | Suggestions | Resolve / no repeat | Push, commands, replies |
|---|---|---|---|---|---|
| **Our GitHub** | one, edited in place | new side only; off-diff stays in summary | none | replies and resolves own threads nobody else wrote in; ledger ids | re-review on push; @mention goes to the Inbox |
| **Our GitLab** | none | none | none | ledger only, invisible | re-review and fix rounds on worker MRs; polled each minute |
| **pr-agent** | persistent note (optionally a thread) | discussions with diff SHAs; off-diff falls back to a file thread, then a note | `suggestion:-0+N` | resolving outdated or fixed threads is opt-in; skips threads with others' notes | push re-review opt-in; `/` commands, `/ask`; webhook |
| **reviewdog** | none | discussions; off-diff skipped | yes | resolves its threads no longer reported; fingerprint | runs per CI job; no commands |
| **Kodus** | note, edited | discussions, multi-line `line_range` | not checked | resolves implemented suggestions | webhook push and `@kody` |
| **Open Code Review** | sticky note | discussions; off-diff (400) goes to summary | `suggestion:-N+0` | overlap dedup opt-in; saw no resolving | CI job |
| **CodeRabbit** | summary comment | inline | not checked for GitLab | resolves "Addressed in commit" | each push, pauses after 5; `@coderabbitai`; webhook |
| **GitLab Duo flow** | summary | inline threads | not checked | never replies or resolves; does not repeat its own threads | push re-review optional; mention or assign |

| | Identity | Blocking without an external status | Noise | Per repository |
|---|---|---|---|---|
| **Our GitHub** | App bot | none besides the required status | every finding inline, P3 included; 3 rounds | status switch |
| **Our GitLab** | the Connection's token | none | none | none |
| **pr-agent** | user with a PAT, `api`; Reporter can comment | opt-in auto-approval; optional commit status | `num_max_findings` 6 | `.pr_agent.toml` |
| **reviewdog** | PAT, `api` | project's thread rule | diff filter | CI file |
| **Kodus** | token with `api` | approve; "request changes" is unapprove plus a thread | severity filter, ignored paths | product settings |
| **Open Code Review** | project access token, `api` | thread rule; optional failing job | severity or category routed to summary | CI variables |
| **CodeRabbit** | service account or group token, Developer, `api` or fine-grained | opt-in approvals; open threads withhold approval | quiet/chill/assertive profile, path filters | `.coderabbit.yaml` |
| **Duo** | `@GitLabDuo` | approve (does not count toward required) or request changes, beta | review instructions | group/project setting |

**Our other references**
- **Omnara:** nothing for GitLab review (`git grep -i gitlab`: a Go dependency and one credential test).
- **OpenClaw:** nothing for merge request review.
- **Hermes:** receives GitLab webhooks, but the only code-host delivery is `github_comment` (`webhook-github-pr-review.md:264,268`; `gateway/platforms/webhook.py:1131-1155`).
- **Coder:** reads merge request status, approvals and diff (`coderd/externalauth/gitprovider/gitlab.go:82,228`); posts no review.
- **omnigent:** reads notes; `create_comment` raises "not supported" (`runner/git_providers/gitlab.py:700`). Its policy asks before API text containing GitLab quick actions (`policies/builtins/gitlab.py:785`).
- **opencode:** a CI component and Duo mentions using `glab` (`gitlab.mdx:50,87-92`); no review-publishing logic.
- **Orca:** a person's UI: note, inline discussion, resolve (`merge-request-review-mutations.ts:22,80,163`).
- **t3code:** a person's review: discussions with `base/start/head_sha`, `old_line`/`new_line`, then note and approve with `sha` (`GitLabPullRequestCli.ts:735-739,3066-3193`).

## GitLab facts that shape the design
- Open threads block only with "All threads must be resolved"; single comments never block. An optional project setting auto-resolves threads that a push outdates. [Merge requests](https://docs.gitlab.com/user/project/merge_requests/)
- Free-tier approvals are optional and do not block ([approvals](https://docs.gitlab.com/user/project/merge_requests/approvals/)). A blocking "request changes" is Premium or Ultimate ([reviews](https://docs.gitlab.com/user/project/merge_requests/reviews/)).
- Resolving a thread needs Developer, or being the change's author ([Discussions API](https://docs.gitlab.com/api/discussions/)).
- A position needs `base_sha`, `start_sha`, `head_sha` of the reviewed version (Open Code Review `post_review.py:997`; Kodus `gitlab.service.ts:2964`). reviewdog uses the target branch head for both base and start (`gitlab_mr_discussion.go:161-163`); do not copy that.
- Added line: `new_line`. Deleted: `old_line`. Unchanged context: both (t3code `:735-739`). Our `diffLines` tracks only the new side, so GitLab also needs the old line number (Open Code Review `build_new_line_positions:693`).
- pr-agent filters off-diff draft notes because GitLab accepts them and fails later (`_create_suggestion_note`).

## What to learn, in order of value
1. **Separate switch for comments**, off by default on GitLab. From: CodeRabbit keeps `commit_status` separate from reviewing.
2. **One summary note found by a hidden marker and edited**, as a plain note. From: our GitHub; Open Code Review; Kodus (status and summary "must not open resolvable threads").
3. **Threads only for blocking findings (P0/P1); the rest listed in the summary.** From: CodeRabbit quiet profile; Open Code Review severity routing. This differs from our GitHub, where #2503 dropped "P3 in summary only" because editing lost the text. So the GitLab summary must list every still-open non-blocking finding from the ledger in each edit (inference).
4. **Reply and resolve only our own untouched threads**, on the reviewer's "fixed" or "withdrawn". From: our `threads.go:93`; pr-agent `_eligible_own_inline_thread`.
5. **Neutralize @mentions and line-start `/` quick actions** in model text. From: pr-agent `neutralize_gitlab_mentions`; omnigent policy.
6. **A bot identity**: project or group access token, or a service account; Developer, `api`. From: CodeRabbit; Open Code Review.
7. **Find own notes by author id and marker.** From: pr-agent; with a personal token the author alone cannot tell a person's comments from ours.
8. **Publish one review as one batch** (draft notes, then publish) to limit mail. From: pr-agent `publish_code_suggestions_as_review`; GitLab "submit a review" sends one email. Our GitHub already posts one review.

## Test of the first idea
The idea holds only with these limits:
- **Blocking:** with the thread rule on, P0/P1 threads block until fixed or resolved by a person. That is the normal GitLab way, but it can block DevOps again as the status did. Read the vmap-cdp setting first and tell its people. After 3 rounds, open threads stay until a person acts.
- **Unlike the status**, a person can resolve a thread and merge, with no empty commits.
- **Noise:** only worker-made merge requests get comments (see Today), but everyone participating in them is notified. No P2/P3 threads.
- **Wording:** our summary posts the reviewer's whole result (`reviewcomments.go`, `cutText(result, …)`), which by `deploy/profiles/reviewer.yaml` includes `Evidence:`, merge state and every command run. That is internal and too long for colleagues. For GitLab: say it is an automated review, give the head, a plain result and the findings; no Task logs or ids in visible text. Use the team's language. Never write that it blocks. Check that secret masking covers this path (I saw no masking in `reviewcomments.go` or `githubapp/review.go`).

## Leave out, and why
- **External commit status:** the owner turned it off.
- **Approve / unapprove / request changes:** a second blocking channel; optional on Free, Premium to block.
- **Webhooks:** posting needs none; the minute poll already follows the MR.
- **Comment commands and answering replies:** need reading notes, permission checks and a loop guard; no need shown.
- **Suggestions, first version:** our findings are prose with `path:line`, not replacement code.
- **Summary written into the MR description** (CodeRabbit, pr-agent): edits the author's text.
- **Auto-resolving on "line changed"** (pr-agent, reviewdog): weaker than the reviewer checking the code.
- **Reviewing MRs no worker made:** a wider scope that would bring comments to colleagues' MRs.

## Reverse gaps: what others have and our GitHub review lacks
- Suggestions the author can apply (pr-agent, reviewdog, Open Code Review).
- A noise dial: finding cap or severity routing (pr-agent, CodeRabbit, Open Code Review).
- A person's thread resolution or reply changes later reviews (pr-agent skips findings someone else resolved; Duo accepts a reply). Our ledger changes only from the reviewer's result.
- Re-review by comment (pr-agent `/review`, CodeRabbit). Ours goes to the Inbox.
- Multi-line comment ranges (Kodus, t3code).
- A comments switch separate from the status (CodeRabbit).

## Recommendation for the owner
Build "summary plus P0/P1 threads plus resolve" for GitLab, behind its own per-repository switch, off by default, enabled for vmap-cdp after its merge-thread setting and token identity are checked. From: CodeRabbit (separate switch, severity filter), our GitHub review (summary, ledger), pr-agent (only own untouched threads).

---

## Sources (for the PR body)

| Source | Read at |
|---|---|
| github.com/qodo-ai/pr-agent | b35091629675 |
| github.com/reviewdog/reviewdog | a9a4739508e0 |
| github.com/kodustech/kodus-ai (AGPL: read, do not copy) | 35a5d2f2c623 |
| github.com/alibaba/open-code-review | b4f617a60f22 |
| omnara-ai/omnara | b125b530be0c |
| openclaw/openclaw | 6bf752de7186 |
| NousResearch/hermes-agent | ed275542fa4b |
| coder/coder | 5511e89b133a |
| omnigent-ai/omnigent | 8154ff57cc09 |
| anomalyco/opencode | d49e7fa4a1e2 |
| stablyai/orca | d79403dedae6 |
| pingdotgg/t3code | 9a810ecc7ccc |
| CodeRabbit docs: [GitLab](https://docs.coderabbit.ai/platforms/gitlab-com), [after a push](https://docs.coderabbit.ai/guides/code-review-overview), [when reviews run](https://docs.coderabbit.ai/pr-reviews/when-reviews-run), [commands](https://docs.coderabbit.ai/reference/review-commands), [approvals](https://docs.coderabbit.ai/pr-reviews/automatic-approvals), [status check](https://docs.coderabbit.ai/pr-reviews/status-check) | 2026-12-22/23 |
| GitLab docs: [Duo Code Review flow](https://docs.gitlab.com/user/duo_agent_platform/flows/foundational_flows/code_review/), [Duo in MRs](https://docs.gitlab.com/user/project/merge_requests/duo_in_merge_requests/), [suggestions](https://docs.gitlab.com/user/project/merge_requests/reviews/suggestions/), and the pages linked above | 2026-12-22/23 |

## Verification (for the PR body)
- Read our code on `main` at 91fec150e (`git rev-parse origin/main` after a fetch), and issue #2265 with `gh api`.
- Shallow-cloned the twelve repositories above into `$TMPDIR`; used `git grep`, `grep` and `sed`. Removed the clones afterwards.
- Ran no tests and no reviewer. Posted nothing on GitLab or GitHub. Had no GitLab access.
- The file is not in `docs/research/README.md`'s index, because the task limits the PR to one file.
