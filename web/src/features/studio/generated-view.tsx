import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { useNavigate } from "@tanstack/react-router"
import { Ban, Download, LoaderCircle, RotateCcw, Sparkles, Wand } from "lucide-react"
import { useState } from "react"

import "@/api/client"
import {
  cancelVideoGenerationMutation,
  getVideoGenerationQueryKey,
  getVideoProvidersOptions,
  listStudioItemsInfiniteQueryKey,
  makeVideoFinalMutation,
} from "@/api/generated/@tanstack/react-query.gen"
import type { VideoGeneration, VideoResolution } from "@/api/generated/types.gen"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Spinner } from "@/components/ui/spinner"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { clock } from "@/features/takes/take-state"
import { everyCall } from "@/lib/query-keys"
import { errorText } from "@/lib/server-error"
import { since } from "@/lib/time"

import { dollars, modeNames, tokenCount } from "./generate-state"
import { GenerateVideo } from "./generate-video"
import { LazyStudioPlayer } from "./lazy-studio-player"
import { ProviderError } from "./provider-error"
import {
  generatedPosterUrl,
  generatedVideoUrl,
  stateName,
  stateTone,
  useGeneration,
} from "./studio-state"

// GeneratedView is a video generated from a prompt on its own page (issue #2474, row 7), laid out as VideoView is: a
// bar with what it is and the MP4's download, then the player, from GET /video/generations/{id}/video.mp4 with
// ranges, beside or under what was asked and what the provider made. While the provider makes it, it says queued or
// being generated and reads again; one that failed says why in plain words (issue #2505, row 6). "Make again" opens
// the form with its settings and files (row 5; issue #2570, row 7), as LobeChat's "reuse settings" and Replicate's
// "Tweak it" do; the video made then shows in the Studio. A draft that succeeded offers "Make final" at the
// resolutions its model makes a final at, and one still queued at the provider can be cancelled (issue #2570, row 4),
// as BeyondPilot#1156's job panel does.
export function GeneratedView({ id }: { id: string }) {
  const read = useGeneration(id)
  const g = read.data
  const made = g?.state === "succeeded"
  const [again, setAgain] = useState(false)
  const navigate = useNavigate()

  return (
    <div className="flex min-h-0 min-w-0 flex-1 flex-col" data-testid="generated-view">
      <div className="flex h-11 shrink-0 items-center gap-2 border-b px-3">
        <Sparkles className="size-4 shrink-0 text-muted-foreground" aria-hidden />
        <p className="min-w-0 flex-1 truncate text-sm">
          <span className="font-medium">{g?.prompt ?? "Generated video"}</span>
          {made && g.video_seconds !== undefined && (
            <span className="ms-2 text-muted-foreground">{clock(g.video_seconds * 1000)}</span>
          )}
        </p>
        {g && (
          <Button variant="ghost" size="sm" aria-label="Make again" onClick={() => setAgain(true)}>
            <RotateCcw />
            <span className="max-sm:hidden">Make again</span>
          </Button>
        )}
        {made && (
          <Button
            variant="ghost"
            size="sm"
            nativeButton={false}
            render={
              <a
                href={generatedVideoUrl(id)}
                download={`${id}.mp4`}
                aria-label="Download the video"
              />
            }
          >
            <Download />
            <span className="max-sm:hidden">Download</span>
          </Button>
        )}
      </div>
      {!g ? (
        <div className="flex flex-1 items-center justify-center bg-muted px-6 py-10">
          <p
            role={read.isError ? "alert" : "status"}
            className="flex items-center gap-2 text-sm text-muted-foreground"
          >
            {!read.isError && <Spinner />}
            {read.isError ? errorText(read.error) : "Reading the video…"}
          </p>
        </div>
      ) : (
        // The container is the outer box: a container query styles what is inside it, not the container itself.
        <div className="@container/video flex min-h-0 min-w-0 flex-1">
          <div className="flex min-h-0 min-w-0 flex-1 flex-col @3xl/video:flex-row">
            <div className="flex min-h-0 min-w-0 flex-1 items-center justify-center bg-muted p-3">
              {made ? (
                <LazyStudioPlayer
                  src={generatedVideoUrl(id)}
                  poster={g.thumbnail ? generatedPosterUrl(id) : undefined}
                  label={`The video generated from: ${g.prompt}`}
                  testId="generated-player"
                />
              ) : (
                <Progress g={g} />
              )}
            </div>
            <div className="flex min-h-0 shrink-0 flex-col @3xl/video:w-96">
              {made && g.draft && <MakeFinal g={g} />}
              <Details g={g} />
            </div>
          </div>
        </div>
      )}
      {g && (
        <GenerateVideo
          open={again}
          onOpenChange={setAgain}
          from={g}
          onMade={() => void navigate({ to: "/studio" })}
        />
      )}
    </div>
  )
}

// Progress is a video the provider has not made: queued or being generated, or failed with the provider's reason.
function Progress({ g }: { g: VideoGeneration }) {
  if (g.state === "failed") {
    return (
      <div className="w-full max-w-xl">
        <ProviderError raw={g.error} />
      </div>
    )
  }

  return (
    // An Alert named Progress, as VideoView's Making names a revision being made.
    <div className="w-full max-w-xl">
      <Alert aria-label="Progress">
        <LoaderCircle className="animate-spin" />
        <AlertTitle>
          {g.state === "queued" ? "Queued at the provider" : "Being generated"}
        </AlertTitle>
        <AlertDescription>
          Asked {since(g.created_at)}. The control plane asks {g.provider} every ten seconds; the
          video plays here once it is downloaded.
          {g.error && <span className="mt-1 block">The last check failed: {g.error}</span>}
          {g.state === "queued" && <Cancel g={g} />}
        </AlertDescription>
      </Alert>
    </div>
  )
}

// Cancel cancels a video still queued at the provider, which deletes a task only then.
function Cancel({ g }: { g: VideoGeneration }) {
  const queryClient = useQueryClient()
  const cancel = useMutation({
    ...cancelVideoGenerationMutation(),
    onSuccess: (done) => {
      queryClient.setQueryData(getVideoGenerationQueryKey({ path: { generation_id: g.id } }), done)
      void queryClient.invalidateQueries({ queryKey: everyCall(listStudioItemsInfiniteQueryKey()) })
    },
  })

  return (
    <span className="mt-2 flex flex-col items-start gap-1">
      <Button
        variant="outline"
        size="sm"
        disabled={cancel.isPending}
        onClick={() => cancel.mutate({ path: { generation_id: g.id } })}
      >
        {cancel.isPending ? <Spinner data-icon="inline-start" /> : <Ban />}
        Cancel the {g.draft ? "draft" : "video"}
      </Button>
      {cancel.error && <span role="alert">{errorText(cancel.error)}</span>}
    </span>
  )
}

// MakeFinal makes a draft final at 1080p or 4K: the provider makes it again at full quality with the same prompt,
// files, ratio, length, seed and sound (BeyondPilot#1156's words), for 14 days after the draft was asked.
function MakeFinal({ g }: { g: VideoGeneration }) {
  const providers = useQuery(getVideoProvidersOptions())
  const c = providers.data?.providers.find((l) => l.provider === g.provider)?.capabilities
  const choices: VideoResolution[] = c?.final_resolutions.length
    ? c.final_resolutions
    : ["1080p", "4k"]
  const [resolution, setResolution] = useState<VideoResolution>()
  const chosen = resolution ?? choices[0] ?? "1080p"
  const until = new Date(new Date(g.created_at).getTime() + 14 * 24 * 3600 * 1000)
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const final = useMutation({
    ...makeVideoFinalMutation(),
    onSuccess: async (made) => {
      await queryClient.invalidateQueries({
        queryKey: everyCall(listStudioItemsInfiniteQueryKey()),
      })
      void navigate({ to: "/studio/generated/$generationId", params: { generationId: made.id } })
    },
  })
  const name = (r: VideoResolution) => (r === "4k" ? "4K" : r)

  return (
    <section
      aria-label="Make final"
      className="flex flex-col gap-2 border-t p-3 text-sm @3xl/video:border-s @3xl/video:border-t-0"
    >
      <h2 className="font-medium">Make final</h2>
      <p className="text-xs text-muted-foreground">
        The provider makes this draft again at full quality, with the same prompt, files, ratio,
        length, seed and sound. Possible until {until.toLocaleDateString()}.
      </p>
      <ToggleGroup
        aria-label="Final resolution"
        value={[chosen]}
        onValueChange={(next: string[]) => next[0] && setResolution(next[0] as VideoResolution)}
        variant="choice"
        size="sm"
        spacing={1}
      >
        {choices.map((r) => (
          <ToggleGroupItem key={r} value={r}>
            {name(r)}
          </ToggleGroupItem>
        ))}
      </ToggleGroup>
      <div>
        <Button
          size="sm"
          disabled={final.isPending}
          onClick={() =>
            final.mutate({ path: { generation_id: g.id }, body: { resolution: chosen } })
          }
        >
          {final.isPending ? <Spinner data-icon="inline-start" /> : <Wand />}
          Make final at {name(chosen)}
        </Button>
      </div>
      {final.error && <ProviderError raw={errorText(final.error)} />}
    </section>
  )
}

// Details are what was asked and what the provider made, as the review beside a video's player.
function Details({ g }: { g: VideoGeneration }) {
  const rows: [string, string | undefined][] = [
    ["Model", `${g.provider} · ${g.model}`],
    [
      "Made from",
      g.draft
        ? `${modeNames[g.mode]}, 480p draft`
        : g.draft_of
          ? `${modeNames[g.mode]}, final of a draft`
          : modeNames[g.mode],
    ],
    [
      "Length",
      g.video_seconds !== undefined
        ? clock(g.video_seconds * 1000)
        : g.duration === -1
          ? "Auto length"
          : g.duration
            ? `${g.duration} s asked`
            : undefined,
    ],
    ["Resolution", g.video_resolution || g.resolution],
    ["Ratio", g.video_ratio || g.ratio],
    ["Sound", g.audio === undefined ? undefined : g.audio ? "On" : "Off"],
    [
      "Seed",
      g.seed !== undefined
        ? String(g.seed)
        : g.requested_seed !== undefined
          ? `${g.requested_seed} asked`
          : undefined,
    ],
    [
      "Tokens",
      g.completion_tokens > 0
        ? tokenCount(g.completion_tokens) +
          (g.cost_usd === undefined ? "" : ` · ${dollars(g.cost_usd)}`)
        : undefined,
    ],
    [
      "Files",
      g.inputs.length ? g.inputs.map((i) => i.role.replace("_", " ")).join(", ") : undefined,
    ],
    ["Asked by", g.requested_by],
    ["Asked", new Date(g.created_at).toLocaleString()],
    ["Finished", g.finished_at && new Date(g.finished_at).toLocaleString()],
  ]

  return (
    <aside
      aria-label="Details"
      className="flex max-h-[55%] min-h-0 shrink-0 flex-col overflow-y-auto border-t @3xl/video:max-h-none @3xl/video:flex-1 @3xl/video:border-s @3xl/video:border-t-0"
    >
      <div className="flex items-center gap-2 border-b px-3 py-2">
        <h2 className="text-xs font-medium text-muted-foreground">Generated video</h2>
        <Badge variant={stateTone("generated", g.state)}>{stateName("generated", g.state)}</Badge>
      </div>
      <div className="flex flex-col gap-3 p-3 text-sm">
        <p className="break-words whitespace-pre-wrap">{g.prompt}</p>
        <dl className="grid grid-cols-[auto_1fr] gap-x-3 gap-y-1.5 text-xs">
          {rows
            .filter(([, value]) => value)
            .map(([name, value]) => (
              <div key={name} className="contents">
                <dt className="text-muted-foreground">{name}</dt>
                <dd className="min-w-0 break-words">{value}</dd>
              </div>
            ))}
        </dl>
      </div>
    </aside>
  )
}
