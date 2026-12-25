import { expect, test } from "vitest"

import {
  bodyOf,
  fingerprints,
  formOf,
  hostOf,
  outsideReviewLines,
  repoRef,
  repoSchema,
  sshHostOf,
  sshKeysPage,
} from "./repositories"

const hostKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIB8TL1wZn5vEveB+nHTVCX490uF9kH8g6jcBT6BgFep8"

// The fingerprints are what `ssh-keygen -lf` prints for the same keys.
test("a host key's fingerprint is the one ssh-keygen prints", async () => {
  expect(await fingerprints(hostKey)).toEqual([
    { type: "ED25519", fingerprint: "SHA256:Ls1IQVqyE39d8qi/ZFNrZbP7SsHmSqWVrJiVjUjpJ/M" },
  ])
  // As ssh-keyscan prints them: a comment, then the host before each key.
  expect(
    await fingerprints(
      `# 167.254.68.172:222 SSH-2.0-OpenSSH_9.6\n[167.254.68.172]:222 ${hostKey}\n`,
    ),
  ).toHaveLength(1)
  expect(await fingerprints("")).toEqual([])
  expect(await fingerprints("ssh-ed25519 not*base64")).toEqual([])
  expect(await fingerprints("not a key")).toEqual([])
})

test("an SSH address is shortened to its host and port", () => {
  expect(sshHostOf("ssh://git@167.254.68.172:222/mobility/platform.git")).toBe("167.254.68.172:222")
  expect(sshHostOf("git@gitlab.company.example:team/app.git")).toBe("gitlab.company.example")
})

test("a host's SSH keys page is its product's", () => {
  expect(sshKeysPage("github.com", "github")).toBe("https://github.com/settings/keys")
  expect(sshKeysPage("git.company.example", "gitlab")).toBe(
    "https://git.company.example/-/user_settings/ssh_keys",
  )
})

// Over HTTPS the SSH fields are neither checked nor sent; over SSH both are needed.
test("the SSH address and host key are asked for only over SSH", () => {
  const https = { ...formOf(), repo: "owner/app", name: "app", sshUrl: "typed then left" }
  expect(repoSchema.safeParse(https).success).toBe(true)
  expect(bodyOf(https)).toEqual({ repo: "owner/app", merge_outside_on_correct: false })

  const ssh = { ...https, over: "ssh" as const, sshUrl: "https://host/x.git" }
  const errors = repoSchema.safeParse(ssh).error?.issues.map((issue) => issue.path[0])
  expect(errors).toEqual(["sshUrl", "sshHostKey"])

  const good = {
    ...ssh,
    sshUrl: "git@host:team/app.git",
    sshHostKey: hostKey,
    base: " main ",
  }
  expect(repoSchema.safeParse(good).success).toBe(true)
  expect(bodyOf(good, "work")).toEqual({
    repo: "owner/app",
    base: "main",
    connection: "work",
    ssh_url: "git@host:team/app.git",
    ssh_host_key: hostKey,
    merge_outside_on_correct: false,
  })
})

test("a registered repository is named again as the server took it", () => {
  const created_at = "2026-11-16T00:00:00Z"
  expect(repoRef({ host: "github.com", path: "owner/app" })).toBe("owner/app")
  expect(
    formOf({
      name: "app",
      host: "git.company.example",
      path: "team/app",
      review_status: false,
      merge_outside_on_correct: false,
      gitlab_review_comments: true,
      created_at,
    }),
  ).toEqual({
    repo: "https://git.company.example/team/app",
    name: "app",
    base: "",
    over: "https",
    sshUrl: "",
    sshHostKey: "",
    reviewStatus: "off",
    mergeOutside: "off",
    gitlabComments: "on",
  })
  expect(
    bodyOf(
      formOf({
        name: "app",
        host: "git.company.example",
        path: "team/app",
        review_status: true,
        merge_outside_on_correct: true,
        gitlab_review_comments: true,
        created_at,
      }),
    ),
  ).toEqual({
    repo: "https://git.company.example/team/app",
    review_status: true,
    merge_outside_on_correct: true,
  })
})

test("the GitLab review comments are sent only for a repository on GitLab", () => {
  const form = {
    ...formOf(),
    repo: "https://git.company.example/team/app",
    gitlabComments: "on" as const,
  }
  expect(bodyOf(form, undefined, true)).toMatchObject({ gitlab_review_comments: true })
  expect(bodyOf(form)).not.toHaveProperty("gitlab_review_comments")
})

test("a typed repository names its host once it is one", () => {
  expect(hostOf(" owner/app ")).toBe("github.com")
  expect(hostOf("https://Git.Company.example/team/app.git")).toBe("git.company.example")
  expect(hostOf("https://git.company.example")).toBeUndefined()
  expect(hostOf("own")).toBeUndefined()
})

// Scenario (issue #2930): the row says what the automatic review waits for, counted, and marks what fails.
test("the automatic review of merge requests is said in words", () => {
  const now = Date.parse("2026-12-24T09:00:00Z")
  const none = { initializing: false, waiting_quiet: 0, waiting_capacity: 0, stopped: 0 }

  expect(outsideReviewLines(none, now)).toEqual([{ text: "Automatic reviews on" }])
  expect(
    outsideReviewLines(
      {
        ...none,
        waiting_quiet: 1,
        waiting_capacity: 2,
        stopped: 1,
        last_note: "posted",
        last_note_at: "2026-12-24T08:55:00Z",
      },
      now,
    ),
  ).toEqual([
    { text: "Automatic reviews on" },
    { text: "1 waits until no new push comes" },
    { text: "2 wait for a free place" },
    { text: "1 had its last automatic review" },
    { text: "Last note was posted (5m ago)", failed: false },
  ])
  expect(
    outsideReviewLines(
      {
        ...none,
        initializing: true,
        last_note: "refused",
        last_note_error: "HTTP 403",
        error: "git.company.example answered HTTP 401",
        error_at: "2026-12-24T07:00:00Z",
      },
      now,
    ),
  ).toEqual([
    { text: "Automatic reviews start once the merge requests are listed" },
    { text: "Last note was refused by GitLab: HTTP 403", failed: true },
    {
      text: "Merge requests cannot be listed (first failed 2h ago): git.company.example answered HTTP 401",
      failed: true,
    },
  ])
})
