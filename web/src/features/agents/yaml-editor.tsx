import "./monaco-environment"
import "monaco-editor/esm/vs/basic-languages/yaml/yaml.contribution.js"

import * as monaco from "monaco-editor"
import { configureMonacoYaml } from "monaco-yaml"
import { useEffect, useRef } from "react"

import { appearance } from "@/lib/monaco-appearance"

import { profileSchema as schema, profileSchemaUri as schemaUri } from "./profile-schema"

let configured = false

function configureYaml() {
  if (configured) return
  configured = true

  configureMonacoYaml(monaco, {
    completion: true,
    enableSchemaRequest: false,
    hover: true,
    validate: true,
    format: { enable: true },
    // The profile editor's document only: the role routing's is another shape.
    schemas: [{ uri: schemaUri, fileMatch: ["profile-yaml.yaml"], schema }],
  })
}

// YamlEditor edits YAML in Monaco; a profile's has completion, hover and errors against the profile's schema.
// It is Omnara's (Apache License 2.0, https://github.com/omnara-ai/omnara; frontend/apps/web/src/components/
// agents/AgentConfigYamlEditor.tsx): one model per editor, the theme following the page, suggestions offered on a
// new line. Changed: the schema is written here, where Omnara generates it from its server's types; the server's
// refusal is one line the page shows, so there are no markers from it.
export default function YamlEditor({
  id,
  label,
  value,
  onChange,
}: {
  id: string
  label: string
  value: string
  onChange: (value: string) => void
}) {
  const element = useRef<HTMLDivElement | null>(null)
  const model = useRef<monaco.editor.ITextModel | null>(null)
  const changed = useRef(onChange)
  const first = useRef({ value, label })

  useEffect(() => {
    changed.current = onChange
  }, [onChange])

  useEffect(() => {
    const host = element.current
    if (!host) return

    configureYaml()

    const uri = monaco.Uri.parse(`file:///${id}.yaml`)
    const text =
      monaco.editor.getModel(uri) ?? monaco.editor.createModel(first.current.value, "yaml", uri)
    model.current = text

    const editor = monaco.editor.create(host, {
      model: text,
      ariaLabel: first.current.label,
      automaticLayout: true,
      ...appearance(host),
      contextmenu: false,
      folding: false,
      glyphMargin: false,
      lineDecorationsWidth: 12,
      lineNumbersMinChars: 3,
      minimap: { enabled: false },
      overviewRulerLanes: 0,
      padding: { top: 12, bottom: 12 },
      quickSuggestions: { comments: false, other: true, strings: true },
      renderLineHighlightOnlyWhenFocus: true,
      scrollBeyondLastLine: false,
      scrollbar: { verticalScrollbarSize: 10, horizontalScrollbarSize: 10 },
      stickyScroll: { enabled: false },
      tabSize: 2,
      wordWrap: "on",
      wrappingIndent: "same",
    })

    const themes = new MutationObserver(() => editor.updateOptions(appearance(host)))
    themes.observe(document.documentElement, { attributeFilter: ["class"], attributes: true })

    const edits = text.onDidChangeContent((event) => {
      changed.current(text.getValue())

      const newLine = !event.isFlush && event.changes.some((change) => change.text.includes("\n"))
      if (!newLine || !editor.hasTextFocus()) return

      window.requestAnimationFrame(() => {
        if (editor.hasTextFocus()) editor.trigger("new-line", "editor.action.triggerSuggest", {})
      })
    })

    return () => {
      themes.disconnect()
      edits.dispose()
      editor.dispose()
      text.dispose()
      model.current = null
    }
  }, [id])

  useEffect(() => {
    const text = model.current
    if (text && value !== text.getValue()) text.setValue(value)
  }, [value])

  return (
    <div
      id={id}
      ref={element}
      data-testid="yaml-editor"
      className="h-[26rem] overflow-hidden rounded-lg border border-input bg-input/30 font-mono text-[13px] leading-[1.6] focus-within:border-ring focus-within:ring-[3px] focus-within:ring-ring/50"
    />
  )
}
