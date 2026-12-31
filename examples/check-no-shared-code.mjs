// Fails when a plugin under examples/plugins and Hypomnema share code, in either direction (issue #3081): the
// examples are what a plugin written in another repository looks like. Starting an example's server is fine, as a
// test does; importing from it is not. Code copied by hand is not seen: that is the reviewer's.
import { execFileSync } from "node:child_process"
import { lstatSync, readFileSync, readlinkSync } from "node:fs"
import { builtinModules } from "node:module"
import { dirname, posix } from "node:path"

const root = new URL("../", import.meta.url)
const read = (path) => readFileSync(new URL(path, root), "utf8")
// Tracked and new files; ignored ones (node_modules) are not ours.
const files = execFileSync("git", ["ls-files", "-z", "--cached", "--others", "--exclude-standard"], {
  cwd: root,
  encoding: "utf8",
})
  .split("\0")
  .filter(Boolean)

const code = /\.(go|[cm]?[jt]sx?|html|css|swift|rs)$/
// The path in: import x from "…", import "…", import("…"), require("…"), @import "…"
const specifiers =
  /(?:\bfrom\s*|\bimport\s*\(\s*|\bimport\s+|\brequire\s*\(\s*|@import\s+)["'`]([^"'`\n]+)["'`]/gm
const goEmbeds = /^\/\/go:embed (.+)$/gm
// Go's: import "…", with a name or _ before it, and every line of import (…).
const goImports = /^import\s+(?:\(([^)]*)\)|\S*\s*(["`][^"`\n]+["`]))/gm
// A page's and a stylesheet's: src="…", href="…" and url(…), quoted or not. A bare name is a file beside it.
const references = /(?:\b(?:src|href)\s*=\s*|\burl\(\s*)(?:"([^"]*)"|'([^']*)'|([^\s"'>)]+))/gi

function imports(path) {
  const text = read(path)
  const found = [...text.matchAll(path.endsWith(".go") ? goEmbeds : specifiers)].map((m) => m[1])

  if (path.endsWith(".go")) {
    const uncommented = text.replace(/\/\*[\s\S]*?\*\/|\/\/.*$/gm, "")
    for (const [, group, one] of uncommented.matchAll(goImports)) {
      found.push(...[...(group ?? one).matchAll(/["`]([^"`]+)["`]/g)].map((m) => m[1]))
    }
  }
  if (/\.(html|css)$/.test(path)) {
    for (const [, double, single, bare] of text.matchAll(references)) {
      const url = double ?? single ?? bare
      // An address (https:, data:) and a place in the page itself are no file's.
      if (/^([a-z][a-z0-9+.-]*:|\/\/|#|$)/i.test(url)) continue
      found.push(/^[./]/.test(url) ? url : `./${url}`)
    }
  }

  return [...new Set(found)]
}

const failures = []
const plugins = new Map() // a plugin's folder -> the packages its package.json files declare

for (const file of files) {
  const plugin = file.match(/^examples\/plugins\/[^/]+\//)?.[0]
  if (!plugin) continue
  if (!plugins.has(plugin)) plugins.set(plugin, new Set())
  if (posix.basename(file) !== "package.json") continue

  const { dependencies = {}, devDependencies = {} } = JSON.parse(read(file))
  for (const [name, version] of Object.entries({ ...dependencies, ...devDependencies })) {
    // A published version only: file:, link:, workspace: and a repository all bring code from elsewhere.
    if (!/^\d+\.\d+\.\d+$/.test(version)) failures.push(`${file}: ${name} is not pinned to a published version`)
    plugins.get(plugin).add(name)
  }
}

for (const file of files) {
  const plugin = file.match(/^examples\/plugins\/[^/]+\//)?.[0]
  const stat = lstatSync(new URL(file, root), { throwIfNoEntry: false })
  if (!stat) continue // deleted, not yet staged

  if (stat.isSymbolicLink()) {
    const target = posix.join(dirname(file), readlinkSync(new URL(file, root)))
    if (plugin ? !target.startsWith(plugin) : target.startsWith("examples/")) {
      failures.push(`${file}: a link to ${target}`)
    }
    continue
  }

  if (!code.test(file) && !/(^|\/)(package|tsconfig[^/]*)\.json$/.test(file)) continue

  if (plugin) {
    if (!code.test(file)) continue

    for (const path of imports(file)) {
      const name = path.split("/", path.startsWith("@") ? 2 : 1).join("/")
      const inside = path.startsWith(".") && posix.join(dirname(file), path).startsWith(plugin)
      const builtin = path.startsWith("node:") || builtinModules.includes(name)
      if (!inside && !builtin && !plugins.get(plugin).has(name)) {
        failures.push(`${file}: imports ${path}, which is not in ${plugin}`)
      }
    }
  } else if (file.startsWith("examples/")) {
    continue
  } else if (file.endsWith(".json")) {
    if (read(file).includes("examples/plugins")) failures.push(`${file}: names examples/plugins`)
  } else {
    for (const path of imports(file)) {
      const target = path.startsWith(".") ? posix.join(dirname(file), path) : path
      if (/(^|\/)examples\/plugins(\/|$)/.test(target)) failures.push(`${file}: imports ${path}`)
    }
  }
}

if (plugins.size === 0) failures.push("no plugin found under examples/plugins")

if (failures.length > 0) {
  console.error(`examples and Hypomnema must share no code:\n${failures.join("\n")}`)
  process.exit(1)
}
console.log(`no shared code: ${[...plugins.keys()].join(" ")}`)
