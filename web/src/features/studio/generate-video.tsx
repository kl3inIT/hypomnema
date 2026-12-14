import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import {
  ArrowDown,
  ArrowUp,
  Film,
  ImageIcon,
  Music,
  Sparkles,
  TriangleAlert,
  Upload,
  X,
} from "lucide-react"
import { useEffect, useId, useRef, useState } from "react"

import "@/api/client"
import {
  generateVideoMutation,
  getVideoProvidersOptions,
  listStudioItemsInfiniteQueryKey,
} from "@/api/generated/@tanstack/react-query.gen"
import type {
  VideoGeneration,
  VideoInputRole,
  VideoMode,
  VideoProviderLink,
  VideoRatio,
  VideoResolution,
} from "@/api/generated/types.gen"
import { ByteDanceIcon } from "@/components/icons/brand-icons"
import { Dropzone, DropzoneContent, DropzoneEmptyState } from "@/components/kibo-ui/dropzone"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogPanel,
  DialogTitle,
} from "@/components/ui/dialog"
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import {
  Item,
  ItemActions,
  ItemContent,
  ItemDescription,
  ItemGroup,
  ItemMedia,
  ItemTitle,
} from "@/components/ui/item"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { Spinner } from "@/components/ui/spinner"
import { Switch } from "@/components/ui/switch"
import { Textarea } from "@/components/ui/textarea"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { everyCall } from "@/lib/query-keys"
import { errorText } from "@/lib/server-error"
import { cn } from "@/lib/utils"

import {
  again,
  base64,
  defaults,
  dollars,
  estimate,
  framed,
  heavy,
  inputUrl,
  keepsLength,
  longVideoSeconds,
  modeHints,
  modeNames,
  modes,
  moved,
  numbers,
  ratioName,
  ratiosOf,
  referenceRole,
  refusals,
  request,
  shortestClip,
  shown,
  taskHints,
  taskChoices,
  taskNames,
  tokenCount,
  withDraft,
  withMode,
  withTask,
  type Field as FormField,
  type FormTask,
  type Input as Chosen,
  type VideoForm,
} from "./generate-state"
import { ProviderError } from "./provider-error"

// GenerateVideo is the Studio's "Make a video" form (issues #2505 and #2570): a prompt, the model, the mode it
// starts from with that mode's files, then its resolution, ratio, length, seed, sound and draft, laid out as the try pages of fal.ai and Replicate lay out Seedance's
// inputs, each shown only where the model takes it (LobeChat's video ConfigPanel, isSupportedParam). Before Generate
// it shows the tokens and dollars the video will cost (ComfyUI's price badge; Dreamina's credits beside its button);
// an input the model does not take is refused with its reason rather than dropped. Generate calls POST
// /video/generations; the new video shows in the Studio as queued at once. `from` opens it as "Make again" with a
// generated video's settings.
export function GenerateVideo({
  open,
  onOpenChange,
  from,
  onMade,
}: {
  open: boolean
  onOpenChange: (open: boolean) => void
  from?: VideoGeneration
  onMade?: (g: VideoGeneration) => void
}) {
  const providers = useQuery({ ...getVideoProvidersOptions(), enabled: open })
  const links = providers.data?.providers ?? []

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent size="lg">
        <DialogHeader>
          <DialogTitle>{from ? "Make again" : "Make a video"}</DialogTitle>
          <DialogDescription>
            Describe the video; the provider makes it in a few minutes and it plays in the Studio.
          </DialogDescription>
        </DialogHeader>
        {providers.isPending ? (
          <DialogPanel>
            <output className="flex items-center gap-2 text-muted-foreground">
              <Spinner /> Reading the video providers…
            </output>
          </DialogPanel>
        ) : providers.isError || links.length === 0 ? (
          <DialogPanel>
            <Alert variant="destructive">
              <AlertDescription>
                {providers.isError
                  ? errorText(providers.error)
                  : "This control plane has no video provider."}
              </AlertDescription>
            </Alert>
          </DialogPanel>
        ) : (
          <Form
            links={links}
            from={from}
            onMade={(g) => {
              onOpenChange(false)
              onMade?.(g)
            }}
          />
        )}
      </DialogContent>
    </Dialog>
  )
}

// The files each kind of input takes; react-dropzone refuses another before it is read.
const imageAccept = {
  "image/png": [".png"],
  "image/jpeg": [".jpg", ".jpeg"],
  "image/webp": [".webp"],
}
const referenceAccept = {
  ...imageAccept,
  "video/mp4": [".mp4"],
  "video/quicktime": [".mov"],
  "audio/wav": [".wav"],
  "audio/mpeg": [".mp3"],
}

// firstReady is the provider a form starts on: the one asked, else the first that is ready, else the first.
function firstReady(links: VideoProviderLink[], asked?: string) {
  return (
    links.find((l) => l.provider === asked) ?? links.find((l) => l.state === "ready") ?? links[0]!
  )
}

let nextKey = 0

// read is what the browser reads of a file: an image's size, a clip's seconds (BeyondPilot#1156's readImageSize and
// readMediaSeconds); unreadable when it cannot.
async function read(file: File): Promise<Partial<Chosen>> {
  if (file.type.startsWith("image/")) {
    try {
      const bitmap = await createImageBitmap(file)
      const size = { width: bitmap.width, height: bitmap.height }
      bitmap.close()

      return size
    } catch {
      return { unreadable: true }
    }
  }

  return { seconds: await mediaSeconds(file) }
}

function mediaSeconds(file: File): Promise<number | null> {
  return new Promise((resolve) => {
    const url = URL.createObjectURL(file)
    const media = document.createElement(file.type.startsWith("audio/") ? "audio" : "video")
    const done = (seconds: number | null) => {
      window.clearTimeout(timer)
      URL.revokeObjectURL(url)
      resolve(seconds)
    }
    const timer = window.setTimeout(() => done(null), 10_000)
    media.preload = "metadata"
    media.onloadedmetadata = () =>
      done(Number.isFinite(media.duration) ? Math.round(media.duration * 1000) / 1000 : null)
    media.onerror = () => done(null)
    media.src = url
  })
}

const kindName: Record<VideoInputRole, string> = {
  first_frame: "first frame",
  last_frame: "last frame",
  reference_image: "image",
  reference_video: "video",
  reference_audio: "sound",
}

function Form({
  links,
  from,
  onMade,
}: {
  links: VideoProviderLink[]
  from?: VideoGeneration
  onMade: (g: VideoGeneration) => void
}) {
  const formId = useId()
  const queryClient = useQueryClient()
  const [form, setForm] = useState<VideoForm>(() => {
    const link = firstReady(links, from?.provider)

    return from ? again(from, link) : defaults(link)
  })
  const [inputs, setInputs] = useState<Chosen[]>([])
  const [dropped, setDropped] = useState<string>()
  const link = links.find((l) => l.provider === form.provider) ?? links[0]!
  const c = link.capabilities
  const refused = refusals(form, c, inputs)
  const cost = estimate(form, c, inputs)
  const reason = (field: FormField) => refused.find((r) => r.field === field)?.reason
  const notReady = link.state === "ready" ? undefined : notReadyText(link)
  const sentInputs = shown(form.mode, inputs)
  const lost = from && from.inputs.length > 0 && !from.inputs.every((i) => i.kept)

  const generate = useMutation({
    ...generateVideoMutation(),
    onSuccess: async (g) => {
      await queryClient.invalidateQueries({
        queryKey: everyCall(listStudioItemsInfiniteQueryKey()),
      })
      onMade(g)
    },
  })

  const set = <K extends keyof VideoForm>(key: K, value: VideoForm[K]) =>
    setForm((f) => ({ ...f, [key]: value }))

  // A file being read is not yet an input: Generate waits for it rather than send without it.
  const [sending, setSending] = useState(false)
  const [restoring, setRestoring] = useState(() => from?.inputs.some((i) => i.kept) ?? false)
  const reading = restoring || sentInputs.some((i) => i.reading)
  const blocked =
    reading ||
    sending ||
    generate.isPending ||
    form.prompt.trim() === "" ||
    refused.length > 0 ||
    dropped !== undefined ||
    notReady !== undefined

  // previews are the object URLs of the images' thumbnails, let go when the form closes.
  const previews = useRef<string[]>([])
  useEffect(() => {
    const made = previews.current

    return () => {
      for (const url of made) URL.revokeObjectURL(url)
    }
  }, [])

  // add puts files in as the role given, or by their type in the references; a frame replaces the frame of its role.
  function add(files: File[], role?: VideoInputRole) {
    setDropped(undefined)
    const added: Chosen[] = []
    for (const file of files) {
      const r = role ?? referenceRole(file.type)
      if (!r) {
        setDropped(`${file.name} is not a file the provider takes.`)
        continue
      }
      const preview =
        file.type.startsWith("image/") && typeof URL.createObjectURL === "function"
          ? URL.createObjectURL(file)
          : undefined
      if (preview) previews.current.push(preview)
      added.push({ key: `input-${nextKey++}`, role: r, file, preview, reading: true })
    }
    setInputs((now) => [
      ...(role && !role.startsWith("reference_") ? now.filter((i) => i.role !== role) : now),
      ...added,
    ])
    for (const item of added) {
      void read(item.file).then((got) =>
        setInputs((now) =>
          now.map((i) => (i.key === item.key ? { ...i, ...got, reading: false } : i)),
        ),
      )
    }
  }

  const remove = (key: string) => setInputs((now) => now.filter((i) => i.key !== key))

  // Make again reads back every file the video was made from (issue #2570, row 7).
  const restored = useRef(false)
  useEffect(() => {
    if (!from || restored.current) return
    restored.current = true
    if (!from.inputs.some((i) => i.kept)) return
    void Promise.all(
      from.inputs.map(async (i, position) => {
        if (!i.kept) return undefined
        const answer = await fetch(inputUrl(from.id, position))
        if (!answer.ok) return undefined
        const ext = i.mime_type.split("/")[1]?.replace("quicktime", "mov").replace("mpeg", "mp3")
        const file = new File([await answer.blob()], `${kindName[i.role]} ${position + 1}.${ext}`, {
          type: i.mime_type,
        })

        return { file, role: i.role }
      }),
    )
      .then((files) => {
        for (const f of files) if (f) add([f.file], f.role)
      })
      .catch(() => setDropped("The files of the video made before could not be read."))
      .finally(() => setRestoring(false))
  }, [from])

  // invalid marks the drop zones while a file is refused.
  const invalid = dropped !== undefined || reason("inputs") !== undefined

  async function submit() {
    if (blocked) return
    setSending(true)
    try {
      const files = await Promise.all(
        sentInputs.map(async (i) => ({
          role: i.role,
          mime: i.file.type,
          base64: await base64(i.file),
          seconds: i.seconds,
        })),
      )
      generate.mutate({ body: request(form, c, files) })
    } finally {
      setSending(false)
    }
  }

  const modeTaken = modes.filter((m) => c.modes.includes(m))

  return (
    <>
      <DialogPanel>
        <form
          id={formId}
          className="flex flex-col gap-4"
          onSubmit={(event) => {
            event.preventDefault()
            void submit()
          }}
        >
          <Field data-invalid={reason("prompt") ? true : undefined}>
            <FieldLabel htmlFor={`${formId}-prompt`}>Prompt</FieldLabel>
            <Textarea
              id={`${formId}-prompt`}
              required
              rows={4}
              placeholder="A cat surfing at sunset, the camera following close behind. Put spoken lines in double quotes."
              value={form.prompt}
              aria-invalid={reason("prompt") ? true : undefined}
              onChange={(e) => set("prompt", e.target.value)}
            />
            <FieldError>{reason("prompt")}</FieldError>
          </Field>

          <Field>
            <FieldLabel htmlFor={`${formId}-model`}>Model</FieldLabel>
            <Select
              value={form.provider}
              items={links.map((l) => ({ value: l.provider, label: l.capabilities.name }))}
              onValueChange={(value) => value && set("provider", value)}
            >
              <SelectTrigger id={`${formId}-model`}>
                <SelectValue>
                  <ModelName link={link} />
                </SelectValue>
              </SelectTrigger>
              <SelectContent>
                {links.map((l) => (
                  <SelectItem key={l.provider} value={l.provider}>
                    <ModelName link={l} />
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
            {notReady && <FieldError>{notReady}</FieldError>}
          </Field>

          <Field data-invalid={reason("mode") ? true : undefined}>
            <FieldLabel id={`${formId}-mode`}>Start from</FieldLabel>
            <ToggleGroup
              aria-labelledby={`${formId}-mode`}
              value={[form.mode]}
              onValueChange={(next: string[]) =>
                next[0] && setForm((f) => withMode(f, next[0] as VideoMode, c))
              }
              variant="choice"
              size="sm"
              spacing={1}
            >
              {modeTaken.map((m) => (
                <ToggleGroupItem key={m} value={m}>
                  {modeNames[m]}
                </ToggleGroupItem>
              ))}
            </ToggleGroup>
            <FieldDescription>{modeHints[form.mode]}</FieldDescription>
            <FieldError>{reason("mode")}</FieldError>
          </Field>

          {framed(form.mode) && (
            <div
              className={
                form.mode === "first_last_frame" ? "grid gap-3 sm:grid-cols-2" : "flex flex-col"
              }
            >
              <FrameDrop
                id={`${formId}-first`}
                label="First frame"
                item={inputs.find((i) => i.role === "first_frame")}
                onChoose={(f) => add([f], "first_frame")}
                onRemove={remove}
                onRefused={setDropped}
                invalid={invalid}
              />
              {form.mode === "first_last_frame" && (
                <FrameDrop
                  id={`${formId}-last`}
                  label="Last frame"
                  item={inputs.find((i) => i.role === "last_frame")}
                  onChoose={(f) => add([f], "last_frame")}
                  onRemove={remove}
                  onRefused={setDropped}
                  invalid={invalid}
                />
              )}
            </div>
          )}

          {/* A task the model takes none of (after a model switch or Make again) stays shown, refused, so Auto can
              be chosen. */}
          {form.mode === "references" && (c.tasks.length > 0 || form.task !== "auto") && (
            <Field data-invalid={reason("task") ? true : undefined}>
              <FieldLabel id={`${formId}-task`}>Task</FieldLabel>
              <ToggleGroup
                aria-labelledby={`${formId}-task`}
                value={[form.task]}
                onValueChange={(next: string[]) =>
                  next[0] && setForm((f) => withTask(f, next[0] as FormTask))
                }
                variant="choice"
                size="sm"
                spacing={1}
              >
                {taskChoices(form.task, c.tasks).map((t) => (
                  <ToggleGroupItem key={t} value={t}>
                    {taskNames[t]}
                  </ToggleGroupItem>
                ))}
              </ToggleGroup>
              <FieldDescription>{taskHints[form.task]}</FieldDescription>
              <FieldError>{reason("task")}</FieldError>
            </Field>
          )}

          {form.mode === "references" && (
            <References
              id={`${formId}-references`}
              c={c}
              items={sentInputs}
              onAdd={(files) => add(files)}
              onRemove={remove}
              onMove={(key, by) => setInputs((now) => moved(now, key, by))}
              onRefused={setDropped}
              invalid={invalid}
            />
          )}

          {(reason("inputs") || dropped || lost || restoring) && (
            <div className="-mt-2 flex flex-col gap-1">
              {restoring && (
                <FieldDescription>Reading the files of the video made before…</FieldDescription>
              )}
              {lost && (
                <FieldDescription>
                  The files of the video made before were not kept; choose them again.
                </FieldDescription>
              )}
              <FieldError>{dropped ?? reason("inputs")}</FieldError>
            </div>
          )}

          <Field data-invalid={reason("resolution") ? true : undefined}>
            <FieldLabel id={`${formId}-resolution`}>Resolution</FieldLabel>
            <ToggleGroup
              aria-labelledby={`${formId}-resolution`}
              value={[form.resolution]}
              onValueChange={(next: string[]) =>
                next[0] && set("resolution", next[0] as VideoResolution)
              }
              variant="choice"
              size="sm"
              spacing={1}
              disabled={form.draft}
            >
              {c.resolutions.map((r) => (
                <ToggleGroupItem key={r} value={r}>
                  {r === "4k" ? "4K" : r}
                </ToggleGroupItem>
              ))}
            </ToggleGroup>
            <FieldError>{reason("resolution")}</FieldError>
          </Field>

          <Field data-invalid={reason("ratio") ? true : undefined}>
            <FieldLabel id={`${formId}-ratio`}>Ratio</FieldLabel>
            <ToggleGroup
              aria-labelledby={`${formId}-ratio`}
              value={[form.ratio]}
              onValueChange={(next: string[]) => next[0] && set("ratio", next[0] as VideoRatio)}
              variant="choice"
              size="sm"
              spacing={1}
            >
              {ratiosOf(form, c).map((r) => (
                <ToggleGroupItem key={r} value={r}>
                  {ratioName(r)}
                </ToggleGroupItem>
              ))}
            </ToggleGroup>
            <FieldError>{reason("ratio")}</FieldError>
          </Field>

          <div className="grid grid-cols-2 gap-3">
            <Field data-invalid={reason("duration") ? true : undefined}>
              <FieldLabel htmlFor={`${formId}-duration`}>Seconds</FieldLabel>
              <Input
                id={`${formId}-duration`}
                type="number"
                inputMode="numeric"
                min={c.min_duration}
                max={c.max_duration}
                step={1}
                value={form.duration}
                disabled={form.auto}
                aria-invalid={reason("duration") ? true : undefined}
                onChange={(e) => set("duration", e.target.value)}
              />
              <FieldDescription>
                {keepsLength(form, c)
                  ? "As long as the video it edits."
                  : form.auto
                    ? `Seedance picks ${c.min_duration}–${c.max_duration} s.`
                    : `${c.min_duration} to ${c.max_duration}`}
              </FieldDescription>
            </Field>
            {c.seed && (
              <Field data-invalid={reason("seed") ? true : undefined}>
                <FieldLabel htmlFor={`${formId}-seed`}>Seed</FieldLabel>
                <Input
                  id={`${formId}-seed`}
                  inputMode="numeric"
                  autoComplete="off"
                  placeholder="Random"
                  value={form.seed}
                  aria-invalid={reason("seed") ? true : undefined}
                  onChange={(e) => set("seed", e.target.value)}
                />
                <FieldDescription>The same seed and settings make the same video.</FieldDescription>
              </Field>
            )}
          </div>
          {(reason("duration") || reason("seed")) && (
            <FieldError>{reason("duration") ?? reason("seed")}</FieldError>
          )}

          <div className="flex flex-wrap gap-x-6 gap-y-3">
            {c.auto_duration && (
              <div>
                <Field orientation="horizontal">
                  <Switch
                    id={`${formId}-auto`}
                    checked={form.auto}
                    disabled={keepsLength(form, c)}
                    onCheckedChange={(on) => set("auto", on)}
                  />
                  <FieldLabel htmlFor={`${formId}-auto`}>Auto length</FieldLabel>
                </Field>
              </div>
            )}
            {c.audio && (
              <div>
                <Field orientation="horizontal">
                  <Switch
                    id={`${formId}-audio`}
                    checked={form.audio}
                    onCheckedChange={(on) => set("audio", on)}
                  />
                  <FieldLabel htmlFor={`${formId}-audio`}>Sound</FieldLabel>
                </Field>
              </div>
            )}
            {c.draft && (
              <div>
                <Field orientation="horizontal">
                  <Switch
                    id={`${formId}-draft`}
                    checked={form.draft}
                    onCheckedChange={(on) => setForm((f) => withDraft(f, on))}
                  />
                  <FieldLabel htmlFor={`${formId}-draft`}>480p draft first</FieldLabel>
                </Field>
              </div>
            )}
          </div>
          {form.draft && (
            <div className="-mt-2">
              <FieldDescription>
                A draft is made at 480p; make it final at 1080p or 4K once you like it.
              </FieldDescription>
            </div>
          )}

          {heavy(form, c) && (
            <Alert>
              <TriangleAlert />
              <AlertDescription>
                A 4K video or one longer than {longVideoSeconds} s takes the provider a long while
                and costs much more.
                {c.draft && " Try it as a 480p draft first."}
              </AlertDescription>
            </Alert>
          )}

          <Hidden refused={refused} c={c} />

          {generate.error && <ProviderError raw={errorText(generate.error)} />}
        </form>
      </DialogPanel>
      <DialogFooter>
        {/* Above the buttons on a phone, whose footer stacks them in reverse; at their left on a desktop. */}
        <p
          className="me-auto self-center text-xs text-muted-foreground max-sm:order-last"
          data-testid="estimate"
        >
          {cost ? (
            <>
              {cost.auto ? "Up to about" : "About"} {tokenCount(cost.tokens)} tokens
              {cost.usd === undefined
                ? `; the price of ${c.name} is not known`
                : ` · ${dollars(cost.usd)}`}
            </>
          ) : (
            "Choose how many seconds to see the cost."
          )}
        </p>
        <DialogClose render={<Button variant="outline" />}>Cancel</DialogClose>
        <Button
          type="submit"
          form={formId}
          focusableWhenDisabled={generate.isPending || sending}
          disabled={blocked}
        >
          {generate.isPending || sending ? <Spinner data-icon="inline-start" /> : <Sparkles />}
          {generate.isPending || sending ? "Asking…" : form.draft ? "Generate draft" : "Generate"}
        </Button>
      </DialogFooter>
    </>
  )
}

// FrameDrop is one frame's dropzone (Kibo UI's dropzone, issue #2531): an image the video starts or ends on.
function FrameDrop({
  id,
  label,
  item,
  onChoose,
  onRemove,
  onRefused,
  invalid,
}: {
  id: string
  label: string
  item?: Chosen
  onChoose: (file: File) => void
  onRemove: (key: string) => void
  onRefused: (why: string) => void
  invalid: boolean
}) {
  return (
    <Field>
      <FieldLabel htmlFor={id}>{label}</FieldLabel>
      <Dropzone
        id={id}
        accept={imageAccept}
        maxFiles={1}
        invalid={invalid}
        src={item ? [item.file] : undefined}
        onDrop={(files) => files[0] && onChoose(files[0])}
        onDropRejected={(rejected) => {
          if (rejected.some((r) => r.errors.some((e) => e.code === "too-many-files"))) {
            onRefused("Choose one image.")
            return
          }
          onRefused(`${rejected[0]?.file.name ?? "The file"} is not a PNG, JPEG or WebP image.`)
        }}
      >
        <DropzoneEmptyState>
          <div className="flex flex-col items-center gap-2 text-muted-foreground">
            <Upload aria-hidden />
            <p className="text-wrap">Drop an image, or choose one</p>
            <p className="text-xs text-wrap">PNG, JPEG or WebP, up to 20 MB</p>
          </div>
        </DropzoneEmptyState>
        <DropzoneContent>
          {item && (
            <div className="flex min-w-0 flex-col items-center gap-2">
              <Thumbnail item={item} className="size-16" />
              <p className="max-w-full truncate">
                {item.file.name}
                {item.width !== undefined && ` · ${item.width}×${item.height}`}
              </p>
              <p className="text-xs text-wrap text-muted-foreground">
                {item.reading ? "Reading the image…" : "Drop or choose another to replace it"}
              </p>
            </div>
          )}
        </DropzoneContent>
      </Dropzone>
      {item && (
        <div>
          <Button type="button" variant="ghost" size="sm" onClick={() => onRemove(item.key)}>
            Remove the {label.toLowerCase()}
          </Button>
        </div>
      )}
    </Field>
  )
}

// References are the reference files of the references mode: a dropzone that takes several, then each with its
// thumbnail, its number among those of its kind as the prompt names it, and buttons to move it or remove it.
function References({
  id,
  c,
  items,
  onAdd,
  onRemove,
  onMove,
  onRefused,
  invalid,
}: {
  id: string
  c: VideoProviderLink["capabilities"]
  items: Chosen[]
  onAdd: (files: File[]) => void
  onRemove: (key: string) => void
  onMove: (key: string, by: -1 | 1) => void
  onRefused: (why: string) => void
  invalid: boolean
}) {
  const r = c.references
  const number = numbers(items)

  return (
    <Field>
      <FieldLabel htmlFor={id}>Reference files</FieldLabel>
      <Dropzone
        id={id}
        accept={referenceAccept}
        invalid={invalid}
        maxFiles={r.images + r.videos + r.audios}
        onDrop={onAdd}
        onDropRejected={(rejected) =>
          onRefused(
            `${rejected[0]?.file.name ?? "The file"} is not a PNG, JPEG or WebP image, an MP4 or MOV video, or a WAV or MP3 sound.`,
          )
        }
      >
        <DropzoneEmptyState>
          <div className="flex flex-col items-center gap-2 text-muted-foreground">
            <Upload aria-hidden />
            <p className="text-wrap">Drop images, videos or sounds, or choose them</p>
          </div>
        </DropzoneEmptyState>
      </Dropzone>
      <FieldDescription>
        Up to {r.images} images, {r.videos} videos (MP4 or MOV, 200 MB) and {r.audios} sounds (WAV
        or MP3, 15 MB); each clip {shortestClip}–{r.longest_seconds} s
      </FieldDescription>
      {items.length > 0 && (
        <ItemGroup aria-label="Chosen references">
          {items.map((item, at) => (
            <Item key={item.key} size="sm" variant="outline">
              <ItemMedia variant="image">
                <Thumbnail item={item} className="size-full" />
              </ItemMedia>
              <ItemContent>
                <ItemTitle>
                  {kindName[item.role]} {number.get(item.key)}
                </ItemTitle>
                <ItemDescription>
                  {item.file.name}
                  {item.reading
                    ? " · reading…"
                    : item.seconds
                      ? ` · ${item.seconds.toFixed(1)} s`
                      : item.width !== undefined
                        ? ` · ${item.width}×${item.height}`
                        : ""}
                </ItemDescription>
              </ItemContent>
              <ItemActions>
                <Button
                  type="button"
                  variant="ghost"
                  size="icon-sm"
                  aria-label={`Move ${item.file.name} earlier`}
                  disabled={at === 0}
                  onClick={() => onMove(item.key, -1)}
                >
                  <ArrowUp />
                </Button>
                <Button
                  type="button"
                  variant="ghost"
                  size="icon-sm"
                  aria-label={`Move ${item.file.name} later`}
                  disabled={at === items.length - 1}
                  onClick={() => onMove(item.key, 1)}
                >
                  <ArrowDown />
                </Button>
                <Button
                  type="button"
                  variant="ghost"
                  size="icon-sm"
                  aria-label={`Remove ${item.file.name}`}
                  onClick={() => onRemove(item.key)}
                >
                  <X />
                </Button>
              </ItemActions>
            </Item>
          ))}
        </ItemGroup>
      )}
    </Field>
  )
}

// Thumbnail is an image's picture, or a video's or sound's mark.
function Thumbnail({ item, className }: { item: Chosen; className?: string }) {
  const image = item.file.type.startsWith("image/")
  if (item.preview) {
    return <img src={item.preview} alt="" className={cn("rounded-sm object-cover", className)} />
  }

  const Icon = item.role === "reference_audio" ? Music : image ? ImageIcon : Film

  return (
    <span
      className={cn(
        "flex items-center justify-center rounded-sm bg-muted text-muted-foreground",
        className,
      )}
    >
      <Icon className="size-4" aria-hidden />
    </span>
  )
}

// ModelName is a model as the picker shows it: its maker's mark, its name, and the model asked.
function ModelName({ link }: { link: VideoProviderLink }) {
  const c = link.capabilities

  return (
    <span className="flex min-w-0 items-center gap-2">
      <ByteDanceIcon className="size-4 shrink-0" />
      <span className="truncate">{c.name}</span>
      {c.known && <span className="truncate text-xs text-muted-foreground">{link.model}</span>}
    </span>
  )
}

function notReadyText(link: VideoProviderLink) {
  return link.state === "off"
    ? `${link.capabilities.name} is switched off.`
    : `${link.capabilities.name} has no key; keep one in the vault as video-${link.provider}.`
}

// Hidden says why an input the form hides for the model, kept from a video made before, is refused.
function Hidden({
  refused,
  c,
}: {
  refused: ReturnType<typeof refusals>
  c: VideoProviderLink["capabilities"]
}) {
  const hidden = refused.filter(
    (r) => (r.field === "audio" && !c.audio) || (r.field === "seed" && !c.seed),
  )

  if (hidden.length === 0) return null

  return (
    <Alert variant="destructive">
      <AlertTitle>The model does not take all of this</AlertTitle>
      <AlertDescription>{hidden.map((r) => r.reason).join(" ")}</AlertDescription>
    </Alert>
  )
}
