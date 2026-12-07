import githubLight from "shiki/themes/github-light.mjs"
import { describe, expect, it } from "vitest"

import { codePlugin, readableDarkTheme, readableLightTheme } from "./code-plugin"

function rgb(color: string): [number, number, number] {
  return [1, 3, 5].map((start) => Number.parseInt(color.slice(start, start + 2), 16)) as [
    number,
    number,
    number,
  ]
}

function luminance(color: string) {
  const [r, g, b] = rgb(color).map((channel) => {
    const value = channel / 255
    return value <= 0.04045 ? value / 12.92 : ((value + 0.055) / 1.055) ** 2.4
  }) as [number, number, number]
  return 0.2126 * r + 0.7152 * g + 0.0722 * b
}

function hue(color: string) {
  const [r, g, b] = rgb(color).map((channel) => channel / 255) as [number, number, number]
  const max = Math.max(r, g, b)
  const min = Math.min(r, g, b)
  const delta = max - min
  if (delta === 0) return null
  if (max === r) return (((g - b) / delta + (g < b ? 6 : 0)) * 60) % 360
  if (max === g) return (((b - r) / delta + 2) * 60) % 360
  return (((r - g) / delta + 4) * 60) % 360
}

function hueDelta(a: number | null, b: number | null) {
  if (a === null && b === null) return 0
  if (a === null || b === null) return Number.POSITIVE_INFINITY
  const diff = Math.abs(a - b) % 360
  return diff > 180 ? 360 - diff : diff
}

function contrast(a: string, b: string) {
  const [x, y] = [luminance(a), luminance(b)]
  return (Math.max(x, y) + 0.05) / (Math.min(x, y) + 0.05)
}

// What light code sits on: the code block (--secondary, zinc-50), Shiki's editor background and the token
// backgrounds of github-light's diff scopes.
const lightSurfaces = ["#fafafa", "#ffffff", "#ffeef0", "#f0fff4", "#ffebda"]
// What dark code sits on: the app canvas (#0a0a0a), raised card (#161616), and Shiki's dark editor background.
const darkSurfaces = ["#0a0a0a", "#161616", "#0d1117"]

const rules = (theme: typeof githubLight) =>
  (theme.tokenColors ?? []).flatMap(({ scope, settings }) =>
    settings.foreground ? [{ scope, ...settings, foreground: settings.foreground }] : [],
  )

describe("code plugin", () => {
  it("highlights light code at 4.5:1 on every light code surface", () => {
    for (const { scope, foreground, background } of rules(readableLightTheme)) {
      // A scope with a dark fill draws light text on it and keeps github-light's colours (the next test).
      if (background && !lightSurfaces.includes(background)) continue
      for (const surface of background ? [background] : lightSurfaces) {
        expect
          .soft(
            contrast(foreground, surface),
            `${JSON.stringify(scope)} ${foreground} on ${surface}`,
          )
          .toBeGreaterThanOrEqual(4.5)
      }
    }
  })

  it("highlights dark code at 4.5:1 on every dark code surface and token fill", () => {
    for (const { scope, foreground, background } of rules(readableDarkTheme)) {
      for (const surface of background ? [background] : darkSurfaces) {
        expect
          .soft(
            contrast(foreground, surface),
            `${JSON.stringify(scope)} ${foreground} on ${surface}`,
          )
          .toBeGreaterThanOrEqual(4.5)
      }
    }
  })

  it("keeps github-light's hues and tells its colors apart", () => {
    const base = rules(githubLight)
    const readable = rules(readableLightTheme)
    expect(readable.map(({ scope }) => scope)).toEqual(base.map(({ scope }) => scope))
    const distinct = (list: typeof base) => new Set(list.map(({ foreground }) => foreground)).size
    expect(distinct(readable)).toBe(distinct(base))
    const filled = (list: typeof base) =>
      list.filter(({ background }) => background && !lightSurfaces.includes(background))
    expect(filled(readable)).toEqual(filled(base))
    for (let i = 0; i < base.length; i += 1) {
      const from = base[i]!.foreground
      const to = readable[i]!.foreground
      expect
        .soft(hueDelta(hue(from), hue(to)), `${JSON.stringify(base[i]!.scope)} ${from} -> ${to}`)
        .toBeLessThan(2)
    }
  })

  it("pairs the readable light and dark themes", () => {
    const [light, dark] = codePlugin.getThemes()
    expect(light).toBe(readableLightTheme)
    expect(dark).toBe(readableDarkTheme)
  })
})
