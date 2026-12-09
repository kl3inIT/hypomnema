# Studio: make a video from a prompt (issue #2505)

What a form that makes a Seedance video from a prompt shows, read in the open UIs' code and on the closed
products' try pages on 2026-12-09, before building the Studio's "Make a video" form. Screenshots of every page
are in `.tmp/2505-refs/` (git-ignored); four are kept below.

## Sources and revisions

| Reference | Revision | What was read |
|---|---|---|
| ComfyUI | `40a0d32` | `comfy_api_nodes/nodes_bytedance.py`: `SEEDANCE_MODELS` `:143-150`; `_seedance2_text_inputs` `:2293-2326` (resolution, ratio, duration 4–15 default 7, `generate_audio` default true); `_seedance25_text_inputs` `:2329-2370` (720p and 16:9 by default, duration default 5); per-model resolutions `:2664-2669`; the price badge `_SEEDANCE2_PRICE_EXPR_TEMPLATE` `:2515-2567` (tokens per frame × (24 × seconds + 1)); Ark's codes in plain words `:2569-2640`. `comfy_api_nodes/apis/bytedance.py:115-124`: `seed` 0 to 2147483647 |
| ComfyUI frontend | `c91f8d6` | `src/composables/node/useNodePricing.ts`: the price badge drawn on the node from the expression above |
| new-api | `7572c75` | `plugins/tasks/doubao/plugin.js`: the capability table `:9-16`, the unknown endpoint's profile `:21-22`, a resolution the model lacks refused `:446`, `estimateTokens` `:455-464`, price tiers `:466-480`. `web/src/features/usage-logs/components/columns/task-logs-columns.tsx:55-84` (a task's `fail_reason` in red, details in a dialog), `task-artifacts.tsx:158` (the video artifact). Its playground (`web/src/features/playground`) is chat only |
| LobeChat | `032b8df` | `src/routes/(main)/(create)/video/features/PromptInput/index.tsx`: `SeedItem` `:200` (empty is random, a dice fills one), inputs shown by `isSupportedParam` `:369-378`, `:730-741`, `InlineVideoFrames` `:637`; `GenerationFeed/BatchItem.tsx:143-145,373-375` ("reuse settings"); `GenerationFeed/VideoErrorItem.tsx:25-42`; `packages/model-bank/src/aiModels/volcengine/video.ts:8-67` (per-model params: duration 4–15, image 300–6000 px a side, ratio 0.4–2.5, `seed: null`) |
| open-webui | `f8e9e6c` | `src/lib/components/chat/MessageInput.svelte:855-856` (image generation is a toggle of the chat input, no form of its own); `admin/Settings/Videos/VideoConnectionModal.svelte:44` (a seed node of a ComfyUI workflow) |
| ai-elements | `6a8870c` | `packages/elements/src/prompt-input.tsx:494-522,557-600` (`accept`, `maxFileSize`, `onError` codes for a refused attachment) |
| assistant-ui | `d337867` | `packages/react/src/primitives/composer/ComposerAttachmentDropzone.tsx:19-75` (drop zone around the composer) |
| LiteLLM | `main`, 2026-12-09 | `model_prices_and_context_window.json`, `volcengine/doubao-seedance-*`: dollars a second by resolution |
| lobe-icons | `5034719` (6.21.0) | `src/ByteDance/components/Color.tsx`, the maker's mark |
| fal.ai | page, 2026-12-09 | `fal.ai/models/bytedance/seedance-2.0/text-to-video`, Playground tab, "More" opened; public, no sign-in |
| Replicate | page, 2026-12-09 | `replicate.com/bytedance/seedance-2.0`, Playground; public, no sign-in |
| Dreamina | page, 2026-12-09 | `dreamina.capcut.com/ai-tool/video/generate`; the prompt bar and its ratio popover are public; Generate asks to sign in |
| BytePlus ModelArk | page, 2026-12-09 | The experience center (`console.byteplus.com/ark/.../experience`) opens behind a terms-of-service agreement, not accepted: only the wall was taken. The model page of Dreamina-Seedance-2.5 is public (resolutions 480p–4k, 4–30 s, 24 fps) |

## Visible parts

| Part | Shown by | Taken | Why |
|---|---|---|---|
| Prompt box | all | yes | The request. Its hint names spoken lines in quotes (ComfyUI `:2334-2336`, fal's schema) |
| First frame image | Replicate (`image`), fal (image-to-video), Dreamina (the "+" tile), LobeChat (`InlineVideoFrames`) | yes, optional | Issue row 1. Checked before sending: an image, ≤ 10 MB, 300–6000 px a side, ratio 2:5–5:2 (LobeChat's Seedance limits) |
| Last frame, reference images, videos, audio | Replicate, Dreamina ("Tham khảo toàn diện"), LobeChat | no | Out of the issue's scope |
| Model picker with name and logo | Dreamina, LobeChat (`ModelSwitchPanel`), ComfyUI combo, fal's endpoint combo | yes | Row 1: the providers' models with their name for people (ComfyUI's, LobeChat's) and ByteDance's mark |
| Resolution | all | yes, only the model's | Row 2. Segmented, as LobeChat's tabs and Dreamina's popover |
| Ratio | Replicate, fal ("More"), Dreamina (shapes), LobeChat | yes | Segmented, with the words of the ratio; Dreamina's shape icons left out. With a first or last frame, Seedance 2.5 takes only Adaptive (Ark's [Seedance 2.5 guide](https://ark.volcengine.com/region:cn-beijing/docs/seedance-2-5#2.5_compatibility), `InvalidParameter.TaskTypeConstraint` after the task is paid for): another ratio is refused with that reason, in the form and by the control plane |
| Duration | all | yes, the model's range | A number with its range under it; Replicate and LobeChat add a slider, left out |
| Seed | Replicate, LobeChat, ComfyUI; fal in its schema only | yes, empty is random | Row 1. LobeChat's dice button left out: empty already asks for a random one |
| Sound | fal, Replicate, ComfyUI, LobeChat | yes, where the model has it | Row 1 |
| Cost estimate | Dreamina (credits on the button), fal (price and token formula under the result), ComfyUI (price badge), Replicate (price table below the page) | yes, beside Generate | Row 3: tokens and dollars before Generate, at Ark's width × height of the resolution and ratio (its create-task reference; Adaptive at 16:9); the card and the page show the billed tokens after |
| Examples / try a sample | Dreamina ("Dùng thử" cards), Replicate (Examples), fal (Examples tab) | no | No curated prompt library in scope |
| History of results | LobeChat (feed), Replicate (predictions), Dreamina (sessions) | already there | The Studio's list (issue #2474) |
| Status while made | fal ("Idle"), Replicate ("Generated in"), LobeChat (loading item) | already there | Queued, Generating, Ready chips |
| Error in plain words, raw below | ComfyUI (plain words), LobeChat (`VideoErrorItem`, copy), new-api (`fail_reason`, details dialog) | yes | Row 6 |
| Make again / reuse settings | LobeChat ("reuse settings"), Replicate ("Tweak it") | yes | Row 5; a ratio a Bot or the CLI left to the model comes back as Adaptive, a length as the one Ark made |
| Download | fal, Replicate | already there | The page's Download |
| Reset to defaults | fal, Replicate | no | The form opens with the defaults each time |
| JSON / API / code tabs | fal, Replicate | no | The owner writes a prompt; the API is the OpenAPI contract and the CLI |
| Prompt rewrite, camera fixed, watermark, web search, bitrate, codec, end-user id, draft | LobeChat, fal, Dreamina | no | Not in the issue's rows; draft is out of scope |

## What the numbers come from

- Tokens: width × height × 24 × seconds / 1024 at the resolution's 16:9 size (new-api `:455-464`; fal says the same
  under its result). ComfyUI counts one more frame (24 × seconds + 1); Ark bills 108,900 for 5 s at 720p, the
  estimate says 108,000.
- Dollars a million tokens: LiteLLM's Volcengine price a second divided by the tokens of a second, which is
  Volcengine's list price in yuan at 7 to the dollar: Seedance 2.5 $10 (480p, 720p) and $11 (1080p); 2.0 $46/7 and
  $51/7; 2.0 Fast $37/7; 2.0 Mini $23/7. 1.0 and 1.5 have no LiteLLM price: their tokens are shown alone.

## Screens

fal.ai's playground, "More" opened: prompt, resolution, duration, sound, then ratio; the price and the token
formula under the result.

![fal.ai Seedance 2.0 playground](assets/2505/fal-playground.jpg)

Replicate's playground: first and last frame, references, then duration, resolution, ratio, sound, seed; "Tweak it"
beside the result.

![Replicate Seedance 2.0 playground](assets/2505/replicate-playground.jpg)

Dreamina's prompt bar: the first-frame tile, model, reference mode, ratio and resolution popover, length, and the
credits beside Generate.

![Dreamina's prompt bar and ratio popover](assets/2505/dreamina-prompt-bar.jpg)

BytePlus ModelArk's public model page (its try page is behind a terms agreement): the model's resolutions and
durations.

![BytePlus ModelArk Dreamina-Seedance-2.5](assets/2505/byteplus-model-limits.jpg)
