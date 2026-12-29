import { readFile } from "node:fs/promises"
import { createServer, get } from "node:http"

import { expect, test, type Page } from "@playwright/test"

import { shot } from "./shot.js"

// The Meetings pages (issues #721, #747), built, against a fake client API, on a phone and a desktop: the list
// grouped by day, the upload dialog, a meeting's page with its player, notes and transcript, the speaker picker, a
// word fixed in the transcript, the meetings' settings behind the gear (issue #1121: the dictionary
// and the notes model, Settings' group Meetings until then) and the way back from Settings. The notes have no format to pick: they are sectioned by topic (issue #771).

// Recording live (issue #820) uses the browser's microphone, which Chromium fakes with a tone, granted without asking;
// a page's launch options are the file's, as each forces its own browser.
test.use({
  permissions: ["microphone"],
  launchOptions: {
    args: [
      "--use-fake-ui-for-media-stream",
      "--use-fake-device-for-media-stream",
      "--autoplay-policy=no-user-gesture-required",
    ],
  },
})

function at(daysAgo: number, hour: number, minute = 0) {
  const d = new Date()
  d.setDate(d.getDate() - daysAgo)
  d.setHours(hour, minute, 0, 0)

  return d.toISOString()
}

type Speaker = {
  track: string
  owner: boolean
  label: string
  name: string
  named: boolean
  talk_ms: number
  share: number
}

function meeting(id: string, title: string, over: object = {}) {
  return {
    id,
    title,
    titled: true,
    people: [],
    file_name: `${id}.m4a`,
    media_type: "audio/wav",
    size: 1000,
    duration_ms: 42 * 60_000,
    state: "transcribed",
    source: "upload",
    kind: undefined as string | undefined,
    translate_to: undefined as string | undefined,
    provider: "soniox",
    model: "stt-async-v5",
    created_at: at(0, 9, 30),
    notes: {
      state: "ready",
      summary: "",
      sections: [],
      model: "claude-sonnet-4-6",
    },
    speakers: [] as Speaker[],
    actions: 0,
    open_actions: 0,
    ...over,
  }
}

const lines = [
  {
    n: 1,
    track: "file",
    start_ms: 12_000,
    end_ms: 19_000,
    speaker: "1",
    heard: "1",
    text: "Okay, let's start with the launch. Kai, where are we on the landing page?",
  },
  {
    n: 2,
    track: "file",
    start_ms: 20_000,
    end_ms: 64_000,
    speaker: "2",
    heard: "2",
    text: "The page is done on staging. Pricing is the only part missing; I will send the numbers on Wednesday.",
  },
  {
    n: 3,
    track: "file",
    start_ms: 65_000,
    end_ms: 80_000,
    speaker: "3",
    heard: "3",
    text: "Laura here. Let's ship it on Friday and add pricing next week.",
  },
  {
    n: 4,
    track: "file",
    start_ms: 724_000,
    end_ms: 740_000,
    speaker: "2",
    heard: "2",
    text: "Agreed, Friday it is.",
  },
  {
    n: 5,
    track: "file",
    start_ms: 741_000,
    end_ms: 746_000,
    speaker: "2",
    heard: "2",
    text: "I will check the old domain's redirects too.",
  },
]

function world() {
  const speakers: Speaker[] = [
    {
      track: "file",
      owner: false,
      label: "1",
      name: "You",
      named: true,
      talk_ms: 7_000,
      share: 0.09,
    },
    {
      track: "file",
      owner: false,
      label: "2",
      name: "Kai",
      named: true,
      talk_ms: 60_000,
      share: 0.73,
    },
    {
      track: "file",
      owner: false,
      label: "3",
      name: "Speaker 3",
      named: false,
      talk_ms: 15_000,
      share: 0.18,
    },
  ]
  const weekly = meeting("mtg_weekly", "Weekly sync with Kai", {
    people: ["Laura", "Kai"],
    speakers,
    actions: 3,
    open_actions: 2,
    notes: {
      state: "ready",
      model: "claude-sonnet-4-6",
      summary:
        "Kai and Laura reviewed the launch. The landing page ships Friday without pricing; pricing waits for Kai's numbers.",
      sections: [
        { title: "Progress summary", points: ["The landing page is done on staging."] },
        { title: "Milestones & status", points: [] },
        { title: "Top risks & mitigations", points: ["Pricing may slip past next week."] },
      ],
    },
  })
  const items = [
    {
      id: "mti_d1",
      kind: "decision",
      text: "The landing page goes live on Friday, without pricing.",
      done: false,
      quote: "Let's ship it on Friday",
      line: 3,
      start_ms: 65_000,
    },
    {
      id: "mti_a1",
      kind: "action",
      text: "Send the pricing numbers",
      owner: "Kai",
      owner_speaker: "2",
      due: "Wednesday",
      done: false,
      line: 2,
      start_ms: 20_000,
    },
    {
      id: "mti_a2",
      kind: "action",
      text: "Check the old domain's redirects",
      done: false,
      start_ms: 724_000,
      line: 4,
    },
    { id: "mti_a3", kind: "action", text: "Draft the launch email", owner: "Laura", done: true },
  ]

  return {
    meetings: [
      weekly,
      meeting("mtg_vmap", "VMAP review with Phụng", {
        created_at: at(0, 8, 0),
        duration_ms: 58 * 60_000,
        notes: { state: "writing", summary: "", sections: [] },
        speakers: [
          {
            track: "file",
            owner: false,
            label: "1",
            name: "Speaker 1",
            named: false,
            talk_ms: 1,
            share: 0.5,
          },
          {
            track: "file",
            owner: false,
            label: "2",
            name: "Speaker 2",
            named: false,
            talk_ms: 1,
            share: 0.5,
          },
        ],
      }),
      meeting("mtg_minh", "1:1 with Minh", {
        created_at: at(1, 16, 0),
        duration_ms: 28 * 60_000,
        actions: 2,
        open_actions: 0,
        speakers: [
          {
            track: "file",
            owner: false,
            label: "1",
            name: "You",
            named: true,
            talk_ms: 1,
            share: 0.4,
          },
          {
            track: "file",
            owner: false,
            label: "2",
            name: "Minh",
            named: true,
            talk_ms: 1,
            share: 0.6,
          },
        ],
      }),
      meeting("mtg_lost", "Client call, Nov 3", {
        created_at: at(14, 10, 0),
        state: "failed",
        duration_ms: 0,
        provider: undefined,
        failure:
          "No speech-to-text provider is set up. Add a Soniox or ElevenLabs key on Settings → Gateway → Audio, then upload the recording again.",
        notes: { state: "waiting", summary: "", sections: [] },
      }),
    ],
    items,
    notesModel: "",
    answerModel: "",
    userName: "",
    words: ["MapOps", "ĐKSD"],
  }
}

// silence is a second of silent WAV, so the player has a recording to load.
function silence() {
  const rate = 8000
  const data = Buffer.alloc(rate * 2)
  const head = Buffer.alloc(44)
  head.write("RIFF", 0)
  head.writeUInt32LE(36 + data.length, 4)
  head.write("WAVEfmt ", 8)
  head.writeUInt32LE(16, 16)
  head.writeUInt16LE(1, 20)
  head.writeUInt16LE(1, 22)
  head.writeUInt32LE(rate, 24)
  head.writeUInt32LE(rate * 2, 28)
  head.writeUInt16LE(2, 32)
  head.writeUInt16LE(16, 34)
  head.write("data", 36)
  head.writeUInt32LE(data.length, 40)

  return Buffer.concat([head, data])
}

type LeftOut = {
  memory: boolean
  all_notes: boolean
  all_meetings: boolean
  notes: string[]
  meetings: string[]
}

const nothingOut: LeftOut = {
  memory: false,
  all_notes: false,
  all_meetings: false,
  notes: [],
  meetings: [],
}

// madeUpSources is what the suggestions may read: a made-up person's notes and past meetings.
const madeUpSources = {
  notes: ["context/owner.md", "projects/falcon.md", "projects/website.md", "suppliers.md"].map(
    (path) => ({ path, updated_at: "2026-12-01T09:00:00Z" }),
  ),
  meetings: [
    [
      "mtg_p1",
      "Falcon launch planning with the design team and the agency",
      "2026-12-18T09:00:00Z",
    ],
    ["mtg_p2", "Budget review", "2026-12-11T09:00:00Z"],
    ["mtg_p3", "Interview: Robin Vale", "2026-12-04T09:00:00Z"],
    ["mtg_p4", "Supplier call", "2026-11-27T09:00:00Z"],
    ["mtg_p5", "Kickoff", "2026-11-20T09:00:00Z"],
  ].map(([id, title, created_at]) => ({ id, title, created_at })),
}

// more.stopWith makes each track's socket end at its first audio with that error, as the server ends a track whose
// provider cannot hear it.
// heardBy is the provider that hears each track of a meeting recorded live, which translates it when that is Soniox
// (issue #3006).
async function fakeServer(
  page: Page,
  more: { stopWith?: string; heardBy?: { mic: string; tab?: string } } = {},
) {
  const w = world()
  const calls: string[] = []
  // The lines of the meetings recorded live (issue #820), as the fake track sockets keep them.
  const live = new Map<string, ((typeof lines)[number] & { translation?: string })[]>()
  // The prep note and the suggestions of the meeting recorded live (issue #3006). A test writes the answer: the stream
  // tells the answers as they are, then ends, and the page opens it again.
  const copilot = {
    note: "",
    // What the suggestions may not read, as kept; whether saving it fails; and whether the names are answered, fail or
    // never come.
    leftOut: undefined as LeftOut | undefined,
    refuseLeftOut: false,
    sources: "ok" as "ok" | "fail" | "slow",
    refuse: false,
    // What a save and the stream of the answers wait for, when a test holds them.
    held: Promise.resolve(),
    hold() {
      let release = () => {}
      this.held = new Promise<void>((resolve) => (release = resolve))

      return release
    },
    // The bodies of the requests asked, pictures and all.
    asked: [] as { action: string; question?: string; picture?: string }[],
    // What was left out when each was asked: the server reads the choice as it is then.
    askedWithout: [] as (LeftOut | undefined)[],
    // Whether the next request is answered the answer being written, as one asked in another page.
    crossed: false,
    answers: [] as {
      id: string
      n: number
      action: string
      question?: string
      picture: boolean
      state: string
      text: string
      failure?: string
      created_at: string
    }[],
  }
  const settings = () => ({
    notes_model: w.notesModel,
    answer_model: w.answerModel,
    default_answer_model: "claude-subscription/claude-sonnet-5-6",
    user_name: w.userName,
  })
  const words = () => ({
    data: [
      ...w.words.map((word) => ({ word, from: "owner", sent: true })),
      { word: "Kai", from: "speaker", sent: true },
      { word: "coordinator", from: "bot", sent: true },
      { word: "hypomnema", from: "repository", sent: true },
    ],
    max_own: 100,
    max_sent: 100,
  })
  const detail = (id: string) => {
    const m = w.meetings.find((x) => x.id === id)!

    return {
      meeting: m,
      ...(m.source === "live" && copilot.note ? { prep_note: copilot.note } : {}),
      ...(m.source === "live" && copilot.leftOut ? { left_out: copilot.leftOut } : {}),
      lines: id === "mtg_weekly" ? lines : (live.get(id) ?? []),
      items: id === "mtg_weekly" ? w.items : [],
      suggestions:
        id === "mtg_weekly" && m.speakers.some((s) => s.label === "3" && !s.named)
          ? [{ track: "file", owner: false, label: "3", name: "Laura", line: 3 }]
          : [],
    }
  }
  await page.route("**/api/v1/**", async (route) => {
    const request = route.request()
    const url = new URL(request.url())
    const path = url.pathname.replace("/api/v1", "")
    const call = `${request.method()} ${path}`
    const json = (body: unknown, status = 200) =>
      route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) })

    if (call === "GET /meetings") {
      calls.push(`${call}?${url.searchParams}`)
      const q = (url.searchParams.get("q") ?? "").toLowerCase()

      return json({
        data: w.meetings.filter(
          (m) =>
            !q ||
            m.title.toLowerCase().includes(q) ||
            (m.id === "mtg_weekly" && lines.some((l) => l.text.toLowerCase().includes(q))),
        ),
      })
    }

    if (call === "POST /meetings") {
      calls.push(`${call}?${url.searchParams}`)
      const made = meeting("mtg_new", url.searchParams.get("title") || "standup-1711", {
        state: "transcribing",
        provider: undefined,
        created_at: new Date().toISOString(),
        duration_ms: 0,
        notes: {
          state: "waiting",
          summary: "",
          sections: [],
        },
        people: url.searchParams.getAll("people"),
      })
      w.meetings.unshift(made)

      return json(made, 201)
    }

    if (call === "POST /meetings/live") {
      const body = request.postDataJSON() as {
        kind: string
        language?: string
        people?: string[]
        translate_to?: string
        prep_note?: string
        left_out?: LeftOut
      }
      copilot.note = body.prep_note ?? ""
      copilot.leftOut = body.left_out
      const translated = body.translate_to ? ` to ${body.translate_to}` : ""
      calls.push(
        `${call} ${body.kind} ${body.language ?? "auto"} ${(body.people ?? []).join(",")}${translated}`,
      )
      const made = meeting(`mtg_live${w.meetings.length}`, "Meeting", {
        titled: false,
        state: "recording",
        source: "live",
        kind: body.kind,
        provider: undefined,
        file_name: "recording.wav",
        size: 0,
        created_at: new Date().toISOString(),
        duration_ms: 0,
        notes: { state: "waiting", summary: "", sections: [] },
        people: body.people ?? [],
        translate_to: body.translate_to,
      })
      w.meetings.unshift(made)

      return json(made, 201)
    }

    if (call === "GET /meeting-sources") {
      calls.push(call)
      if (copilot.sources === "slow") return
      if (copilot.sources === "fail")
        return json({ code: "internal", message: "The database is busy." }, 500)

      return json(madeUpSources)
    }

    if (path.endsWith("/left-out")) {
      const { left_out: body, was } = request.postDataJSON() as { left_out: LeftOut; was: LeftOut }
      calls.push(`${call} ${JSON.stringify(body)}`)
      await copilot.held
      if (copilot.refuseLeftOut)
        return json({ code: "internal", message: "The database is busy." }, 500)
      const kept = copilot.leftOut ?? nothingOut
      if (JSON.stringify(was) !== JSON.stringify(kept))
        return json({ code: "conflict", message: "What is left out was changed elsewhere." }, 409)
      copilot.leftOut = body

      return json(body)
    }

    if (path.endsWith("/prep-note")) {
      copilot.note = (request.postDataJSON() as { prep_note: string }).prep_note
      calls.push(`${call} ${copilot.note}`)
      await copilot.held

      return json({ prep_note: copilot.note })
    }

    if (request.method() === "POST" && path.endsWith("/answers")) {
      const body = request.postDataJSON() as (typeof copilot.asked)[number]
      calls.push(`${call} ${body.action}`)
      copilot.asked.push(body)
      copilot.askedWithout.push(copilot.leftOut)
      if (copilot.crossed) return json(copilot.answers.at(-1), 200)
      if (copilot.refuse) return json({ code: "internal", message: "The database is busy." }, 500)
      const answer = {
        id: `mta_${copilot.answers.length + 1}`,
        n: copilot.answers.length + 1,
        action: body.action,
        question: body.question,
        picture: body.picture !== undefined,
        state: "writing",
        text: "",
        created_at: new Date().toISOString(),
      }
      copilot.answers.push(answer)

      return json(answer, 201)
    }

    if (path.endsWith("/answers/stream")) {
      await copilot.held
      const frames = copilot.answers.map((a) => `event: answer\ndata: ${JSON.stringify(a)}\n\n`)

      return route.fulfill({
        status: 200,
        contentType: "text/event-stream",
        body: `${frames.join("")}event: ready\ndata: {}\n\n`,
      })
    }

    const tickets = path.match(/^\/meetings\/([^/]+)\/tickets$/)
    if (request.method() === "POST" && tickets) {
      const { track } = request.postDataJSON() as { track: string }
      calls.push(`${call} ${track}`)

      return json(
        { ticket: `tk-${track}-${calls.length}`, expires_at: new Date().toISOString() },
        201,
      )
    }

    const end = path.match(/^\/meetings\/([^/]+)\/end$/)
    if (request.method() === "POST" && end) {
      calls.push(call)
      const m = w.meetings.find((x) => x.id === end[1])!
      Object.assign(m, {
        state: "transcribed",
        provider: "soniox",
        duration_ms: Math.max(m.duration_ms, 4_000),
        size: 192_044,
        notes: { state: "writing", summary: "", sections: [] },
      })

      return json(m)
    }

    const recording = path.match(/^\/meetings\/([^/]+)\/recording$/)
    if (recording) {
      return route.fulfill({ status: 200, contentType: "audio/wav", body: silence() })
    }

    const speaker = path.match(/^\/meetings\/([^/]+)\/speakers\/([^/]+)$/)
    if (request.method() === "PUT" && speaker) {
      const { name } = request.postDataJSON() as { name: string }
      calls.push(`${call} ${name}`)
      const m = w.meetings.find((x) => x.id === speaker[1])!
      const other = m.speakers.find(
        (s) => s.name.toLowerCase() === name.toLowerCase() && s.label !== speaker[2],
      )
      if (other) {
        m.speakers = m.speakers.filter((s) => s.label !== speaker[2])
        other.share = 0.91
      } else {
        m.speakers = m.speakers.map((s) =>
          s.label === speaker[2] ? { ...s, name, named: true } : s,
        )
      }

      return json(detail(m.id))
    }

    const line = path.match(/^\/meetings\/([^/]+)\/lines\/(\d+)\/speaker$/)
    if (request.method() === "PUT" && line) {
      calls.push(`${call} ${(request.postDataJSON() as { name: string }).name}`)

      return json(detail(line[1]))
    }

    const item = path.match(/^\/meetings\/([^/]+)\/items\/([^/]+)$/)
    if (request.method() === "PATCH" && item) {
      const { done } = request.postDataJSON() as { done: boolean }
      calls.push(`${call} ${done}`)
      const it = w.items.find((i) => i.id === item[2])!
      it.done = done

      return json(it)
    }

    const notes = path.match(/^\/meetings\/([^/]+)\/notes$/)
    if (request.method() === "POST" && notes) {
      calls.push(call)

      return json(
        w.meetings.find((x) => x.id === notes[1]),
        202,
      )
    }

    const fix = path.match(/^\/meetings\/([^/]+)\/fix$/)
    if (request.method() === "POST" && fix) {
      const body = request.postDataJSON() as { from: string; to: string; line?: number }
      calls.push(`${call} ${body.from}→${body.to} ${body.line ?? "meeting"}`)
      let replaced = 0
      for (const l of lines) {
        if (body.line && l.n !== body.line) continue
        const next = l.text.split(body.from).join(body.to)
        if (next !== l.text) replaced++
        l.text = next
      }
      if (!w.words.includes(body.to)) w.words.push(body.to)

      return json({ detail: detail(fix[1]), replaced, learned: true })
    }

    const one = path.match(/^\/meetings\/([^/]+)$/)
    if (request.method() === "GET" && one) return json(detail(one[1]))

    switch (call) {
      case "GET /me":
        return json({ id: "tok_1", name: "web", kind: "owner" })
      case "GET /meeting-settings":
        return json(settings())
      case "PUT /meeting-settings": {
        const body = request.postDataJSON() as {
          notes_model?: string
          answer_model?: string
          user_name?: string
        }
        w.notesModel = body.notes_model ?? w.notesModel
        w.answerModel = body.answer_model ?? w.answerModel
        w.userName = body.user_name?.trim() ?? w.userName
        calls.push(
          `${call} ${body.notes_model ?? (body.answer_model === undefined ? `name ${body.user_name}` : `answers ${body.answer_model}`)}`,
        )
        const kept = settings()
        await copilot.held

        return json(kept)
      }
      case "GET /meeting-words":
        return json(words())
      case "PUT /meeting-words":
        w.words = (request.postDataJSON() as { words: string[] }).words
        calls.push(`${call} ${w.words.join(", ")}`)

        return json(words())
      case "GET /gateway/models":
        return json({
          data: [
            {
              name: "claude-sonnet-4-6",
              capability: "chat",
              targets: [{ provider: "claude", model: "claude-sonnet-4-6" }],
            },
            {
              name: "gpt-5.1",
              capability: "chat",
              targets: [{ provider: "codex", model: "gpt-5.1" }],
            },
          ],
        })
      case "GET /providers":
        return json({
          data: [
            { name: "claude", kind: "claude_subscription" },
            { name: "codex", kind: "codex_subscription" },
          ],
        })
      case "GET /tasks":
        return json({ data: [], runs: [], after: 0 })
      case "GET /events/stream":
        return route.fulfill({ status: 200, contentType: "text/event-stream", body: ": hello\n\n" })
      default:
        return json({ data: [] })
    }
  })

  // A track's socket: ready, then for the first audio a preview and a line kept, at the meeting's time of the
  // socket's offset; the end is answered finished, and the socket is listed as finished.
  const sockets: string[] = []
  const finished: string[] = []
  await page.routeWebSocket(/\/api\/v1\/meetings\/[^/]+\/stream\//, (ws) => {
    const url = new URL(ws.url())
    const id = url.pathname.split("/")[4]!
    const track = url.searchParams.get("track") ?? "mic"
    const offset = Number(url.searchParams.get("offset"))
    sockets.push(`${id} ${track} ${offset}`)
    const heardBy = more.heardBy?.[track as "mic" | "tab"]
    let heard = false
    ws.send(JSON.stringify({ type: "ready" }))
    if (heardBy && w.meetings.find((x) => x.id === id)?.translate_to) {
      ws.send(
        JSON.stringify({
          type: "heard",
          track,
          provider: heardBy,
          translates: heardBy === "soniox",
        }),
      )
    }
    ws.onMessage((message) => {
      if (typeof message === "string") {
        if ((JSON.parse(message) as { type: string }).type === "end") {
          finished.push(`${id} ${track} ${offset}`)
          ws.send(JSON.stringify({ type: "finished" }))
          void ws.close()
        }

        return
      }
      if (heard) return
      heard = true
      if (more.stopWith) {
        ws.send(JSON.stringify({ type: "error", code: more.stopWith }))
        void ws.close()

        return
      }
      const m = w.meetings.find((x) => x.id === id)!
      const kept = live.get(id) ?? []
      const said =
        track === "tab"
          ? "Kai here, the landing page is on staging."
          : "Shall we start the launch review?"
      const start = offset + (track === "tab" ? 1_000 : 3_000)
      const l = {
        n: kept.length + 1,
        track,
        start_ms: start,
        end_ms: start + 1_500,
        speaker: "1",
        heard: "1",
        text: said,
      }
      live.set(
        id,
        [...kept, l].toSorted((a, b) => a.start_ms - b.start_ms),
      )
      if (!m.speakers.some((sp) => sp.track === track)) {
        const mine = m.kind === "online" && track === "mic"
        m.speakers.push({
          track,
          owner: mine,
          label: "1",
          name: mine ? "You" : "Speaker 1",
          named: false,
          talk_ms: 1_500,
          share: 0.5,
        })
      }
      ws.send(JSON.stringify({ type: "preview", track, speaker: "1", text: said.split(" ")[0] }))
      setTimeout(() => {
        ws.send(JSON.stringify({ type: "line", line: l }))
        if (!heardBy) return

        // The line's translation comes once it was kept, then what is said next with the beginning of its own.
        const translates = m.translate_to !== undefined && heardBy === "soniox"
        if (translates) {
          const text = "Chúng ta bắt đầu buổi rà soát ra mắt nhé?"
          live.set(
            id,
            live.get(id)!.map((x) => (x.n === l.n ? { ...x, translation: text } : x)),
          )
          ws.send(JSON.stringify({ type: "translation", track, n: l.n, text }))
        }
        const next = { type: "preview", track, speaker: "1", text: "The pricing page is the only" }
        ws.send(
          JSON.stringify(
            translates ? { ...next, translation: "Trang giá là phần duy nhất" } : next,
          ),
        )
      }, 300)
    })
  })

  return { calls, sockets, finished, world: w, copilot }
}

const fits = (page: Page) =>
  page.evaluate("document.documentElement.scrollWidth <= window.innerWidth")

// Scenario: the owner opens Meetings from the sidebar. Today's meetings come first, then yesterday's, then earlier;
// each card has its When, Speakers, Actions and From rows and its state; a meeting still being written up says so,
// a failed one says it failed. The table shows the same; a search finds a meeting by what was said in it.
test("the owner sees the meetings by day, as cards or a table", async ({ page, isMobile }) => {
  const { calls } = await fakeServer(page)
  await page.goto("/meetings")

  await expect(page.getByRole("heading", { name: "Meetings", level: 1 })).toBeVisible()
  const today = page.getByRole("region", { name: "Today" })
  await expect(today.getByTestId("meeting")).toHaveCount(2)
  await expect(page.getByRole("region", { name: "Yesterday" }).getByTestId("meeting")).toHaveCount(
    1,
  )
  await expect(page.getByRole("region", { name: "Earlier" }).getByTestId("meeting")).toHaveCount(1)

  const weekly = page.getByRole("link", { name: "Weekly sync with Kai" })
  // Each voice's badge reads its initial once named, else its number (issue #807); past two voices only the badges
  // stay, each naming its voice and share.
  const voices = weekly.getByRole("list", { name: "Speakers" }).getByRole("listitem")
  await expect(voices).toHaveText(["Y", "K", "3"])
  await expect(voices.nth(1)).toHaveAttribute("title", "Kai 73%")
  await expect(
    page
      .getByRole("link", { name: "1:1 with Minh" })
      .getByRole("list", { name: "Speakers" })
      .getByRole("listitem"),
  ).toHaveText(["YYou40%", "MMinh60%"])
  await expect(weekly).toContainText("2 open of 3")
  await expect(weekly).toContainText("Upload · Soniox")
  await expect(weekly).toContainText("Ready")
  await expect(page.getByRole("link", { name: "VMAP review with Phụng" })).toContainText(
    "Writing notes",
  )
  await expect(page.getByRole("link", { name: "1:1 with Minh" })).toContainText("All 2 done")
  await expect(page.getByRole("link", { name: "Client call, Nov 3" })).toContainText("Failed")
  expect(await fits(page)).toBe(true)
  await shot(page, "meetings-list")

  if (!isMobile) {
    await page.getByRole("button", { name: "table" }).click()
    await expect(page.getByRole("table", { name: "Meetings" }).getByTestId("meeting")).toHaveCount(
      4,
    )
    await shot(page, "meetings-table")
    await page.getByRole("button", { name: "grid" }).click()
  }

  await page.getByLabel("Search titles and transcripts").fill("staging")
  await expect(page.getByTestId("meeting")).toHaveCount(1)
  expect(calls).toContain("GET /meetings?q=staging")
})

// Scenario: the owner uploads a recording: the file and its language, then under More details a title and the
// people; no notes format is asked (issue #771). The words to hear right are not asked: they are set once on
// the meetings' settings, which the dialog links. They are sent with the recording, and the meeting's page opens on
// its steps: uploaded, transcribing.
test("the owner uploads a recording with its details", async ({ page }) => {
  const { calls } = await fakeServer(page)
  await page.goto("/meetings")

  await page.getByRole("button", { name: "Upload recording" }).first().click()
  const dialog = page.getByRole("dialog", { name: "Upload a recording" })
  await dialog.getByLabel("Recording").setInputFiles({
    name: "standup-1711.m4a",
    mimeType: "audio/mp4",
    buffer: silence(),
  })
  await dialog.getByLabel("Language").click()
  await page.getByRole("option", { name: "Vietnamese" }).click()
  await dialog.getByRole("button", { name: "More details" }).click()
  await dialog.getByLabel("Title").fill("Stand-up 17/11")
  await dialog.getByLabel("People").fill("Laura, Kai")
  await expect(dialog.getByLabel("Words to hear right")).toHaveCount(0)
  await expect(dialog.getByRole("link", { name: "Dictionary" })).toBeVisible()
  await expect(dialog.getByLabel("Notes format")).toHaveCount(0)
  await shot(page, "meetings-upload")

  await dialog.getByRole("button", { name: "Upload" }).click()

  await expect(page.getByRole("heading", { name: "Stand-up 17/11", level: 2 })).toBeVisible()
  const progress = page.getByTestId("meeting-progress")
  await expect(progress).toContainText("Transcribing…")
  await expect(progress).toContainText("Uploaded")
  const sent = calls.find((c) => c.startsWith("POST /meetings"))!
  const query = new URLSearchParams(sent.split("?")[1])
  expect(query.get("file_name")).toBe("standup-1711.m4a")
  expect(query.get("media_type")).toBe("audio/mp4")
  expect(query.get("language")).toBe("vi")
  expect(query.getAll("people")).toEqual(["Laura", "Kai"])
  expect(query.has("terms")).toBe(false)
  expect(query.has("format")).toBe(false)
  expect(await fits(page)).toBe(true)
  await shot(page, "meetings-transcribing")
})

// Scenario: the owner drags a recording from his computer onto the dialog (issue #985): it is taken, its name and size
// shown, and uploaded as one chosen with the button.
test("the owner drops a recording onto the upload dialog", async ({ page }) => {
  const { calls } = await fakeServer(page)
  await page.goto("/meetings")

  await page.getByRole("button", { name: "Upload recording" }).first().click()
  const dialog = page.getByRole("dialog", { name: "Upload a recording" })
  const area = dialog.getByTestId("drop-file")
  await expect(area).toContainText("Drop a recording here")

  const bytes = [...silence()]
  // The tests are typed without the DOM's types; the page has DataTransfer.
  const dropped = await page.evaluateHandle((data) => {
    const page = globalThis as unknown as {
      DataTransfer: new () => { items: { add: (file: File) => void } }
    }
    const transfer = new page.DataTransfer()
    transfer.items.add(new File([new Uint8Array(data)], "dropped.m4a", { type: "audio/mp4" }))
    return transfer
  }, bytes)
  await area.dispatchEvent("dragover", { dataTransfer: dropped })
  await area.dispatchEvent("drop", { dataTransfer: dropped })
  await expect(area).toContainText("dropped.m4a")
  await expect(area.getByRole("button", { name: "Choose another" })).toBeVisible()
  await shot(page, "meetings-upload-dropped")

  await dialog.getByRole("button", { name: "Upload" }).click()
  await expect(page.getByTestId("meeting-progress")).toContainText("Transcribing…")
  const sent = calls.find((c) => c.startsWith("POST /meetings"))!
  expect(new URLSearchParams(sent.split("?")[1]).get("file_name")).toBe("dropped.m4a")
})

// Scenario: the owner opens a meeting: the player on top with its length, the summary, the decision with the time
// it was said, the actions with who and when, a section per topic. Marking an action done is sent; Write again
// asks for the notes again, with nothing to pick. A failed meeting says why and where to fix it.
test("the owner reads a meeting's notes and marks an action done", async ({ page }) => {
  const { calls } = await fakeServer(page)
  await page.goto("/meetings/mtg_weekly")

  await expect(page.getByRole("heading", { name: "Weekly sync with Kai", level: 2 })).toBeVisible()
  await expect(page.getByTestId("player-time")).toContainText("/ 0:01")
  await expect(page.getByRole("region", { name: "Summary", exact: true })).toContainText(
    "ships Friday",
  )
  await expect(page.getByRole("region", { name: "Decisions" })).toContainText("1:05")
  const actions = page.getByRole("region", { name: "Actions · 2 open" })
  await expect(actions).toContainText("Kai · Send the pricing numbers")
  await expect(actions).toContainText("Due Wednesday")
  await expect(actions).toContainText("No date")
  await expect(page.getByRole("region", { name: "Top risks & mitigations" })).toBeVisible()
  await expect(page.getByRole("region", { name: "Milestones & status" })).toHaveCount(0)
  expect(await fits(page)).toBe(true)
  await shot(page, "meeting-summary")

  await page.getByRole("checkbox", { name: /Send the pricing numbers/ }).click()
  await expect.poll(() => calls).toContain("PATCH /meetings/mtg_weekly/items/mti_a1 true")

  await expect(page.getByLabel("Notes format")).toHaveCount(0)
  await page.getByRole("button", { name: "Write again" }).click()
  await expect.poll(() => calls).toContain("POST /meetings/mtg_weekly/notes")

  await page.goto("/meetings/mtg_lost")
  await expect(page.getByTestId("meeting-progress")).toContainText("Settings → Gateway → Audio")
  await shot(page, "meeting-failed")
})

for (const playable of [true, false]) {
  test(`the owner downloads a ${playable ? "playable" : "browser-incompatible"} meeting recording`, async ({
    page,
    isMobile,
    baseURL,
  }) => {
    await page.setViewportSize(
      isMobile ? { width: 390, height: 844 } : { width: 1440, height: 900 },
    )
    const { world } = await fakeServer(page)
    const meeting = world.meetings.find((m) => m.id === "mtg_weekly")!
    const extension = playable ? "wav" : "caf"
    Object.assign(meeting, {
      title: "Họp tuần 12",
      created_at: "2026-12-29T09:00:00Z",
      file_name: `uploaded.${extension}`,
      media_type: playable ? "audio/wav" : "audio/x-caf",
    })
    const bytes = playable ? silence() : Buffer.from("caff: unsupported audio")
    const url = "/api/v1/meetings/mtg_weekly/recording"
    if (!baseURL) throw new Error("Expected the Playwright preview URL")
    // Chromium can fetch the download outside Playwright's page routing. Serve the bytes over HTTP on the app's origin.
    await using server = createServer((request, response) => {
      if (request.url === url) {
        const range = /^bytes=(\d+)-$/.exec(request.headers.range ?? "")
        const start = range ? Number(range[1]) : 0
        const body = bytes.subarray(start)
        response.writeHead(range ? 206 : 200, {
          "Content-Type": meeting.media_type,
          "Content-Disposition": "inline",
          "Content-Length": body.length,
          "Accept-Ranges": "bytes",
          ...(range
            ? { "Content-Range": `bytes ${start}-${bytes.length - 1}/${bytes.length}` }
            : {}),
        })
        response.end(body)
        return
      }
      get(baseURL, { path: request.url }, (upstream) => {
        response.writeHead(upstream.statusCode ?? 502, upstream.headers)
        upstream.pipe(response)
      }).on("error", () => response.destroy())
    })
    await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve))
    const address = server.address()
    if (!address || typeof address === "string") throw new Error("Expected a loopback TCP listener")
    await page.route(`**${url}`, (route) => route.continue())
    await page.goto(`http://127.0.0.1:${address.port}/meetings/mtg_weekly`)

    const player = page.locator("[data-slot=meeting-player]")
    const audio = player.locator("audio")
    const seek = player.getByRole("slider")
    if (playable) {
      await expect(page.getByTestId("player-time")).toHaveText("0:00 / 0:01")
      await audio.evaluate((element) => {
        Object.assign(element, { currentTime: 0.5 })
      })
      await expect(audio).toHaveJSProperty("currentTime", 0.5)
    } else {
      await expect(page.getByRole("alert")).toHaveText("Can't play this recording")
      await expect(page.getByRole("button", { name: "Play", exact: true })).toBeDisabled()
      await expect(seek).toBeDisabled()
    }

    const link = page.getByRole("link", { name: "Download audio" })
    const filename = `Họp tuần 12 - 2026-12-29.${extension}`
    await expect(link).toBeEnabled()
    await expect(link).toHaveAttribute("href", url)
    await expect(audio).toHaveAttribute("src", url)
    await expect(link).toHaveAttribute("download", filename)
    expect(await fits(page)).toBe(true)
    await shot(page, playable ? "meeting-download" : "meeting-download-unplayable")
    if (!isMobile && playable) {
      await link.hover()
      await expect(page.getByText("Download audio", { exact: true })).toBeVisible()
    }

    const [download] = await Promise.all([
      page.waitForEvent("download"),
      isMobile ? link.tap() : link.click(),
    ])
    expect(download.suggestedFilename()).toBe(filename)
    expect(await readFile(await download.path())).toEqual(bytes)
    if (playable) {
      await expect(audio).toHaveJSProperty("currentTime", 0.5)
      await expect(audio).toHaveJSProperty("paused", true)
    }
  })
}

// Scenario: a meeting recorded live online was heard by ElevenLabs, first in the speech-to-text order (issue #1732):
// its page says so under the transcript and beside where it came from, on the light theme as on the dark.
test("a meeting recorded live says which provider heard it", async ({ page }) => {
  const { world } = await fakeServer(page)
  Object.assign(
    world.meetings.find((m) => m.id === "mtg_weekly")!,
    {
      source: "live",
      kind: "online",
      provider: "elevenlabs",
      model: "scribe_v2_realtime",
    },
  )
  await page.goto("/meetings/mtg_weekly")
  await page.getByRole("tab", { name: "Transcript" }).click()

  await expect(page.getByText(/heard by ElevenLabs/)).toBeVisible()
  await page.getByText(/heard by ElevenLabs/).scrollIntoViewIfNeeded()
  await shot(page, "meeting-heard-by")

  await page.evaluate(`localStorage.setItem("theme", "light")`)
  await page.reload()
  await expect(page.locator("html")).not.toHaveClass(/dark/)
  await page.getByRole("tab", { name: "Transcript" }).click()
  await page.getByText(/heard by ElevenLabs/).scrollIntoViewIfNeeded()
  await shot(page, "meeting-heard-by-light")
})

// Scenario: on the transcript, each voice shows its share of the talk and the name Speaker 3 gave itself. The owner
// opens line 3's speaker: Laura is suggested (said it, and in People), Kai is in the meeting. For the whole meeting,
// Speaker 3 is named Laura; then line 5, the second of Kai's turn, alone is given a new name.
test("the owner names a speaker for the whole meeting or one line", async ({ page }) => {
  const { calls } = await fakeServer(page)
  await page.goto("/meetings/mtg_weekly")
  await page.getByRole("tab", { name: "Transcript" }).click()

  const speakers = page.getByRole("list", { name: "Speakers" })
  await expect(speakers).toContainText("Kai73%")
  await expect(speakers).toContainText("Laura?")
  // Kai's lines 4 and 5 follow one another: one turn under one name.
  await expect(page.getByTestId("transcript-line")).toHaveCount(5)
  await expect(page.getByTestId("transcript-turn")).toHaveCount(4)
  await expect(page.getByTestId("transcript-turn").nth(3)).toContainText("Kai12:04")
  expect(await fits(page)).toBe(true)
  await shot(page, "meeting-transcript")

  await page.getByRole("button", { name: "Speaker 3 said line 3; change" }).click()
  const picker = page.getByRole("dialog", { name: "Who said line 3" })
  await expect(picker.getByRole("option", { name: /Laura/ })).toContainText(
    "said it at line 3 · in People",
  )
  await expect(picker.getByRole("option", { name: "Kai" })).toBeVisible()
  await picker.getByRole("button", { name: "Whole meeting" }).click()
  await expect(picker.getByRole("option", { name: /Kai/ })).toContainText("merges the two")
  await shot(page, "meeting-speaker-picker")

  await picker.getByRole("option", { name: /Laura/ }).click()
  await expect.poll(() => calls).toContain("PUT /meetings/mtg_weekly/speakers/3 Laura")
  await expect(page.getByRole("button", { name: "Laura said line 3; change" })).toBeVisible()

  // Line 5 is the second of Kai's turn: its own speaker is changed from the line, not the turn's name.
  await page.getByTestId("transcript-line").nth(4).hover()
  await page.getByRole("button", { name: "Kai said line 5; change" }).click()
  const second = page.getByRole("dialog", { name: "Who said line 5" })
  await second.getByRole("combobox", { name: "A name" }).fill("Phụng")
  await second.getByRole("option", { name: "New name “Phụng”" }).click()
  await expect.poll(() => calls).toContain("PUT /meetings/mtg_weekly/lines/5/speaker Phụng")
})

// Scenario: the Meetings page lists meetings only (issue #1737): it has no Actions tab, so no list of every
// meeting's actions; a meeting's own actions stay on its page.
test("the Meetings page has no Actions tab", async ({ page }) => {
  await fakeServer(page)
  await page.goto("/meetings")
  await expect(page.getByTestId("meeting")).toHaveCount(4)
  await expect(page.getByRole("tab")).toHaveCount(0)
})

// Scenario: the gear on the Meetings page opens the meetings' settings, its sections the dictionary, the
// models of the notes and the suggestions and the owner's name, out of the Settings menu (issue #1121).
test("the gear opens the meeting settings", async ({ page, isMobile }) => {
  await page.setViewportSize(isMobile ? { width: 390, height: 844 } : { width: 1440, height: 900 })
  await fakeServer(page)
  await page.goto("/meetings")

  await page.getByRole("link", { name: "Meeting settings" }).click()
  await expect(page).toHaveURL(/\/meetings\/settings$/)
  await expect(page.getByRole("heading", { name: "Meeting settings", level: 1 })).toBeVisible()
  await expect(page.getByRole("list", { name: "Your words" })).toBeVisible()
  await expect(page.getByTestId("notes-model").getByRole("combobox")).toBeVisible()
  await shot(page, "meetings-settings")
  await expect(page.getByRole("heading", { level: 2 })).toHaveText([
    "Dictionary",
    "Notes model",
    "Suggestions model",
    "Your name",
  ])
  expect(await fits(page)).toBe(true)
})

// Scenario: the notes model has no model yet; the owner picks one of the gateway's chat models with the one-model
// picker the Bots use, then sets it back to none.
test("the owner picks the model that writes notes", async ({ page }) => {
  const { calls } = await fakeServer(page)
  await page.goto("/meetings/settings")

  const model = page.getByTestId("notes-model").getByRole("combobox")
  await expect(model).toContainText("None: notes are not written")
  await expect(page.getByRole("checkbox", { name: /claude-sonnet-4-6/ })).toHaveCount(0)
  await model.click()
  await shot(page, "meetings-settings-model")
  await page.getByRole("option", { name: /Claude Sonnet 4.6/ }).click()
  await expect.poll(() => calls).toContain("PUT /meeting-settings claude-sonnet-4-6")
  await expect(model).toContainText("Claude Sonnet 4.6")

  await model.click()
  await page.getByRole("option", { name: "None: notes are not written" }).click()
  await expect.poll(() => calls).toContain("PUT /meeting-settings ")
})

// Scenario: nobody picked the suggestions' model, and the page names the one that writes them (issue #3006); the owner
// picks another, apart from the notes', and goes back to the default. One the gateway no longer serves says so.
test("the owner picks the model that writes suggestions", async ({ page, isMobile }) => {
  await page.setViewportSize(isMobile ? { width: 390, height: 844 } : { width: 1440, height: 900 })
  const { calls, world: w } = await fakeServer(page)
  await page.goto("/meetings/settings")

  const section = page.getByTestId("answer-model")
  const model = section.getByRole("combobox")
  const notes = page.getByTestId("notes-model").getByRole("combobox")
  await expect(model).toContainText("Default: Claude Sonnet 5.6")
  await section.scrollIntoViewIfNeeded()
  await shot(page, "meetings-settings-answer-default")

  await model.click()
  await page.getByRole("option", { name: /GPT-5.1/ }).click()
  await expect.poll(() => calls).toContain("PUT /meeting-settings answers gpt-5.1")
  await expect(page.getByText("Suggestions are written by gpt-5.1")).toBeVisible()
  await expect(model).toContainText("GPT-5.1")
  await expect(notes).toContainText("None: notes are not written")
  expect(await fits(page)).toBe(true)
  await page.reload()
  await expect(model).toContainText("GPT-5.1")
  await section.scrollIntoViewIfNeeded()
  await shot(page, "meetings-settings-answer-picked")

  await model.click()
  await page.getByRole("option", { name: "Default: Claude Sonnet 5.6" }).click()
  await expect.poll(() => calls.at(-1)).toBe("PUT /meeting-settings answers ")

  w.answerModel = "codex/gpt-gone"
  await page.reload()
  await expect(model).toContainText("gpt-gone")
  await expect(section).toContainText("not offered")
  await section.scrollIntoViewIfNeeded()
  expect(await fits(page)).toBe(true)
  await shot(page, "meetings-settings-answer-not-offered")
})

// Scenario: the owner picks the suggestions' model, then the notes', and the first save is answered last, with the notes
// model as it was: each picker shows what was picked.
test("a late save of one model leaves the other's as picked", async ({ page }) => {
  const { calls, copilot } = await fakeServer(page)
  await page.goto("/meetings/settings")
  const answers = page.getByTestId("answer-model").getByRole("combobox")
  const notes = page.getByTestId("notes-model").getByRole("combobox")

  const release = copilot.hold()
  await answers.click()
  await page.getByRole("option", { name: /GPT-5.1/ }).click()
  await expect.poll(() => calls).toContain("PUT /meeting-settings answers gpt-5.1")
  copilot.held = Promise.resolve()
  await expect(page.getByRole("option")).toHaveCount(0)
  await notes.click()
  await page.getByRole("option", { name: /Claude Sonnet 4.6/ }).click()
  await expect(notes).toContainText("Claude Sonnet 4.6")

  release()
  await expect(answers).toContainText("GPT-5.1")
  await expect(notes).toContainText("Claude Sonnet 4.6")
})

// Scenario: the owner writes what the others call them, for "What should I say?" (issue #3006). It is empty until then,
// is there when the page is opened again, and can be taken out.
test("the owner sets their name", async ({ page, isMobile }) => {
  await page.setViewportSize(isMobile ? { width: 390, height: 844 } : { width: 1440, height: 900 })
  const { calls } = await fakeServer(page)
  await page.goto("/meetings/settings")

  const name = page.getByRole("textbox", { name: "Your name" })
  const save = page.getByRole("button", { name: "Save" })
  await expect(name).toHaveValue("")
  await expect(save).toBeDisabled()
  await name.fill("Dan ")
  await save.click()
  await expect(page.getByText("Your name saved")).toBeVisible()
  await expect(name).toHaveValue("Dan")
  await expect(save).toBeDisabled()
  expect(calls).toContain("PUT /meeting-settings name Dan ")
  expect(await fits(page)).toBe(true)
  await shot(page, "meetings-settings-name")

  await page.reload()
  await expect(name).toHaveValue("Dan")
  await name.fill("")
  await save.click()
  await expect.poll(() => calls).toContain("PUT /meeting-settings name ")
})

// Scenario: the owner goes on typing while their name is being saved: what they typed since stays, not saved yet, and
// is saved next. A name holds 50 characters as the server counts them, a rare Han character being one.
test("the owner types on while their name is saved", async ({ page }) => {
  const { calls, copilot } = await fakeServer(page)
  await page.goto("/meetings/settings")
  const name = page.getByRole("textbox", { name: "Your name" })
  const save = page.getByRole("button", { name: "Save" })

  const release = copilot.hold()
  await name.fill("First")
  await save.click()
  await expect.poll(() => calls).toContain("PUT /meeting-settings name First")
  await name.fill("Second")
  release()
  await expect(page.getByText("Your name saved")).toBeVisible()
  await expect(name).toHaveValue("Second")
  // The toast lies over Save.
  await name.press("Enter")
  await expect.poll(() => calls).toContain("PUT /meeting-settings name Second")
  await expect(save).toBeDisabled()

  const full = `${"a".repeat(49)}𠮷`
  await name.fill(full)
  await expect(name).toHaveValue(full)
  await name.press("b")
  await expect(name).toHaveValue(full)
})

// Scenario: the owner's dictionary is listed with the names added for them (a speaker, a Bot, a
// repository), each marked with where it comes from. The owner adds two at once and removes one; each change sends
// the owner's whole list.
test("the owner keeps the dictionary", async ({ page }) => {
  const { calls } = await fakeServer(page)
  await page.goto("/meetings/settings")
  await expect(page.getByRole("heading", { name: "Dictionary", level: 2 })).toBeVisible()

  const own = page.getByRole("list", { name: "Your words" })
  await expect(own.getByRole("listitem")).toHaveText(["MapOps", "ĐKSD"])
  const found = page.getByRole("list", { name: "Words added for you" })
  await expect(found).toContainText("Kaispeaker")
  await expect(found).toContainText("coordinatorBot")
  await expect(found).toContainText("hypomnemarepository")
  await expect(page.getByTestId("words-sent")).toContainText("All 5 are sent")

  await page.getByLabel("Add a word").fill("Hyprnote, mapops, Phụng")
  await page.getByLabel("Add a word").press("Enter")
  await expect.poll(() => calls).toContain("PUT /meeting-words MapOps, ĐKSD, Hyprnote, Phụng")
  await expect(own.getByRole("listitem")).toHaveCount(4)

  await page.getByRole("button", { name: "Remove ĐKSD" }).click()
  await expect.poll(() => calls).toContain("PUT /meeting-words MapOps, Hyprnote, Phụng")
  expect(await fits(page)).toBe(true)
  await shot(page, "meetings-settings-words")
})

// Scenario: in the transcript, the owner selects a word heard wrong in line 2 and opens that line's fix: it opens
// with the words selected. The owner writes the right word and replaces it in the whole meeting; the line reads the
// fixed word, and the page offers to write the notes again.
test("the owner fixes a word heard wrong in the transcript", async ({ page }) => {
  const { calls } = await fakeServer(page)
  await page.goto("/meetings/mtg_weekly")
  await page.getByRole("tab", { name: "Transcript" }).click()

  // The owner selects "staging" in line 2, as a drag over the word would.
  await page.evaluate(`(() => {
    const text = document.querySelector('[data-line="2"]').firstChild
    const at = text.textContent.indexOf("staging")
    const range = document.createRange()
    range.setStart(text, at)
    range.setEnd(text, at + "staging".length)
    document.getSelection().removeAllRanges()
    document.getSelection().addRange(range)
  })()`)
  await page.getByRole("button", { name: "Fix a word in line 2" }).click()
  const fix = page.getByRole("dialog", { name: "Fix a word in line 2" })
  await expect(fix.getByLabel("Heard")).toHaveValue("staging")
  await fix.getByLabel("Said").fill("Staging-2")
  await fix.getByRole("button", { name: "Whole meeting" }).click()
  await shot(page, "meeting-word-fix")
  await fix.getByRole("button", { name: "Replace" }).click()

  await expect
    .poll(() => calls)
    .toContain("POST /meetings/mtg_weekly/fix staging→Staging-2 meeting")
  await expect(page.getByTestId("transcript-line").nth(1)).toContainText("done on Staging-2")
  const behind = page.getByTestId("notes-behind")
  await expect(behind).toContainText("The notes were written before your fix")
  expect(await fits(page)).toBe(true)
  await shot(page, "meeting-word-fixed")

  await behind.getByRole("button", { name: "Write again" }).click()
  await expect.poll(() => calls).toContain("POST /meetings/mtg_weekly/notes")
  await expect(behind).toHaveCount(0)
})

// Scenario: the upload dialog's link opens the meetings' settings at the dictionary. From the Meetings page, the owner
// opens Settings; "Back to app" returns to Meetings, not home (moving between Settings' own pages keeps it:
// back-from-settings.test.ts). Settings opened straight away goes back home. The sidebar of Settings is a desktop's;
// a phone goes back with its drawer.
test("Back to app returns to the page the owner came from", async ({ page, isMobile }) => {
  test.skip(isMobile, "Settings' sidebar, with Back to app, is a desktop's")
  await fakeServer(page)
  await page.goto("/meetings")

  const dialog = page.getByRole("dialog", { name: "Upload a recording" })
  await page.getByRole("button", { name: "Upload recording" }).first().click()
  await dialog.getByRole("link", { name: "Dictionary" }).click()
  await expect(page).toHaveURL(/\/meetings\/settings#dictionary$/)
  await page.getByRole("link", { name: "Meetings" }).first().click()
  await expect(page).toHaveURL(/\/meetings$/)

  await page.goto("/settings/shared-links")
  await shot(page, "settings-back-to-app")
  await page.getByRole("link", { name: "Back to app" }).click()
  await expect(page).toHaveURL(/\/meetings$/)
  await expect(page.getByRole("heading", { name: "Meetings", level: 1 })).toBeVisible()

  await page.evaluate("sessionStorage.clear()")
  await page.goto("/settings/shared-links")
  await page.getByRole("link", { name: "Back to app" }).click()
  await expect(page).toHaveURL(/127\.0\.0\.1:4173\/$/)
})

// The share picker stands for a tab that plays a tone, as Chromium's fake devices give no tab.
const sharedTab = `navigator.mediaDevices.getDisplayMedia = async () => {
  const context = new AudioContext()
  const tone = context.createOscillator()
  const out = context.createMediaStreamDestination()
  tone.connect(out)
  tone.start()
  const sheet = document.createElement("canvas")
  sheet.width = 1920
  sheet.height = 1080
  const video = sheet.captureStream(5).getVideoTracks()
  video[0].getSettings = () => ({ displaySurface: window.__surface ?? "browser" })
  const draw = () => {
    const c = sheet.getContext("2d")
    c.fillStyle = "#fff"
    c.fillRect(0, 0, 1920, 1080)
    c.fillStyle = "#1a3a6b"
    c.fillRect(0, 0, 1920, 150)
    c.font = "64px sans-serif"
    c.fillStyle = "#fff"
    c.fillText("Support tickets by month", 60, 98)
    c.fillStyle = "#222"
    ;["January    412 opened    61 left", "February    377 opened    47 left", "March    529 opened    108 left"]
      .forEach((row, i) => c.fillText(row, 60, 300 + i * 130))
  }
  draw()
  setInterval(draw, 100)
  window.__tab = new MediaStream([...video, ...out.stream.getAudioTracks()])
  return window.__tab
}`
// tabTracks is where each track of the shared tab stands, the picture's first.
const tabTracks = (page: Page) =>
  page.evaluate("window.__tab.getTracks().map((t) => t.kind + ' ' + t.readyState).sort()")

// Chromium's fake microphone beeps for 20 ms every half second, which lights the microphone's meter for the one 100 ms
// chunk the beep falls in. A locator check, polled about once a second, can land between beeps every time, so the page
// counts each change of the page that leaves the meter lit, however short; micLit reads the count since the last reset.
const micMeterWatch = `window.__micLit = 0
new MutationObserver(() => {
  if (document.querySelector('[data-testid="meter-mic"] .bg-done')) window.__micLit++
}).observe(document, { subtree: true, childList: true, attributes: true, attributeFilter: ["class"] })`
const micLit = (page: Page, reset = false) =>
  page.evaluate(
    reset ? "(() => { window.__micLit = 0; return 0 })()" : "window.__micLit",
  ) as Promise<number>

// Recording a meeting live (issue #820).
test.describe("recording a meeting live", () => {
  // Scenario: the owner records a meeting in person: the dialog asks where it is held (online is offered only where a
  // tab's sound can be shared, which a phone cannot), the language and the people. The meeting's page opens on the
  // recording bar with the time and the microphone's meter; what is being said shows, then the line kept, in the
  // transcript's turn layout with its voice's badge. Stopping asks first, keeps the last words and ends the meeting,
  // which lands transcribed, its notes being written, with the player.
  test("the owner records a meeting in person and stops it", async ({ page, isMobile }) => {
    await page.setViewportSize(
      isMobile ? { width: 390, height: 844 } : { width: 1440, height: 900 },
    )
    const { calls, sockets } = await fakeServer(page)
    await page.goto("/meetings")

    await page.getByRole("button", { name: "Record" }).first().click()
    const dialog = page.getByRole("dialog", { name: "Record a meeting" })
    if (isMobile) {
      await expect(dialog.getByRole("radio", { name: /Online/ })).toBeDisabled()
      await expect(dialog).toContainText(
        "A tab's sound can be shared only from Chrome or Edge on a computer.",
      )
      await expect(dialog.getByRole("radio", { name: /In person/ })).toBeChecked()
    } else {
      await expect(dialog.getByRole("radio", { name: /Online/ })).toBeChecked()
      await dialog.getByRole("radio", { name: /In person/ }).check()
    }
    await dialog.getByLabel("Language").click()
    await page.getByRole("option", { name: "English" }).click()
    await dialog.getByRole("button", { name: "More details" }).click()
    await dialog.getByLabel("People").fill("Kai, Laura")
    await shot(page, "meetings-record")

    await dialog.getByRole("button", { name: "Start recording" }).click()

    const bar = page.getByRole("region", { name: "Recording" })
    await expect(bar).toBeVisible()
    await expect(bar.getByTestId("meter-mic")).toContainText("Microphone")
    await expect(bar.getByTestId("meter-tab")).toHaveCount(0)
    const transcript = page.getByRole("list", { name: "Live transcript" })
    await expect(transcript.getByTestId("transcript-line")).toHaveText([
      "Shall we start the launch review?",
    ])
    await expect(transcript.getByTestId("transcript-turn")).toContainText("Speaker 1")
    await expect(page.locator("[data-slot=meeting-player]")).toHaveCount(0)
    await expect(page.getByRole("link", { name: "Download audio" })).toHaveCount(0)
    await expect(transcript.getByTestId("transcript-preview")).toHaveCount(0)
    expect(calls).toContain("POST /meetings/live in_person en Kai,Laura")
    expect(sockets).toEqual([expect.stringMatching(/^mtg_live\d+ mic 0$/)])
    expect(await fits(page)).toBe(true)
    await shot(page, "meetings-recording")

    await bar.getByRole("button", { name: "Stop" }).click()
    await page.getByRole("alertdialog").getByRole("button", { name: "Stop and end" }).click()

    await expect(page.getByRole("region", { name: "Recording" })).toHaveCount(0)
    await expect(page.locator("[data-slot=meeting-player]")).toBeVisible()
    await expect(page.getByRole("link", { name: "Download audio" })).toBeVisible()
    const progress = page.getByTestId("meeting-progress")
    await expect(progress).toContainText("Recorded")
    await expect(progress).toContainText("Writing notes")
    expect(calls.filter((c) => c.endsWith("/end"))).toHaveLength(1)
    await page.getByRole("tab", { name: "Transcript" }).click()
    await expect(page.getByRole("list", { name: "Transcript" })).toContainText(
      "Shall we start the launch review?",
    )
    expect(await fits(page)).toBe(true)
    await shot(page, "meetings-recorded")
  })

  // Scenario: the owner turns on the translation when they start a meeting (issue #3006), and picks nothing else. The
  // line kept has its translation under it, which came after it, and so do the words being said. With the switch left off there is none; when ElevenLabs hears the meeting there is none either,
  // and the bar says why. The pictures are at the sizes the owner looks at.
  for (const c of [
    { name: "with a translation", shot: "translated", on: true, heardBy: "soniox" },
    { name: "without a translation", shot: "untranslated", on: false, heardBy: "soniox" },
    { name: "heard by ElevenLabs", shot: "elevenlabs", on: true, heardBy: "elevenlabs" },
  ]) {
    test(`the owner records a meeting ${c.name}`, async ({ page, isMobile }) => {
      await page.setViewportSize(
        isMobile ? { width: 390, height: 844 } : { width: 1440, height: 900 },
      )
      const { calls } = await fakeServer(page, { heardBy: { mic: c.heardBy } })
      await page.goto("/meetings")
      await page.getByRole("button", { name: "Record" }).first().click()
      const dialog = page.getByRole("dialog", { name: "Record a meeting" })
      await dialog.getByRole("radio", { name: /In person/ }).check()
      const translate = dialog.getByRole("switch", { name: "Translate to Vietnamese" })
      await expect(translate).not.toBeChecked()
      if (c.on) await translate.click()
      await expect(translate).toBeChecked({ checked: c.on })
      await shot(page, `record-dialog-${c.on ? "on" : "off"}`)
      await dialog.getByRole("button", { name: "Start recording" }).click()

      const transcript = page.getByRole("list", { name: "Live transcript" })
      const line = transcript.getByTestId("transcript-line")
      const preview = transcript.getByTestId("transcript-preview")
      await expect(line).toContainText("Shall we start the launch review?")
      await expect(preview).toContainText("The pricing page is the only")
      expect(calls).toContain(`POST /meetings/live in_person auto ${c.on ? " to vi" : ""}`)

      const notice = page.getByText("ElevenLabs hears this meeting without translating it.")
      const translation = transcript.getByTestId("transcript-translation")
      if (c.shot === "translated") {
        await expect(line.getByTestId("transcript-translation")).toHaveText(
          "Chúng ta bắt đầu buổi rà soát ra mắt nhé?",
        )
        await expect(preview.getByTestId("transcript-translation")).toHaveText(
          "Trang giá là phần duy nhất",
        )
        await expect(translation.first()).toHaveAttribute("lang", "vi")
      } else {
        await expect(translation).toHaveCount(0)
      }
      await expect(notice).toHaveCount(c.shot === "elevenlabs" ? 1 : 0)
      expect(await fits(page)).toBe(true)
      await shot(page, `live-${c.shot}`)

      // The recording is ended as it always was.
      const bar = page.getByRole("region", { name: "Recording" })
      await bar.getByRole("button", { name: "Stop" }).click()
      await page.getByRole("alertdialog").getByRole("button", { name: "Stop and end" }).click()
      await expect(page.locator("[data-slot=meeting-player]")).toBeVisible()
    })
  }

  // Scenario: online, Soniox hears the owner's microphone and ElevenLabs the shared tab (issue #3006): the microphone's
  // line has its translation, the tab's has none, and the bar names the tab, not the whole meeting.
  test("the owner records a meeting of which only one track is translated", async ({
    page,
    isMobile,
  }) => {
    test.skip(isMobile, "a phone cannot share a tab's sound")
    await page.setViewportSize({ width: 1440, height: 900 })
    await page.addInitScript({ content: sharedTab })
    await fakeServer(page, { heardBy: { mic: "soniox", tab: "elevenlabs" } })
    await page.goto("/meetings")
    await page.getByRole("button", { name: "Record" }).first().click()
    const dialog = page.getByRole("dialog", { name: "Record a meeting" })
    await dialog.getByRole("switch", { name: "Translate to Vietnamese" }).click()
    await dialog.getByRole("button", { name: "Start recording" }).click()

    const transcript = page.getByRole("list", { name: "Live transcript" })
    const line = transcript.getByTestId("transcript-line")
    await expect(line).toHaveCount(2)
    await expect(transcript.getByTestId("transcript-preview")).toHaveCount(2)
    await expect(
      line
        .filter({ hasText: "Shall we start the launch review?" })
        .getByTestId("transcript-translation"),
    ).toHaveText("Chúng ta bắt đầu buổi rà soát ra mắt nhé?")
    await shot(page, "live-one-track")
    await expect(
      line.filter({ hasText: "Kai here" }).getByTestId("transcript-translation"),
    ).toHaveCount(0)
    const bar = page.getByRole("region", { name: "Recording" })
    await expect(
      bar.getByText(
        "ElevenLabs hears the meeting tab without translating it. Its new lines have no translation.",
      ),
    ).toBeVisible()
    await expect(bar.getByText("hears this meeting")).toHaveCount(0)
    expect(await fits(page)).toBe(true)

    await bar.getByRole("button", { name: "Stop" }).click()
    await page.getByRole("alertdialog").getByRole("button", { name: "Stop and end" }).click()
    await expect(page.locator("[data-slot=meeting-player]")).toBeVisible()
  })

  // startWithNote records a meeting in person with a prep note, and opens the suggestions, which a phone has behind a
  // tab.
  async function startWithNote(page: Page, phone: boolean, note: string) {
    await page.setViewportSize(phone ? { width: 390, height: 844 } : { width: 1440, height: 900 })
    const server = await fakeServer(page, { heardBy: { mic: "soniox" } })
    await page.goto("/meetings")
    await page.getByRole("button", { name: "Record" }).first().click()
    const dialog = page.getByRole("dialog", { name: "Record a meeting" })
    await dialog.getByRole("radio", { name: /In person/ }).check()
    await dialog.getByLabel("Prep note").fill(note)
    await shot(page, "record-dialog-prep-note")
    await dialog.getByRole("button", { name: "Start recording" }).click()
    await expect(page.getByRole("list", { name: "Live transcript" })).toContainText(
      "Shall we start the launch review?",
    )
    if (phone) await page.getByRole("tab", { name: "Suggestions" }).click()

    return { ...server, button: page.getByRole("button", { name: "What should I say?" }) }
  }

  // Scenario: the owner writes a prep note when they start a meeting, and presses "What should I say?" (issue #3006).
  // Nothing is asked before. The press shows in the thread, waiting, then the words as they are written, and the button
  // is off until the answer is whole; then it can be copied. A page loaded again meanwhile finds it. They change the
  // prep note, and the meeting ends as before.
  test("the owner asks what to say", async ({ page, isMobile }) => {
    const { calls, copilot, button } = await startWithNote(page, isMobile, "We ship on the 14th.")
    const thread = page.getByRole("log", { name: "Suggestions so far" })
    const entry = page.getByTestId("suggestion")
    await expect(thread).toContainText("Press a button or ask a question.")
    await expect(page.getByLabel("Prep note", { exact: true })).toHaveValue("We ship on the 14th.")
    if (!isMobile) await expect(page.getByRole("list", { name: "Live transcript" })).toBeVisible()
    expect(await fits(page)).toBe(true)
    await shot(page, "suggestions-before")
    expect(calls.filter((c) => c.includes("/answers "))).toHaveLength(0)

    await button.click()
    await expect(entry).toContainText("What should I say?")
    await expect(entry.getByText("Writing…")).toBeAttached()
    await expect(button).toBeDisabled()
    await shot(page, "suggestions-waiting")

    copilot.answers[0]!.text = "“Yes, let's start. We can"
    await expect(entry).toContainText("let's start. We can")
    await expect(entry.getByRole("button", { name: "Copy" })).toHaveCount(0)
    await expect(button).toBeDisabled()
    await shot(page, "suggestions-writing")

    // Loaded again, the page no longer records; the suggestion is still there, being written.
    await page.reload()
    if (isMobile) await page.getByRole("tab", { name: "Suggestions" }).click()
    await expect(entry).toContainText("let's start. We can")
    await expect(button).toBeDisabled()

    Object.assign(copilot.answers[0]!, {
      state: "done",
      text: "“Yes, let's start. We can ship on the 14th, so shall we go through what is left?”",
    })
    await expect(entry).toContainText("what is left?")
    await expect(entry.getByRole("button", { name: "Copy" })).toBeVisible()
    await expect(button).toBeEnabled()
    expect(await fits(page)).toBe(true)
    expect(calls.filter((c) => c.includes("/answers "))).toEqual([
      expect.stringMatching(/what_should_i_say$/),
    ])

    const note = page.getByLabel("Prep note", { exact: true })
    const save = page.getByRole("button", { name: "Save" })
    await expect(save).toBeDisabled()
    await note.fill("We ship on the 14th. Ask who writes the release notes.")
    if (isMobile) {
      // A look at the transcript keeps what is not saved yet.
      await page.getByRole("tab", { name: "Transcript" }).click()
      await expect(note).toBeHidden()
      await page.getByRole("tab", { name: "Suggestions" }).click()
      await expect(note).toHaveValue("We ship on the 14th. Ask who writes the release notes.")
    }
    await save.click()
    await expect(page.getByText("Prep note saved")).toBeVisible()
    await expect(save).toBeDisabled()
    await expect(note).toHaveValue("We ship on the 14th. Ask who writes the release notes.")
    expect(calls).toContainEqual(expect.stringMatching(/prep-note .*Ask who writes/))
    await shot(page, "suggestions-prep-note")

    await page.getByRole("button", { name: "End meeting" }).click()
    await expect(page.locator("[data-slot=meeting-player]")).toBeVisible()
  })

  // Scenario: before the call the owner sees what the suggestions may read, all of it in, and leaves out the memory, a
  // note and a meeting (issue #3006); Start recording stays in reach. Beside the prep note they see the same choice
  // while it records and leave out every past meeting: the next press waits until that is kept.
  test("the owner leaves out what the suggestions read", async ({ page, isMobile }) => {
    await page.setViewportSize(
      isMobile ? { width: 390, height: 844 } : { width: 1440, height: 900 },
    )
    const { calls, copilot } = await fakeServer(page)
    await page.goto("/meetings")
    await page.getByRole("button", { name: "Record" }).first().click()
    const dialog = page.getByRole("dialog", { name: "Record a meeting" })
    const start = dialog.getByRole("button", { name: "Start recording" })
    await dialog.getByRole("radio", { name: /In person/ }).check()
    await expect(dialog).toContainText("All of it")
    expect(calls).not.toContain("GET /meeting-sources")

    await dialog.getByRole("button", { name: "What suggestions read" }).click()
    const notes = dialog.getByRole("list", { name: "Notes" })
    const past = dialog.getByRole("list", { name: "Past meetings" })
    await expect(notes.getByRole("checkbox", { checked: true })).toHaveCount(4)
    await expect(past.getByRole("checkbox", { checked: true })).toHaveCount(5)

    await dialog.getByRole("switch", { name: "What Hypomnema remembers about you" }).click()
    await notes.getByRole("checkbox", { name: "suppliers.md" }).click()
    await past.getByRole("checkbox", { name: "Interview: Robin Vale" }).click()
    await expect(dialog).toContainText("Some left out")
    await expect(dialog).not.toContainText("Earlier answers")
    await expect(start).toBeInViewport({ ratio: 1 })
    expect(await fits(page)).toBe(true)
    await shot(page, "record-dialog-sources")

    await start.click()
    await expect(page.getByRole("region", { name: "Recording" })).toBeVisible()
    const chosen = {
      memory: true,
      all_notes: false,
      all_meetings: false,
      notes: ["suppliers.md"],
      meetings: ["mtg_p3"],
    }
    expect(copilot.leftOut).toEqual(chosen)

    if (isMobile) await page.getByRole("tab", { name: "Suggestions" }).click()
    await expect(page.getByText("Some left out")).toBeVisible()
    await page.getByRole("button", { name: "What suggestions read" }).click()
    const replayed = page.getByText(/^Earlier answers that used a source/)
    await expect(replayed).toBeVisible()
    await replayed.scrollIntoViewIfNeeded()
    await shot(page, "suggestions-sources-replayed")
    const meetings = page.getByRole("switch", { name: "Past meetings" })
    await expect(
      page.getByRole("switch", { name: "What Hypomnema remembers about you" }),
    ).not.toBeChecked()
    await expect(page.getByRole("checkbox", { name: "suppliers.md" })).not.toBeChecked()
    await expect(page.getByRole("checkbox", { name: "Interview: Robin Vale" })).not.toBeChecked()
    await meetings.scrollIntoViewIfNeeded()
    expect(await fits(page)).toBe(true)
    await shot(page, "suggestions-sources")

    const release = copilot.hold()
    await meetings.click()
    await expect(meetings).not.toBeChecked()
    await expect(page.getByRole("list", { name: "Past meetings" })).toHaveCount(0)
    await page.getByRole("button", { name: "What should I say?" }).click()
    await expect.poll(() => calls.filter((c) => c.includes("/left-out"))).toHaveLength(1)
    expect(copilot.asked).toHaveLength(0)
    release()
    await expect.poll(() => copilot.asked).toHaveLength(1)
    expect(copilot.leftOut).toEqual({ ...chosen, all_meetings: true })

    Object.assign(copilot.answers[0]!, {
      state: "done",
      text: "“We set 40,000 euros aside for Falcon in the plan, so there is room for the agency.”",
    })
    await expect(page.getByTestId("suggestion")).toContainText("40,000 euros")
    await expect(meetings).not.toBeChecked()
    await page.getByRole("button", { name: "What suggestions read" }).click()
    await page.getByTestId("suggestion").scrollIntoViewIfNeeded()
    await shot(page, "suggestions-from-a-note")
  })

  // Scenario: the names of the notes and meetings do not come, or come too late: the owner starts the meeting all the
  // same, and can still leave out a kind whole.
  for (const sources of ["fail", "slow"] as const) {
    test(`a meeting starts when its sources ${sources}`, async ({ page }) => {
      const { copilot } = await fakeServer(page)
      copilot.sources = sources
      await page.goto("/meetings")
      await page.getByRole("button", { name: "Record" }).first().click()
      const dialog = page.getByRole("dialog", { name: "Record a meeting" })
      await dialog.getByRole("radio", { name: /In person/ }).check()
      await dialog.getByRole("button", { name: "What suggestions read" }).click()
      await dialog.getByRole("switch", { name: "Notes" }).click()
      await dialog.getByRole("button", { name: "Start recording" }).click()
      await expect(page.getByRole("region", { name: "Recording" })).toBeVisible()
      expect(copilot.leftOut).toMatchObject({ all_notes: true, memory: false })
    })
  }

  // Scenario: what the owner leaves out while it records is not kept: a press made meanwhile asks nothing, as it would
  // read what they left out, and the switch goes back to what is kept.
  test("a press asks nothing when what is left out was not kept", async ({ page, isMobile }) => {
    const { copilot, button } = await startWithNote(page, isMobile, "")
    copilot.refuseLeftOut = true
    await page.getByRole("button", { name: "What suggestions read" }).click()
    const memory = page.getByRole("switch", { name: "What Hypomnema remembers about you" })
    const release = copilot.hold()
    await memory.click()
    await expect(memory).not.toBeChecked()
    await button.click()
    release()
    await expect(memory).toBeChecked()
    await expect(page.getByText("The database is busy.").first()).toBeVisible()
    expect(copilot.asked).toHaveLength(0)

    await button.click()
    await expect.poll(() => copilot.asked).toHaveLength(1)
  })

  // Scenario: the owner leaves something out and presses, then leaves more out while the first is still being saved: the
  // press waits for that one too, and asks nothing when it is not kept.
  for (const later of ["kept", "refused"] as const) {
    test(`a press waits for what is left out after it, ${later}`, async ({ page, isMobile }) => {
      const { calls, copilot, button } = await startWithNote(page, isMobile, "")
      const saves = () => calls.filter((c) => c.includes("/left-out"))
      await page.getByRole("button", { name: "What suggestions read" }).click()
      const memory = page.getByRole("switch", { name: "What Hypomnema remembers about you" })

      const releaseFirst = copilot.hold()
      await page.getByRole("switch", { name: "Notes" }).click()
      await expect.poll(saves).toHaveLength(1)
      await button.click()
      const releaseLater = copilot.hold()
      await memory.click()
      releaseFirst()
      await expect.poll(saves).toHaveLength(2)
      copilot.refuseLeftOut = later === "refused"
      releaseLater()

      if (later === "refused") {
        await expect(memory).toBeChecked()
        await expect(button).toBeEnabled()
        expect(copilot.asked).toHaveLength(0)
      } else {
        await expect.poll(() => copilot.askedWithout).toHaveLength(1)
        expect(copilot.askedWithout[0]).toEqual({ ...nothingOut, all_notes: true, memory: true })
      }
    })
  }

  // Scenario: two pages show the meeting. The other one leaves a note out while this one, which has not read that yet,
  // leaves out the past meetings: the note stays out, this page says so and asks nothing, and shows what is kept, from
  // which the owner chooses again.
  test("two pages leave sources out at once", async ({ page, isMobile }) => {
    const { calls, copilot, button } = await startWithNote(page, isMobile, "")
    await page.getByRole("button", { name: "What suggestions read" }).click()
    const past = page.getByRole("switch", { name: "Past meetings" })
    const other = { ...nothingOut, notes: ["suppliers.md"] }

    const release = copilot.hold()
    await past.click()
    await expect.poll(() => calls.filter((c) => c.includes("/left-out"))).toHaveLength(1)
    copilot.leftOut = other
    await button.click()
    release()
    await expect(page.getByRole("checkbox", { name: "suppliers.md" })).not.toBeChecked()
    await expect(past).toBeChecked()
    await expect(page.getByText("changed elsewhere").first()).toBeVisible()
    await expect(button).toBeEnabled()
    expect(copilot.leftOut).toEqual(other)
    expect(copilot.asked).toHaveLength(0)

    await past.click()
    await button.click()
    await expect.poll(() => copilot.askedWithout).toEqual([{ ...other, all_meetings: true }])
  })

  // Scenario: the owner turns the tablet, or resizes the window, with a prep note not saved yet: the page goes from a
  // tab to a panel and keeps it. They save it and go on typing meanwhile: what they typed since stays too.
  test("a prep note not saved yet is kept", async ({ page }) => {
    const { calls, copilot } = await startWithNote(page, true, "Original")
    const note = page.getByLabel("Prep note", { exact: true })
    const save = page.getByRole("button", { name: "Save" })
    await note.fill("First")
    await page.setViewportSize({ width: 844, height: 900 })
    await expect(page.getByRole("tab", { name: "Suggestions" })).toHaveCount(0)
    await expect(note).toHaveValue("First")

    const release = copilot.hold()
    await save.click()
    await expect.poll(() => calls).toContainEqual(expect.stringMatching(/prep-note First$/))
    await note.fill("Second")
    release()
    await expect(page.getByText("Prep note saved")).toBeVisible()
    await expect(note).toHaveValue("Second")
    await save.click()
    await expect.poll(() => calls).toContainEqual(expect.stringMatching(/prep-note Second$/))
    await expect(save).toBeDisabled()
  })

  // Scenario: the owner loads the page again and presses before the thread is read: the new press comes after the
  // answer kept before it, and the button stays off while it is written.
  test("a press before the thread is read comes last", async ({ page, isMobile }) => {
    const { copilot, button } = await startWithNote(page, isMobile, "")
    const entry = page.getByTestId("suggestion")
    await button.click()
    await expect(entry).toHaveCount(1)
    Object.assign(copilot.answers[0]!, { state: "done", text: "“Yes, let's start.”" })
    await expect(button).toBeEnabled()

    const release = copilot.hold()
    await page.reload()
    if (isMobile) await page.getByRole("tab", { name: "Suggestions" }).click()
    await button.click()
    await expect(entry).toHaveCount(1)
    release()
    await expect(entry).toHaveCount(2)
    await expect(entry.nth(0)).toContainText("let's start")
    await expect(entry.nth(1).getByText("Writing…")).toBeAttached()
    await expect(button).toBeDisabled()
  })

  // startOnline records a meeting online with what is shared, a tab unless said, and opens the suggestions.
  async function startOnline(page: Page, surface = "browser") {
    await page.setViewportSize({ width: 1440, height: 900 })
    await page.addInitScript({ content: `window.__surface = "${surface}"` })
    await page.addInitScript({ content: sharedTab })
    const server = await fakeServer(page, { heardBy: { mic: "soniox", tab: "soniox" } })
    await page.goto("/meetings")
    await page.getByRole("button", { name: "Record" }).first().click()
    const dialog = page.getByRole("dialog", { name: "Record a meeting" })
    await expect(dialog).toContainText("Assist and typed questions send a picture of the tab.")
    await shot(page, "record-dialog-online")
    await dialog.getByRole("button", { name: "Start recording" }).click()
    await expect(page.getByTestId("transcript-line")).toHaveCount(2)

    return server
  }

  // Scenario: the owner uses the rest of the thread (issue #3006): each button is asked as itself and shows by its
  // name, Tell me more is under a whole answer and off while another is written, a typed question shows by its words.
  // Without a shared tab no picture is taken.
  test("the owner presses every button and asks a question", async ({ page, isMobile }) => {
    const { copilot } = await startWithNote(page, isMobile, "We ship on the 14th.")
    const entry = page.getByTestId("suggestion")
    const answer = async (text: string) => {
      const n = copilot.answers.length - 1
      Object.assign(copilot.answers[n]!, { state: "done", text })
      await expect(entry.nth(n).getByRole("button", { name: "Copy" })).toBeVisible()
    }

    await expect(page.getByText("Loading…")).toHaveCount(0)
    await shot(page, "thread-before")
    for (const [button, shown, text] of [
      [
        "Assist",
        "Assist",
        "**Answer the open question:** nobody has said who starts. Say: “I can take the first point.”",
      ],
      [
        "Follow-up questions",
        "Follow-up",
        "- “Which open point blocks the launch?”\n- “Who signs off the pricing page?”\n- “Is the 14th still safe?”",
      ],
      [
        "Recap",
        "Recap",
        "- **Ý chính:** bắt đầu rà soát ra mắt; trang giá là phần duy nhất còn lại.\n- **Việc cần làm:** chưa ai nhận.\n- **Câu hỏi mở:** ai viết ghi chú phát hành?",
      ],
    ] as const) {
      await page.getByRole("button", { name: button, exact: true }).click()
      await expect(entry.last()).toContainText(shown)
      await expect(entry.last().getByText("Writing…")).toBeAttached()
      await answer(text)
      await shot(page, `thread-${shown.toLowerCase()}`)
    }

    const more = page.getByRole("button", { name: "Tell me more" })
    await expect(more).toHaveCount(3)
    await more.last().click()
    await expect(entry).toHaveCount(4)
    await expect(entry.last()).toContainText("Tell me more")
    await expect(more).toHaveCount(3)
    for (const one of await more.all()) await expect(one).toBeDisabled()
    await answer("The pricing page waits for legal, so ask for a date, not only a name.")
    await shot(page, "thread-tell-me-more")

    const field = page.getByRole("textbox", { name: "Ask a question" })
    await expect(field).toHaveAttribute("placeholder", "Ask about the conversation")
    await field.fill("  Ai viết ghi chú phát hành? ")
    await field.press("Enter")
    await expect(field).toHaveValue("")
    await expect(entry.last()).toContainText("Ai viết ghi chú phát hành?")
    await answer("Chưa ai nhận. Bạn có thể đề nghị **Kai**.")
    await expect(page.getByText("Sent with a picture")).toHaveCount(0)
    expect(copilot.asked).toEqual([
      { action: "assist" },
      { action: "follow_up" },
      { action: "recap" },
      { action: "tell_me_more" },
      { action: "question", question: "Ai viết ghi chú phát hành?" },
    ])
    expect(await fits(page)).toBe(true)
    await shot(page, "thread-question")
  })

  // Scenario: the keys of the field (issue #3006): Enter on an empty field sends nothing, an input method's Enter ends
  // its word, Ctrl with Enter is Assist and leaves what is typed, and nothing is sent while an answer is written. The
  // words come back when the server refuses them or another page's answer is being written.
  test("the owner types a question", async ({ page, isMobile }) => {
    const { copilot } = await startWithNote(page, isMobile, "")
    const field = page.getByRole("textbox", { name: "Ask a question" })
    const send = page.getByRole("button", { name: "Send" })
    const entry = page.getByTestId("suggestion")
    const whole = () => Object.assign(copilot.answers.at(-1)!, { state: "done", text: "Yes." })

    await field.press("Enter")
    await field.fill("   ")
    await field.press("Enter")
    await expect(send).toBeDisabled()
    await field.fill("Ai")
    await field.dispatchEvent("keydown", { key: "Enter", isComposing: true })
    expect(copilot.asked).toEqual([])

    await field.press("Control+Enter")
    await expect(entry).toHaveCount(1)
    await expect(entry).toContainText("Assist")
    await expect(field).toHaveValue("Ai")
    await field.press("Enter")
    await field.press("Control+Enter")
    expect(copilot.asked).toEqual([{ action: "assist" }])
    whole()
    await expect(send).toBeEnabled()

    copilot.refuse = true
    await send.click()
    await expect(page.getByText("The database is busy.")).toBeVisible()
    await expect(field).toHaveValue("Ai")
    copilot.refuse = false

    // Another page asked meanwhile: its answer is told, and these words were not asked.
    copilot.crossed = true
    await send.click()
    await expect(field).toHaveValue("Ai")
    await expect(entry).toHaveCount(1)
    copilot.crossed = false

    await send.click()
    await expect(entry).toHaveCount(2)
    await expect(field).toHaveValue("")
  })

  // Scenario: online, Assist and a typed question send one picture of the shared tab each, no other button does (issue
  // #3006). The thread says so with a small preview, which another load of the page no longer has. A model that reads
  // no picture is answered without it, and the thread then says nothing of one. Stopping the meeting stops the tab's
  // picture with its sound.
  test("the owner asks with a picture of the tab", async ({ page, isMobile }) => {
    test.skip(isMobile, "a phone cannot share a tab")
    const { copilot } = await startOnline(page)
    const entry = page.getByTestId("suggestion")
    const field = page.getByRole("textbox", { name: "Ask a question" })
    const sent = page.getByRole("button", { name: "Sent with a picture of the tab" })
    const whole = async (text: string) => {
      const n = copilot.answers.length - 1
      Object.assign(copilot.answers[n]!, { state: "done", text })
      await expect(entry.nth(n).getByRole("button", { name: "Copy" })).toBeVisible()
    }

    await expect(field).toHaveAttribute("placeholder", "Ask about your screen or conversation")
    await page.getByRole("button", { name: "What should I say?" }).click()
    await expect(entry).toHaveCount(1)
    await whole("“Yes, let's start.”")

    await field.fill("How many tickets were left in March?")
    await field.press("Enter")
    await expect(entry).toHaveCount(2)
    await whole("**108** were left at the end of March.")
    await expect(sent).toHaveCount(1)
    await sent.hover()
    const preview = page.getByRole("img", { name: "The tab as it was sent" })
    await expect(preview).toBeVisible()
    expect(
      await preview.evaluate((i: { naturalWidth: number; naturalHeight: number }) => [
        i.naturalWidth,
        i.naturalHeight,
      ]),
    ).toEqual([320, 180])
    await shot(page, "thread-picture")

    await page.getByRole("button", { name: "Assist", exact: true }).click()
    await expect(sent).toHaveCount(2)
    copilot.answers[2]!.picture = false
    await whole("“Shall we look at March first?”")
    await expect(sent).toHaveCount(1)

    expect(copilot.asked.map((a) => [a.action, a.picture !== undefined])).toEqual([
      ["what_should_i_say", false],
      ["question", true],
      ["assist", true],
    ])
    const size = await page.evaluate(
      `(async () => { const i = new Image(); i.src = "data:image/jpeg;base64,${copilot.asked[1]!.picture}"; await i.decode(); return [i.width, i.height] })()`,
    )
    expect(size).toEqual([1920, 1080])
    expect(await tabTracks(page)).toEqual(["audio live", "video live"])

    const bar = page.getByRole("region", { name: "Recording" })
    await bar.getByRole("button", { name: "Stop" }).click()
    await page.getByRole("alertdialog").getByRole("button", { name: "Stop and end" }).click()
    await expect(page.locator("[data-slot=meeting-player]")).toBeVisible()
    expect(await tabTracks(page)).toEqual(["audio ended", "video ended"])
  })

  // Scenario: the owner shares the whole screen with its sound, for a call in an app (#3005). It is recorded, and no
  // picture of what else is on the screen is sent, with Assist or a typed question.
  test("the owner shares the whole screen", async ({ page, isMobile }) => {
    test.skip(isMobile, "a phone cannot share its screen")
    const { copilot } = await startOnline(page, "monitor")
    const entry = page.getByTestId("suggestion")
    const field = page.getByRole("textbox", { name: "Ask a question" })
    await expect(field).toHaveAttribute("placeholder", "Ask about the conversation")
    expect(await tabTracks(page)).toEqual(["audio live", "video ended"])

    await page.getByRole("button", { name: "Assist", exact: true }).click()
    await expect(entry).toHaveCount(1)
    Object.assign(copilot.answers[0]!, { state: "done", text: "“Yes.”" })
    await expect(entry.getByRole("button", { name: "Copy" })).toBeVisible()
    await field.fill("Who starts?")
    await field.press("Enter")
    await expect(entry).toHaveCount(2)

    expect(copilot.asked).toEqual([
      { action: "assist" },
      { action: "question", question: "Who starts?" },
    ])
    await expect(page.getByText("Sent with a picture")).toHaveCount(0)
  })

  // Scenario: the owner leaves the memory out and presses Assist; the save fails, and the switch is back, before the
  // tab's picture is taken: the press asks nothing, as they pressed with the memory out.
  test("a press with a picture asks nothing when what is left out was not kept", async ({
    page,
    isMobile,
  }) => {
    test.skip(isMobile, "a phone cannot share a tab")
    await page.addInitScript({
      content: `const grab = ImageCapture.prototype.grabFrame
ImageCapture.prototype.grabFrame = async function () {
  await new Promise((resolve) => (window.__takePicture = resolve))
  return grab.call(this)
}`,
    })
    const { copilot } = await startOnline(page)
    copilot.refuseLeftOut = true
    await page.getByRole("button", { name: "What suggestions read" }).click()
    const memory = page.getByRole("switch", { name: "What Hypomnema remembers about you" })
    const assist = page.getByRole("button", { name: "Assist", exact: true })

    const release = copilot.hold()
    await memory.click()
    await assist.click()
    release()
    await expect(memory).toBeChecked()
    await page.evaluate("window.__takePicture()")
    await expect(assist).toBeEnabled()
    expect(copilot.asked).toHaveLength(0)

    await page.getByRole("button", { name: "What should I say?" }).click()
    await expect.poll(() => copilot.asked).toHaveLength(1)
  })

  // Scenario: the page is loaded again after a picture was sent: the thread says there was one, without the preview.
  test("a page loaded again has no preview", async ({ page, isMobile }) => {
    test.skip(isMobile, "a phone cannot share a tab")
    const { copilot } = await startOnline(page)
    await page.getByRole("button", { name: "Assist", exact: true }).click()
    await expect(page.getByTestId("suggestion")).toHaveCount(1)
    Object.assign(copilot.answers[0]!, { state: "done", text: "“Yes.”" })
    page.on("dialog", (d) => void d.accept())
    await page.reload()

    await expect(page.getByTestId("suggestion")).toContainText("Sent with a picture of the tab")
    await expect(page.getByRole("button", { name: "Sent with a picture of the tab" })).toHaveCount(
      0,
    )
  })

  // Scenario: the answer comes whole while the owner records (the picture of it), then the next ones fail (issue
  // #3006): one says why and has no text, one ended early keeps what came and says it is not whole, neither can be
  // copied, and the button works again after each. A press the server refuses says so and leaves nothing in the
  // thread. The recording goes on all the while and ends as before.
  test("a suggestion fails and the recording goes on", async ({ page, isMobile }) => {
    const { copilot, button } = await startWithNote(page, isMobile, "")
    const entry = page.getByTestId("suggestion")
    const bar = page.getByRole("region", { name: "Recording" })

    await button.click()
    await expect(entry).toHaveCount(1)
    Object.assign(copilot.answers[0]!, {
      state: "done",
      text: "“Yes, let's start. Who wants to take us through the open points?”",
    })
    await expect(entry.getByRole("button", { name: "Copy" })).toBeVisible()
    await shot(page, "suggestions-answered")

    await button.click()
    await expect(entry).toHaveCount(2)
    Object.assign(copilot.answers[1]!, {
      state: "failed",
      failure: "Rate limited. Wait a moment and try again.",
    })
    await expect(entry.nth(1)).toContainText("No answer")
    await expect(entry.nth(1)).toContainText("Rate limited. Wait a moment and try again.")
    await expect(entry.nth(1).getByRole("button", { name: "Copy" })).toHaveCount(0)
    await shot(page, "suggestions-failed")

    await button.click()
    await expect(entry).toHaveCount(3)
    Object.assign(copilot.answers[2]!, {
      state: "cut_short",
      text: "“Before we",
      failure: "AI error: the model's answer ended early. Try again.",
    })
    await expect(entry.nth(2)).toContainText("Before we")
    await expect(entry.nth(2)).toContainText("This answer is not whole")
    await expect(entry.nth(2).getByRole("button", { name: "Copy" })).toHaveCount(0)
    await shot(page, "suggestions-cut-short")

    copilot.refuse = true
    await button.click()
    await expect(page.getByText("The database is busy.")).toBeVisible()
    await expect(entry).toHaveCount(3)
    await expect(button).toBeEnabled()
    expect(await fits(page)).toBe(true)

    await expect(bar).toBeVisible()
    await bar.getByRole("button", { name: "Stop" }).click()
    await page.getByRole("alertdialog").getByRole("button", { name: "Stop and end" }).click()
    await expect(page.locator("[data-slot=meeting-player]")).toBeVisible()
  })

  // Scenario: the picked model has no account left, or is no longer served (issue #3006): the thread names it and the
  // setting, in the server's words, and the recording goes on.
  test("a suggestion's model cannot be asked", async ({ page, isMobile }) => {
    const { copilot, button } = await startWithNote(page, isMobile, "")
    const entry = page.getByTestId("suggestion")
    const setting = "under Suggestions model in Meetings → Settings, then try again."

    for (const [i, [name, failure]] of [
      [
        "suggestions-model-no-account",
        `No account that can be used is left for claude-subscription/claude-opus-5-5. Connect or enable one on Settings → Gateway, or pick another model ${setting}`,
      ],
      [
        "suggestions-model-not-served",
        `The gateway serves no chat model named codex/gpt-gone. Pick another ${setting}`,
      ],
    ].entries()) {
      await button.click()
      await expect(entry).toHaveCount(i + 1)
      Object.assign(copilot.answers[i]!, { state: "failed", failure })
      await expect(entry.nth(i)).toContainText(failure)
      await expect(button).toBeEnabled()
      await entry.nth(i).scrollIntoViewIfNeeded()
      expect(await fits(page)).toBe(true)
      await shot(page, name)
    }

    await expect(page.getByRole("region", { name: "Recording" })).toBeVisible()
  })

  // Scenario: no speech-to-text provider can hear the meeting live (issue #1732: Soniox and ElevenLabs are both
  // asked): the server ends the track with unavailable, and the meeting's page says the recording stopped and where to
  // add a key of either, on the light theme as on the dark.
  test("a recording stops when no provider can hear it live", async ({ page }) => {
    await fakeServer(page, { stopWith: "unavailable" })
    await page.goto("/meetings")

    await page.getByRole("button", { name: "Record" }).first().click()
    const dialog = page.getByRole("dialog", { name: "Record a meeting" })
    await dialog.getByRole("radio", { name: /In person/ }).check()
    await dialog.getByRole("button", { name: "Start recording" }).click()

    const left = page.getByTestId("not-recording")
    await expect(left).toContainText(/No speech-to-text provider can hear it live/)
    await expect(left).toContainText(
      "Add a Soniox or ElevenLabs key on Settings → Gateway → Audio.",
    )
    expect(await fits(page)).toBe(true)
    await shot(page, "meetings-recording-unavailable")

    await page.evaluate(`localStorage.setItem("theme", "light")`)
    await page.evaluate(`document.documentElement.classList.remove("dark")`)
    await expect(page.locator("html")).not.toHaveClass(/dark/)
    await expect(left).toContainText(/No speech-to-text provider can hear it live/)
    await shot(page, "meetings-recording-unavailable-light")
  })

  // Scenario: the owner pauses a meeting for a private moment (issue #1153): the bar says Paused with a still dot, the
  // timer stops and the socket is finished; Resume opens a socket where the audio sent ended, so the transcript goes
  // on in the same meeting without the pause, and the timer goes on. Stop ends the meeting while paused.
  test("the owner pauses and resumes a recording", async ({ page }) => {
    const { calls, sockets } = await fakeServer(page)
    await page.goto("/meetings")
    await page.getByRole("button", { name: "Record" }).first().click()
    const dialog = page.getByRole("dialog", { name: "Record a meeting" })
    await dialog.getByRole("radio", { name: /In person/ }).check()
    await dialog.getByRole("button", { name: "Start recording" }).click()

    const bar = page.getByRole("region", { name: "Recording" })
    const timer = bar.getByRole("timer")
    await expect(page.getByTestId("transcript-line")).toHaveCount(1)
    await expect(timer).not.toHaveText("0:00")
    await bar.getByRole("button", { name: "Pause" }).click()

    await expect(bar).toContainText("Paused")
    await expect(bar.getByRole("button", { name: "Pause" })).toHaveCount(0)
    const paused = await timer.textContent()
    await page.waitForTimeout(2_500)
    await expect(timer).toHaveText(paused!)
    expect(sockets).toHaveLength(1)
    await shot(page, "meetings-recording-paused")

    await bar.getByRole("button", { name: "Resume" }).click()
    await expect(bar).toContainText("Recording")
    await expect.poll(() => sockets.length).toBe(2)
    const [pausedMin, pausedSec] = paused!.split(":").map(Number)
    const offset = Number(sockets[1]!.split(" ")[2])
    // The new socket starts where the audio sent ended, within the second the timer shows.
    expect(offset).toBeGreaterThanOrEqual((pausedMin! * 60 + pausedSec!) * 1_000)
    expect(offset).toBeLessThan((pausedMin! * 60 + pausedSec! + 1) * 1_000)
    await expect(timer).not.toHaveText(paused!)
    await expect(page.getByTestId("transcript-line")).toHaveCount(2)

    await bar.getByRole("button", { name: "Pause" }).click()
    await expect(bar).toContainText("Paused")
    await bar.getByRole("button", { name: "Stop" }).click()
    await page.getByRole("alertdialog").getByRole("button", { name: "Stop and end" }).click()
    await expect(page.locator("[data-slot=meeting-player]")).toBeVisible()
    expect(calls.filter((c) => c.endsWith("/end"))).toHaveLength(1)
  })

  // Scenario: the owner mutes their microphone while the meeting records (issue #1155): Mute mic finishes only the
  // microphone's socket and stills its meter; online the tab's socket goes on and the timer runs. Pause and Resume
  // leave the microphone muted, Resume opening the tab only; Unmute mic opens a microphone socket at the meeting's
  // time, so its words land where they were said. On a phone, which records the microphone alone, the button is
  // there too.
  test("the owner mutes the microphone while the meeting records", async ({ page, isMobile }) => {
    if (!isMobile) await page.addInitScript({ content: sharedTab })
    await page.addInitScript({ content: micMeterWatch })
    const { sockets, finished } = await fakeServer(page)
    await page.goto("/meetings")
    await page.getByRole("button", { name: "Record" }).first().click()
    await page
      .getByRole("dialog", { name: "Record a meeting" })
      .getByRole("button", { name: "Start recording" })
      .click()

    const bar = page.getByRole("region", { name: "Recording" })
    const timer = bar.getByRole("timer")
    const tabs = () => sockets.filter((x) => x.includes(" tab "))
    const mics = () => sockets.filter((x) => x.includes(" mic "))
    await expect(page.getByTestId("transcript-line")).toHaveCount(isMobile ? 1 : 2)
    // The fake microphone's beeps light its meter.
    await expect.poll(() => micLit(page), { timeout: 10_000 }).toBeGreaterThan(0)
    await expect(bar.getByRole("button", { name: "Mute mic" })).toHaveAttribute(
      "aria-pressed",
      "false",
    )
    expect(await fits(page)).toBe(true)
    await shot(page, "meetings-recording-mic-on")

    await bar.getByRole("button", { name: "Mute mic" }).click()
    const unmute = bar.getByRole("button", { name: "Unmute mic" })
    await expect(unmute).toHaveAttribute("aria-pressed", "true")
    await expect.poll(() => finished).toEqual(mics())
    expect(finished).toHaveLength(1)
    await expect(bar).toContainText("Recording")
    const muted = await timer.textContent()
    // Over a few beeps the microphone's meter never lights while the timer runs on.
    await micLit(page, true)
    await page.waitForTimeout(2_400)
    expect(await micLit(page)).toBe(0)
    await expect(timer).not.toHaveText(muted!)
    expect(mics()).toHaveLength(1)
    expect(await fits(page)).toBe(true)
    await shot(page, "meetings-recording-mic-muted")

    await bar.getByRole("button", { name: "Pause" }).click()
    await expect(bar).toContainText("Paused")
    await expect(unmute).toHaveAttribute("aria-pressed", "true")
    await shot(page, "meetings-recording-paused-muted")
    await bar.getByRole("button", { name: "Resume" }).click()
    await expect(bar).toContainText("Recording")
    if (!isMobile) await expect.poll(() => tabs().length).toBe(2)
    await page.waitForTimeout(500)
    expect(mics()).toHaveLength(1)

    await unmute.click()
    await expect(bar.getByRole("button", { name: "Mute mic" })).toHaveAttribute(
      "aria-pressed",
      "false",
    )
    await expect.poll(() => mics().length).toBe(2)
    const shown = (await timer.textContent())!.split(":").map(Number)
    const offset = Number(mics()[1]!.split(" ")[2])
    // The microphone opens at the meeting's time: the timer's, not where its audio was muted.
    expect(offset).toBeGreaterThan((shown[0]! * 60 + shown[1]! - 2) * 1_000)
    expect(offset).toBeLessThan((shown[0]! * 60 + shown[1]! + 1) * 1_000)
    await micLit(page, true)
    await expect.poll(() => micLit(page), { timeout: 10_000 }).toBeGreaterThan(0)

    await bar.getByRole("button", { name: "Pause" }).click()
    await expect(bar).toContainText("Paused")
    await shot(page, "meetings-recording-paused-mic-on")
    await bar.getByRole("button", { name: "Stop" }).click()
    await page.getByRole("alertdialog").getByRole("button", { name: "Stop and end" }).click()
    await expect(page.locator("[data-slot=meeting-player]")).toBeVisible()
  })

  // Scenario: online, on a computer: the microphone and the shared tab are two tracks, each with its meter and its
  // socket; the microphone is the owner, "You", the tab's voice "Speaker 1"; the tab's line, said first, is read
  // first though it was kept second.
  test("the owner records an online meeting with the shared tab", async ({ page, isMobile }) => {
    test.skip(isMobile, "a phone cannot share a tab's sound")
    await page.addInitScript({ content: sharedTab })
    const { calls, sockets } = await fakeServer(page)
    await page.goto("/meetings")

    await page.getByRole("button", { name: "Record" }).first().click()
    const dialog = page.getByRole("dialog", { name: "Record a meeting" })
    await dialog.getByRole("button", { name: "Start recording" }).click()

    const bar = page.getByRole("region", { name: "Recording" })
    await expect(bar.getByTestId("meter-mic")).toContainText("You")
    await expect(bar.getByTestId("meter-tab")).toContainText("Meeting tab")
    const transcript = page.getByRole("list", { name: "Live transcript" })
    await expect(transcript.getByTestId("transcript-line")).toHaveText([
      "Kai here, the landing page is on staging.",
      "Shall we start the launch review?",
    ])
    await expect(transcript.getByTestId("transcript-turn").nth(0)).toContainText("Speaker 1")
    await expect(transcript.getByTestId("transcript-turn").nth(1)).toContainText("You")
    expect(calls).toContain("POST /meetings/live online auto ")
    expect(sockets.map((x) => x.split(" ").slice(1).join(" ")).toSorted()).toEqual([
      "mic 0",
      "tab 0",
    ])
    await shot(page, "meetings-recording-online")

    await bar.getByRole("button", { name: "Stop" }).click()
    await page.getByRole("alertdialog").getByRole("button", { name: "Stop and end" }).click()
    await expect(page.locator("[data-slot=meeting-player]")).toBeVisible()
  })

  // Scenario: a meeting was left recording (its tab was closed): its page says so with what was kept and offers
  // Resume recording, which records again where the meeting was, on its clock, or End.
  test("the owner resumes a meeting left recording", async ({ page }) => {
    const { world: w, sockets } = await fakeServer(page)
    w.meetings.unshift(
      meeting("mtg_left", "Design review", {
        state: "recording",
        source: "live",
        kind: "in_person",
        provider: undefined,
        size: 0,
        duration_ms: 65_000,
        notes: { state: "waiting", summary: "", sections: [] },
      }),
    )
    await page.goto("/meetings/mtg_left")

    const left = page.getByTestId("not-recording")
    await expect(left).toContainText("left recording at 1:05")
    await expect(left.getByRole("button", { name: "End meeting" })).toBeVisible()
    await shot(page, "meetings-left-recording")
    await left.getByRole("button", { name: "Resume recording" }).click()

    const bar = page.getByRole("region", { name: "Recording" })
    await expect(bar).toBeVisible()
    await expect(bar.getByRole("timer")).toContainText(/^1:0[5-9]$/)
    await expect(page.getByTestId("transcript-line")).toHaveText([
      "Shall we start the launch review?",
    ])
    expect(sockets).toEqual(["mtg_left mic 65000"])
    await expect(page.getByTestId("transcript-turn")).toContainText("1:08")

    await bar.getByRole("button", { name: "Stop" }).click()
    await page.getByRole("alertdialog").getByRole("button", { name: "Stop and end" }).click()
    await expect(page.locator("[data-slot=meeting-player]")).toBeVisible()
  })
})
