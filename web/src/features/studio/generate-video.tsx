import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Sparkles, Upload } from "lucide-react"
import { useId, useRef, useState } from "react"

import "@/api/client"
import {
  generateVideoMutation,
  getVideoProvidersOptions,
  listStudioItemsInfiniteQueryKey,
} from "@/api/generated/@tanstack/react-query.gen"
import type {
  VideoGeneration,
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

import {
  again,
  base64,
  defaults,
  dollars,
  estimate,
  refusals,
  request,
  tokenCount,
  ratioName,
  type Field as FormField,
  type Frame,
  type VideoForm,
} from "./generate-state"
import { ProviderError } from "./provider-error"

// GenerateVideo is the Studio's "Make a video" form (issue #2505): a prompt, a first frame, the model, then its
// resolution, ratio, length, seed and sound, laid out as the try pages of fal.ai and Replicate lay out Seedance's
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

// The images a provider takes as a first frame; react-dropzone refuses another before it is read.
const frameTypes = {
  "image/png": [".png"],
  "image/jpeg": [".jpg", ".jpeg"],
  "image/webp": [".webp"],
}

// firstReady is the provider a form starts on: the one asked, else the first that is ready, else the first.
function firstReady(links: VideoProviderLink[], asked?: string) {
  return (
    links.find((l) => l.provider === asked) ?? links.find((l) => l.state === "ready") ?? links[0]!
  )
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
  const [frame, setFrame] = useState<Frame>()
  const [unreadable, setUnreadable] = useState<string>()
  const link = links.find((l) => l.provider === form.provider) ?? links[0]!
  const c = link.capabilities
  const refused = refusals(form, c, frame)
  const cost = estimate(form, c)
  const reason = (field: FormField) => refused.find((r) => r.field === field)?.reason
  const notReady = link.state === "ready" ? undefined : notReadyText(link)
  const keptFrame = from?.images.some((i) => i.role === "first_frame")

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

  // An image being read is not yet the frame: Generate waits for it rather than send without it, and only the last
  // image chosen becomes the frame.
  const [reading, setReading] = useState(false)
  const chosen = useRef(0)
  const [sending, setSending] = useState(false)
  const blocked =
    reading ||
    sending ||
    generate.isPending ||
    form.prompt.trim() === "" ||
    refused.length > 0 ||
    unreadable !== undefined ||
    notReady !== undefined

  async function choose(file: File) {
    const turn = ++chosen.current
    setUnreadable(undefined)
    setFrame(undefined)
    setReading(true)
    try {
      const bitmap = await createImageBitmap(file)
      if (turn === chosen.current) setFrame({ file, width: bitmap.width, height: bitmap.height })
      bitmap.close()
    } catch {
      if (turn === chosen.current) setUnreadable(`${file.name} could not be read as an image.`)
    } finally {
      if (turn === chosen.current) setReading(false)
    }
  }

  function remove() {
    chosen.current++
    setReading(false)
    setFrame(undefined)
  }

  async function submit() {
    if (blocked) return
    setSending(true)
    try {
      const image = frame ? { mime: frame.file.type, base64: await base64(frame.file) } : undefined
      generate.mutate({ body: request(form, c, image) })
    } finally {
      setSending(false)
    }
  }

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

          {c.first_frame && (
            <Field data-invalid={reason("frame") || unreadable ? true : undefined}>
              <FieldLabel htmlFor={`${formId}-frame`}>First frame (optional)</FieldLabel>
              <Dropzone
                id={`${formId}-frame`}
                accept={frameTypes}
                maxFiles={1}
                invalid={reason("frame") || unreadable ? true : undefined}
                src={frame ? [frame.file] : undefined}
                onDrop={(files) => files[0] && void choose(files[0])}
                onDropRejected={(rejected) => {
                  if (rejected.some((r) => r.errors.some((e) => e.code === "too-many-files"))) {
                    remove()
                    setUnreadable("Choose one image.")
                    return
                  }
                  const name = rejected[0]?.file.name ?? "The file"
                  remove()
                  setUnreadable(`${name} is not a PNG, JPEG or WebP image.`)
                }}
              >
                <DropzoneEmptyState>
                  <div className="flex flex-col items-center gap-2 text-muted-foreground">
                    <Upload aria-hidden />
                    <p className="text-wrap">Drop an image the video starts from, or choose one</p>
                    <p className="text-xs text-wrap">PNG, JPEG or WebP</p>
                  </div>
                </DropzoneEmptyState>
                <DropzoneContent>
                  {frame && (
                    <div className="flex min-w-0 flex-col items-center gap-2">
                      <Upload aria-hidden className="text-muted-foreground" />
                      <p className="max-w-full truncate">
                        {frame.file.name} · {frame.width}×{frame.height}
                      </p>
                      <p className="text-xs text-wrap text-muted-foreground">
                        Drop or choose another to replace it
                      </p>
                    </div>
                  )}
                </DropzoneContent>
              </Dropzone>
              {!frame && keptFrame && (
                <FieldDescription>
                  The first frame of the video made before is not kept; choose it again.
                </FieldDescription>
              )}
              {reading && <FieldDescription>Reading the image…</FieldDescription>}
              <FieldError>{reason("frame") ?? unreadable}</FieldError>
            </Field>
          )}
          {c.first_frame && frame && (
            <div className="-mt-2">
              <Button type="button" variant="ghost" size="sm" onClick={remove}>
                Remove the image
              </Button>
            </div>
          )}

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
            >
              {c.resolutions.map((r) => (
                <ToggleGroupItem key={r} value={r}>
                  {r}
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
              {c.ratios.map((r) => (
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
                aria-invalid={reason("duration") ? true : undefined}
                onChange={(e) => set("duration", e.target.value)}
              />
              <FieldDescription>
                {c.min_duration} to {c.max_duration}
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

          {c.audio && (
            <Field orientation="horizontal">
              <Switch
                id={`${formId}-audio`}
                checked={form.audio}
                onCheckedChange={(on) => set("audio", on)}
              />
              <FieldLabel htmlFor={`${formId}-audio`}>Sound</FieldLabel>
            </Field>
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
              About {tokenCount(cost.tokens)} tokens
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
          {generate.isPending || sending ? "Asking…" : "Generate"}
        </Button>
      </DialogFooter>
    </>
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
