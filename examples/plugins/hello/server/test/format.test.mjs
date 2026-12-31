// The package against Agent Plugins 1.0.0: its two JSON schemas and the rules of the text they do not say.
// https://github.com/agentplugins/agent-plugins-spec/blob/main/spec/1.0.0.md
import assert from "node:assert/strict"
import { readdirSync, readFileSync } from "node:fs"
import { test } from "node:test"

import Ajv2020 from "ajv/dist/2020.js"

const read = (path) => readFileSync(new URL(path, import.meta.url), "utf8")
const json = (path) => JSON.parse(read(path))

function assertValid(schema, value) {
  const validate = new Ajv2020({ allErrors: true }).compile(json(`schemas/${schema}`))
  assert.ok(validate(value), JSON.stringify(validate.errors, null, 2))
}

// §7.2.1: localhost, all of 127.0.0.0/8, or ::1. A URL's parser has written an IPv4 address out in full.
const isLoopback = ({ hostname }) => /^(localhost|127(\.\d+){3}|\[::1\])$/.test(hostname)

test("loopback is the whole range and nothing that looks like it", () => {
  for (const host of ["localhost", "127.0.0.1", "127.0.0.2", "127.255.1.9", "127.1", "[::1]"]) {
    assert.ok(isLoopback(new URL(`http://${host}:3001/mcp`)), host)
  }
  for (const host of ["128.0.0.1", "127.0.0.1.example.com", "localhost.example.com", "[::2]"]) {
    assert.ok(!isLoopback(new URL(`http://${host}/mcp`)), host)
  }
})

test("plugin.json is a 1.0.0 manifest", () => {
  assertValid("plugin.schema.json", json("../../plugin.json"))
})

test("mcp.json is a 1.0.0 configuration of streamable-http servers", () => {
  const config = json("../../mcp.json")
  assertValid("mcp.schema.json", config)

  for (const [name, server] of Object.entries(config.mcpServers)) {
    assert.equal(server.type, "streamable-http", `${name}: the plugin's code does not run on its client's machine`)

    // §7.2.1: absolute, no user or fragment, and HTTPS unless the host is loopback.
    const url = new URL(server.url)
    assert.equal(url.username + url.password + url.hash, "", name)
    assert.ok(url.protocol === "https:" || (url.protocol === "http:" && isLoopback(url)), `${name}: ${server.url}`)
  }
})

// §7.1 and https://agentskills.io/specification: the name is the directory's, and there is a description.
test("every skill is an Agent Skill", () => {
  const skills = readdirSync(new URL("../../skills/", import.meta.url))
  assert.ok(skills.length > 0)

  for (const skill of skills) {
    const frontmatter = read(`../../skills/${skill}/SKILL.md`).match(/^---\n([\s\S]*?)\n---\n/)
    assert.ok(frontmatter, `${skill}: no frontmatter`)

    const field = (key) => frontmatter[1].match(new RegExp(`^${key}: (.+)$`, "m"))?.[1] ?? ""
    assert.equal(field("name"), skill)
    assert.match(skill, /^(?!.*--)[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?$/)
    assert.ok(field("description").length > 0 && field("description").length <= 1024, `${skill}: description`)
  }
})
