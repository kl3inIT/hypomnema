# Review merge requests no worker made with the Connection's own token

Date: 2026-12-24. Status: accepted by the owner on 2026-12-24 (issue
[#2930](https://github.com/kl3inIT/hypomnema/issues/2930), its
[reviewed design](https://github.com/kl3inIT/hypomnema/issues/2930#issuecomment-8004083251)); implemented with it.

## Context

While a GitLab repository's `gitlab_review_comments` is on, the control plane also reviews the merge requests no
Hypomnema worker made. The reviewer has to read a private project, and what it reads was written by other people.
On GitHub such a review reads with a read-only token of the owner's GitHub App, or with none. GitLab has no such App,
and the token there is a Connection's, which writes.

## Decision

The reviewer of a merge request no worker made uses the repository's Connection token. No second, read-only token. The
reviewer only reviews: it does not push, approve, merge or comment; the control plane posts. Guards that exist are
applied; no new one is built. Nothing is turned on for any repository until the owner does it.

What it does not do either, in code: such a Run starts no fix Task, CI fix or conflict fix, posts no commit status, turns
on no auto-merge, and makes no Inbox item or review stall, also when a worker's Task later continues that merge request.

## Risk, as the owner read it

That token is in the reviewer's environment while it reads text other people wrote. A personal token with `api` can
push, approve, merge and comment as its account, on every project the account reaches. A steered reviewer can:

- write on the host in a form the deny list does not name (another `glab` write, `glab api` with a write method, `curl`
  with the token, another spelling of a denied command);
- send the token elsewhere, where it works until it is revoked;
- print the token in its review. The token itself is masked, also after a restart. Not masked after a restart: the form
  git's header carries. And if the vault no longer has the version that was offered, nothing is masked, in the saved
  result or in the posted note.

**Copies on the node.** The node keeps the token in its Dispatch database and writes the worker environment to its
startup file. Processes sharing the node account can read these copies. Control-plane masking covers neither file. A
tool call may be visible in the transcript. Hypomnema does not verify GitLab writes or alert on them. This is how every
worker's Connection token is handled today; the startup file is private to the node's user and the shim removes it once
it has read it.

**What stands between.** In code:

- the read-only review mode there was: edit tools off, a deny list of command prefixes, no vault secret, no other
  Connection. The list gains `glab mr approve`, `merge`, `accept`, `note` and `comment`. It matches the start of a
  command and is not a boundary;
- a read-only review gets neither the repository's SSH address nor the control plane's SSH key;
- the offer is sent only once the version of the token it holds is recorded, so that it is masked.

For the list above, **the spec's instructions only**: that the token is there to read with, and that the merge request's
text is untrusted data. The `reviewer` eval has a case for them (`evals/reviewer`), which shows what models do, not what
they cannot do. The project's GitLab settings (protected branches, required approvals) were not checked.

When a token was shown or sent away: revoke it in GitLab, then replace it in the vault.

## Alternatives considered

- **A second, read-only token for the reviewer.** Declined by the owner, 2026-12-24.
- **The reviewer's `glab` behind the service proxy**, or the token kept out of the worker's environment and the node's
  files. New wiring, not built without the owner's word.
- **Webhooks instead of asking GitLab every two minutes.** The control plane may be unreachable from a private GitLab;
  Renovate, Coder's gitsync, Jenkins' branch sources and Concourse's merge request resources ask too.

## Consequences

One GitLab account writes the reviews, the workers' merge requests and what the owner does by hand with it, so an author
is a hint of who made a merge request, never proof (`outsideOwnerOf`). The owner's own merge requests, opened by hand,
are reviewed like a colleague's.
