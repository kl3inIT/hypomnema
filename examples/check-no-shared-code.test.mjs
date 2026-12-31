// Each form of sharing code that check-no-shared-code.mjs is to see, alone in a small repository (issue #3081).
import assert from "node:assert/strict"
import { execFileSync, spawnSync } from "node:child_process"
import { copyFileSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { dirname, join } from "node:path"
import { test } from "node:test"

const checker = process.env.CHECKER ?? new URL("check-no-shared-code.mjs", import.meta.url)

function check(files) {
  const dir = mkdtempSync(join(tmpdir(), "no-shared-code-"))
  try {
    mkdirSync(join(dir, "examples"))
    copyFileSync(checker, join(dir, "examples/check-no-shared-code.mjs"))
    for (const [path, text] of Object.entries({ "examples/plugins/a/package.json": "{}", ...files })) {
      mkdirSync(dirname(join(dir, path)), { recursive: true })
      writeFileSync(join(dir, path), text)
    }
    execFileSync("git", ["init", "-q"], { cwd: dir })

    return spawnSync(process.execPath, ["examples/check-no-shared-code.mjs"], { cwd: dir, encoding: "utf8" })
  } finally {
    rmSync(dir, { recursive: true, force: true })
  }
}

const go = "example.com/h/examples/plugins/a/server"
const shared = {
  "go import": ["x.go", `package x\n\nimport "${go}"\n`],
  "go import with an alias": ["x.go", `package x\n\nimport hello "${go}"\n`],
  "go import for its effects": ["x.go", `package x\n\nimport _ "${go}"\n`],
  "the first of a go group": ["x.go", `package x\n\nimport (\n\t"${go}"\n)\n`],
  "a later one of a go group": ["x.go", `package x\n\nimport (\n\t"fmt" // (print)\n\n\ta "os"\n\t_ "${go}"\n)\n`],
  "go embed": ["x.go", "package x\n\n//go:embed examples/plugins/a/page.html\nvar page string\n"],
  "js import": ["x.mjs", 'import x from "./examples/plugins/a/server.mjs"\n'],
  "html src": ["web/x.html", '<script src="../examples/plugins/a/x.js"></script>'],
  "html href, unquoted": ["web/x.html", "<link rel=stylesheet href=../examples/plugins/a/x.css>"],
  "css url": ["web/x.css", "a { background: url(../examples/plugins/a/x.svg) }"],
  "css url, quoted": ["web/x.css", "a { background: url('../examples/plugins/a/x.svg') }"],
  "a plugin's html src": ["examples/plugins/a/x.html", '<script src="../../../web/x.js"></script>'],
  "a plugin's html href": ["examples/plugins/a/x.html", "<link href='/web/x.css'>"],
  "a plugin's css url": ["examples/plugins/a/x.css", 'a { background: url("../b/x.svg") }'],
}

for (const [form, [path, text]] of Object.entries(shared)) {
  test(`${form} is refused`, () => {
    const { status, stderr } = check({ [path]: text })
    assert.equal(status, 1)
    assert.match(stderr, new RegExp(`^${path}: imports `, "m"))
  })
}

test("a plugin's own files, addresses and a path to start it by are no sharing", () => {
  const { status, stderr } = check({
    "examples/plugins/a/x.html":
      '<a href="#top">x</a><img src="data:image/png;base64,AA"><img src="img/x.png"><a href="https://example.com/x">y</a>',
    "examples/plugins/a/x.css": "a { background: url(img/x.svg) }",
    "x_test.go": 'package x\n\nimport "fmt"\n\n// import "examples/plugins/a"\nvar dir = "examples/plugins/a"\n',
  })
  assert.equal(stderr, "")
  assert.equal(status, 0)
})
