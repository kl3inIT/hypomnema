import { describe, expect, it } from "vitest"

import type { Meeting } from "@/api/generated/types.gen"

import {
  actionsText,
  addWords,
  byDay,
  clock,
  listOf,
  ownWords,
  prepNoteSchema,
  recordingFilename,
  cutQuestion,
  cutUserName,
  putAnswer,
  sameName,
  stageOf,
  stepsOf,
  anyLeftOut,
  leftOutText,
  nothingLeftOut,
  withName,
} from "./meetings-state"

function meeting(over: Partial<Meeting> = {}): Meeting {
  return {
    id: "mtg_1",
    title: "Weekly sync",
    titled: true,
    people: [],
    file_name: "sync.m4a",
    media_type: "audio/mp4",
    size: 10,
    duration_ms: 42 * 60_000,
    state: "transcribed",
    source: "upload",
    created_at: "2026-11-17T09:30:00Z",
    notes: { state: "ready", summary: "", sections: [] },
    speakers: [
      { track: "file", label: "1", name: "Kai", named: true, owner: false, talk_ms: 1, share: 0.5 },
      {
        track: "file",
        label: "2",
        name: "Speaker 2",
        named: false,
        owner: false,
        talk_ms: 1,
        share: 0.5,
      },
    ],
    actions: 5,
    open_actions: 3,
    ...over,
  }
}

describe("meetings", () => {
  it.each([
    [
      '  ..Họp tuần 12: <>"/\\|?*\u0000\u001f\u007f\u0085..  ',
      "sync.m4a",
      "audio/mp4",
      "Họp tuần 12",
      "m4a",
    ],
    ["Họp tuần 12", "some.path/sync.MP3", "audio/wav", "Họp tuần 12", "MP3"],
    ["Town hall", "town.hall.webm", "audio/wav", "Town hall", "webm"],
    ["Roadmap", "recording.mov", "video/quicktime", "Roadmap", "mov"],
    ["", "meeting", "audio/ogg; codecs=opus", "Meeting recording", "ogg"],
    [" .? ", "folder.v2/meeting", "audio/x-wav", "Meeting recording", "wav"],
    ["Planning", "meeting.", "audio/mp4", "Planning", "m4a"],
    ["Planning", ".recording", "application/octet-stream", "Planning", "bin"],
  ])("names a recording titled %j uploaded as %j", (title, file_name, media_type, name, ext) => {
    expect(recordingFilename(meeting({ title, file_name, media_type }))).toBe(
      `${name} - 2026-11-17.${ext}`,
    )
  })

  // The list groups meetings under Today, Yesterday and Earlier, as Granola and Otter do, keeping their order.
  it("groups meetings by day", () => {
    const now = new Date(2026, 10, 17, 18, 0).getTime()
    const at = (d: number, h: number) => new Date(2026, 10, d, h, 0).toISOString()
    const groups = byDay(
      [
        { created_at: at(17, 9) },
        { created_at: at(16, 23) },
        { created_at: at(16, 8) },
        { created_at: at(2, 9) },
      ],
      now,
    )

    expect(groups.map((g) => [g.day, g.meetings.length])).toEqual([
      ["Today", 1],
      ["Yesterday", 2],
      ["Earlier", 1],
    ])
  })

  // The steps say where the work stands; a failure marks its own step, not the others.
  it("shows the steps of a meeting's work", () => {
    expect(stepsOf(meeting({ state: "transcribing", speakers: [] })).map((s) => s.state)).toEqual([
      "done",
      "now",
      "waiting",
    ])
    expect(stepsOf(meeting({ notes: { state: "writing", summary: "", sections: [] } }))).toEqual([
      { name: "Uploaded", state: "done" },
      { name: "Transcribed · 2 speakers", state: "done" },
      { name: "Writing notes", state: "now" },
    ])
    expect(stageOf(meeting({ state: "failed" }))).toBe("failed")
    expect(stageOf(meeting({ notes: { state: "failed", summary: "", sections: [] } }))).toBe(
      "notes_failed",
    )
  })

  it("says the actions, the times and the lists the owner types", () => {
    expect(actionsText(meeting())).toBe("3 open of 5")
    expect(actionsText(meeting({ open_actions: 0 }))).toBe("All 5 done")
    expect(actionsText(meeting({ actions: 0, open_actions: 0 }))).toBe("None")
    expect(clock(64_000)).toBe("1:04")
    expect(clock(3_725_000)).toBe("1:02:05")
    expect(listOf("Laura,  Kai\nMinh,,")).toEqual(["Laura", "Kai", "Minh"])
    expect(sameName("  laura ", "Laura")).toBe(true)
  })

  // Issue #747: the owner's words are those of the list that are the owner's; typing several at once adds each
  // once, in any case, and a word too long for the list is left out.
  it("adds the words the owner types to the owner's list", () => {
    const own = ownWords([
      { word: "MapOps", from: "owner", sent: true },
      { word: "Laura", from: "speaker", sent: true },
      { word: "ĐKSD", from: "owner", sent: true },
    ])
    expect(own).toEqual(["MapOps", "ĐKSD"])
    expect(addWords(own, ` mapops, Hypomnema,\nhypomnema, ${"x".repeat(101)}`)).toEqual([
      "MapOps",
      "ĐKSD",
      "Hypomnema",
    ])
  })
})

describe("putAnswer", () => {
  const answer = (n: number, text: string) => ({
    id: `mta_${n}`,
    n,
    action: "what_should_i_say" as const,
    picture: false,
    state: "writing" as const,
    text,
    created_at: "2026-12-26T10:00:05Z",
  })

  // Two of one millisecond have the same time: the server's number orders them.
  it("puts an answer read later before the ones asked after it", () => {
    const all = putAnswer(putAnswer([], answer(2, "")), answer(1, "Yes"))

    expect(all.map((a) => a.n)).toEqual([1, 2])
  })

  it("keeps the answers in the order asked and each as it was last told", () => {
    const two = putAnswer(putAnswer([], answer(1, "")), answer(2, ""))

    expect(putAnswer(two, answer(1, "Yes")).map((a) => [a.n, a.text])).toEqual([
      [1, "Yes"],
      [2, ""],
    ])
  })
})

// A question's 10,000 characters are counted as the server counts them, and the spaces it takes off are not.
it("cutQuestion keeps what the server takes", () => {
  const most = `${"a".repeat(9_999)}𠮷`
  expect(cutQuestion(most)).toBe(most)
  expect(cutQuestion(`  ${most}b`)).toBe(`  ${most}`)
})

// A name pasted with spaces before it keeps its 50 characters: the server takes the spaces off, then counts.
it("counts the owner's name without the spaces before it", () => {
  expect(cutUserName(`  ${"𠮷".repeat(51)}`).trim()).toBe("𠮷".repeat(50))
  expect(cutUserName("Dan ")).toBe("Dan ")
})

// The server counts code points: a rare Han character is one, though two units of a JavaScript string.
it("takes a prep note of 10,000 characters as the server counts them", () => {
  expect(prepNoteSchema.safeParse(` ${"𠮷".repeat(10_000)}\n`).success).toBe(true)
  expect(prepNoteSchema.safeParse("𠮷".repeat(10_001)).error?.issues[0]?.message).toBe(
    "At most 10,000 characters.",
  )
})

it("says what the suggestions read, and leaves a name out and puts it back", () => {
  expect(leftOutText(nothingLeftOut)).toBe("All of it")
  expect(anyLeftOut(nothingLeftOut)).toBe(false)

  for (const part of [
    { memory: true },
    { all_notes: true },
    { all_meetings: true },
    { notes: ["a.md"] },
    { meetings: ["m1"] },
  ]) {
    expect(leftOutText({ ...nothingLeftOut, ...part })).toBe("Some left out")
  }

  const all = { ...nothingLeftOut, memory: true, all_notes: true, all_meetings: true }
  expect(leftOutText(all)).toBe("Only this meeting")

  expect(withName(["a.md"], "b.md", true)).toEqual(["a.md", "b.md"])
  expect(withName(["a.md", "b.md"], "a.md", false)).toEqual(["b.md"])
  expect(withName(["a.md"], "a.md", true)).toEqual(["a.md"])
})
