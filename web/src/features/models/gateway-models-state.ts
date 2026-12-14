import { z } from "zod"

import type {
  GatewayModel,
  GatewayModelEffort,
  GatewayModelInputKind,
  GatewayModelPrice,
  GatewayModelPriceSource,
  GatewayModelSettings,
  GatewayModelSource,
  GatewayModelTokens,
} from "@/api/generated/types.gen"

// What the edit form of a gateway model holds (issue #367): each attribute the model's YAML sets, as text; an
// empty one comes from models.dev. Input and reasoning are a choice, "auto" being models.dev's.
export type ModelForm = {
  context_window: string
  max_output: string
  input: "auto" | "text" | "text,image"
  reasoning: "auto" | "yes" | "no"
  efforts: string
  // The model's own price in dollars per million tokens (issue #2405); all empty leaves it to the free provider, the
  // price book or the model's name.
  price_input: string
  price_output: string
  price_cache_read: string
  price_cache_write: string
}

// The effort levels in their order, as the server names them.
export const effortLevels: GatewayModelEffort[] = [
  "none",
  "minimal",
  "low",
  "medium",
  "high",
  "xhigh",
  "max",
]

const tokens = z
  .string()
  .trim()
  .refine(
    (v) => v === "" || /^[1-9]\d*$/.test(v.replaceAll(",", "")),
    "A number of tokens above 0.",
  )

const dollars = z
  .string()
  .trim()
  .refine((v) => v === "" || /^\d+(\.\d+)?$/.test(v), "Dollars per million tokens, 0 or more.")

export const modelFormSchema = z
  .object({
    context_window: tokens,
    max_output: tokens,
    input: z.enum(["auto", "text", "text,image"]),
    reasoning: z.enum(["auto", "yes", "no"]),
    efforts: z
      .string()
      .refine(
        (v) => splitWords(v).every((w) => effortLevels.includes(w as GatewayModelEffort)),
        `Levels among ${effortLevels.join(", ")}.`,
      ),
    price_input: dollars,
    price_output: dollars,
    price_cache_read: dollars,
    price_cache_write: dollars,
  })
  .superRefine((form, ctx) => {
    const set = [form.price_cache_read, form.price_cache_write].some((v) => v.trim() !== "")
    const input = form.price_input.trim() !== ""
    const output = form.price_output.trim() !== ""
    if (!input && (output || set)) {
      ctx.addIssue({ code: "custom", path: ["price_input"], message: "A price sets its input." })
    }
    if (!output && (input || set)) {
      ctx.addIssue({ code: "custom", path: ["price_output"], message: "A price sets its output." })
    }
  })

function splitWords(v: string) {
  return v
    .split(/[\s,]+/)
    .map((w) => w.trim().toLowerCase())
    .filter(Boolean)
}

// formOf is the form for a model: what its YAML sets, nothing else.
export function formOf(model: GatewayModel): ModelForm {
  const a = model.attributes
  const set = <T>(v: { source: string; value?: T }) => (v.source === "set" ? v.value : undefined)

  const input = set(a.input)
  const reasoning = set(a.reasoning)

  return {
    context_window: set(a.context_window)?.toString() ?? "",
    max_output: set(a.max_output)?.toString() ?? "",
    input: input ? (input.includes("image") ? "text,image" : "text") : "auto",
    reasoning: reasoning === undefined ? "auto" : reasoning ? "yes" : "no",
    efforts: set(a.efforts)?.join(", ") ?? "",
    ...priceForm(a.price),
  }
}

function priceForm(price: GatewayModelPrice | undefined) {
  const own = price?.source === "set" ? price : undefined
  const text = (v: number | undefined) => (v === undefined ? "" : `${v}`)

  return {
    price_input: text(own?.input),
    price_output: text(own?.output),
    price_cache_read: text(own?.cache_read),
    price_cache_write: text(own?.cache_write),
  }
}

// settingsOf is what the form sends: each value it sets, none for one left to models.dev.
export function settingsOf(form: ModelForm): GatewayModelSettings {
  const out: GatewayModelSettings = {}
  const number = (v: string) => (v.trim() === "" ? undefined : Number(v.replaceAll(",", "").trim()))

  const window = number(form.context_window)
  if (window !== undefined) out.context_window = window

  const output = number(form.max_output)
  if (output !== undefined) out.max_output = output

  if (form.input !== "auto") out.input = form.input.split(",") as GatewayModelInputKind[]
  if (form.reasoning !== "auto") out.reasoning = form.reasoning === "yes"

  const efforts = splitWords(form.efforts) as GatewayModelEffort[]
  if (efforts.length > 0) {
    out.efforts = effortLevels.filter((level) => efforts.includes(level))
  }

  const dollars = (v: string) => (v.trim() === "" ? undefined : Number(v.trim()))
  const priceInput = dollars(form.price_input)
  const priceOutput = dollars(form.price_output)
  if (priceInput !== undefined && priceOutput !== undefined) {
    out.price = { input: priceInput, output: priceOutput }
    const read = dollars(form.price_cache_read)
    if (read !== undefined) out.price.cache_read = read
    const write = dollars(form.price_cache_write)
    if (write !== undefined) out.price.cache_write = write
  }

  return out
}

// priceSourceNames say where the price a model's usage is counted at comes from (issue #2405).
export const priceSourceNames: Record<GatewayModelPriceSource, string> = {
  set: "Set on this model",
  free_provider: "Its provider is marked free",
  models_dev: "From models.dev",
  free_model: "Its name says it is free",
}

// priceText is a price on a row: "Free" at 0, else dollars in and out per million tokens.
export function priceText(price: GatewayModelPrice) {
  if (price.input === 0 && price.output === 0) return "Free"

  return `$${price.input} in · $${price.output} out per 1M`
}

// priceNote says what a model's usage is counted at now and where that comes from, under its price fields.
export function priceNote(price: GatewayModelPrice | undefined) {
  const now = price
    ? `${priceText(price)} (${priceSourceNames[price.source].toLowerCase()})`
    : "unpriced"

  return `Counted now: ${now}. Leave every field empty for its provider's, models.dev's or its free name's; 0 is a price. A cache price left empty is the input's.`
}

const grouped = new Intl.NumberFormat("en-US")

// tokenCount is a number of tokens as the form shows it: 1,050,000.
function tokenCount(n: number) {
  return grouped.format(n)
}

// shortTokens is a number of tokens on a row: 1.05M, 272K.
export function shortTokens(n: number) {
  if (n >= 1_000_000) return `${+(n / 1_000_000).toFixed(2)}M`
  if (n >= 1_000) return `${+(n / 1_000).toFixed(1)}K`

  return `${n}`
}

// inputName says what a model takes.
export function inputName(input: GatewayModelInputKind[] | undefined) {
  if (!input) return undefined

  return input.includes("image") ? "Text and image" : "Text only"
}

// fromModelsDev is a hint of what an empty field takes: models.dev's value, or that none is known.
export function fromModelsDev(value: string | undefined) {
  return value === undefined ? "Not known: the client's own default" : `From models.dev: ${value}`
}

// ownLists name where a subscription's own number of tokens comes from, before models.dev's: Codex's list for a
// Codex model's window (issue #367), CLIProxyAPI's for an Antigravity model's window and largest output (#399).
const ownLists: Partial<Record<GatewayModelSource, string>> = {
  codex: "Codex's own list",
  antigravity: "CLIProxyAPI's list of Antigravity's models",
  google_ai_ultra: "Google AI Ultra's fixed catalog",
  opencode_go: "OpenCode's model list",
  openrouter: "OpenRouter's model list",
  qoder: "Qoder's model list",
}

// tokensHint is what an empty number-of-tokens field shows it takes: the subscription's own value, with
// models.dev's beside it, or models.dev's; the client's default when neither is known.
export function tokensHint(tokens: GatewayModelTokens, clientDefault: number) {
  const count = (v: number | undefined) => (v === undefined ? undefined : tokenCount(v))
  const list = ownLists[tokens.source]

  if (list !== undefined) {
    return {
      placeholder: count(tokens.value) ?? tokenCount(clientDefault),
      description: `From ${list}: ${count(tokens.value)}; models.dev gives the API's ${count(tokens.models_dev) ?? "–"}.`,
    }
  }

  return {
    placeholder: count(tokens.models_dev) ?? tokenCount(clientDefault),
    description: fromModelsDev(count(tokens.models_dev)),
  }
}
