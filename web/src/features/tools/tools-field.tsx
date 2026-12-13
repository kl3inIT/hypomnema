import { useState } from "react"

import type { ToolAccess, ToolFamilyAccess, ToolPreset } from "@/api/generated/types.gen"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Field, FieldDescription, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"

import { presetDiff, type PresetChange } from "./tools-state"
import { useToolFamilies } from "./use-tools"

const presetLabels: Record<ToolPreset, string> = { full: "Full", report: "Report" }

export function ToolsField({
  id,
  preset,
  tools,
  off,
  access,
  onChange,
  description,
}: {
  id: string
  preset: ToolPreset
  tools: string[]
  off: string[]
  access?: ToolAccess
  onChange: (change: { preset?: ToolPreset; tools?: string[]; toolsOff?: string[] }) => void
  description: string
}) {
  const families = useToolFamilies().data ?? []

  return (
    <fieldset className="flex min-w-0 flex-col gap-3">
      <legend className="mb-2 text-sm font-medium">Tools</legend>
      <FieldDescription>{description}</FieldDescription>
      <Field>
        <FieldLabel htmlFor={`${id}-preset`}>Preset</FieldLabel>
        <Select
          items={presetLabels}
          value={preset}
          onValueChange={(next) => {
            if (next) onChange({ preset: next })
          }}
        >
          <SelectTrigger id={`${id}-preset`} width="full">
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="full">Full</SelectItem>
            <SelectItem value="report">Report</SelectItem>
          </SelectContent>
        </Select>
        <FieldDescription>
          A preset is a ready-made set of tool families; the exceptions below add to it or take from
          it.{" "}
          {preset === "report"
            ? "Report: memory, artifacts, routines, web, Superset and secrets."
            : "Full: every family but phone."}
        </FieldDescription>
      </Field>
      <div className="grid gap-3 sm:grid-cols-2">
        <Field>
          <FieldLabel htmlFor={`${id}-add`}>Add exceptions</FieldLabel>
          <Input
            id={`${id}-add`}
            list={`${id}-families`}
            placeholder="phone"
            value={tools.join(",")}
            onChange={(event) => onChange({ tools: event.target.value.split(",") })}
          />
        </Field>
        <Field>
          <FieldLabel htmlFor={`${id}-remove`}>Remove exceptions</FieldLabel>
          <Input
            id={`${id}-remove`}
            list={`${id}-families`}
            placeholder="browser"
            value={off.join(",")}
            onChange={(event) => onChange({ toolsOff: event.target.value.split(",") })}
          />
        </Field>
      </div>
      <datalist id={`${id}-families`}>
        {families.map((family) => (
          <option key={family.name} value={family.name}>
            {family.description}
          </option>
        ))}
      </datalist>
      <FieldDescription>Use commas between family or tool names. Removal wins.</FieldDescription>

      {access && <SavedAccess access={access} />}
    </fieldset>
  )
}

const changes: Record<
  PresetChange,
  { label: string; variant: "success" | "destructive" | "warning" }
> = {
  added: { label: "Added", variant: "success" },
  removed: { label: "Removed", variant: "destructive" },
  unavailable: { label: "Unavailable", variant: "warning" },
}

// SavedAccess shows only the families that differ from the preset, a row each with why, and the rest as names on
// one line, as VS Code's Settings mark only modified settings and Orca's shortcuts filter by "Modified"; each tool
// stays a tap away (issue #2631).
function SavedAccess({ access }: { access: ToolAccess }) {
  const [each, setEach] = useState(false)
  const diff = presetDiff(access)

  return (
    <div className="flex min-w-0 flex-col gap-2">
      <h3 className="text-sm font-medium">
        Saved tool access
        <span className="font-normal text-muted-foreground">
          {" "}
          ·{" "}
          {diff.changed.length === 0
            ? "nothing differs from the preset"
            : `${diff.changed.length} ${diff.changed.length === 1 ? "differs" : "differ"} from the preset`}
        </span>
      </h3>
      {diff.changed.length > 0 && (
        <ul aria-label="Families that differ" className="divide-y rounded-lg border">
          {diff.changed.map(({ family, change, reason }) => (
            <li key={family.name} className="flex min-w-0 items-start gap-3 px-3 py-2 text-sm">
              <span className="min-w-0 flex-1">
                <span className="font-medium capitalize">{family.name}</span>
                <span className="block pt-0.5 text-xs text-muted-foreground">{reason}</span>
              </span>
              <Badge variant={changes[change].variant}>{changes[change].label}</Badge>
            </li>
          ))}
        </ul>
      )}
      {diff.on.length > 0 && (
        <p className="text-xs text-muted-foreground">
          <span className="font-medium text-foreground">
            On from the preset ({diff.on.length}):
          </span>{" "}
          {diff.on.join(", ")}.
        </p>
      )}
      {diff.off.length > 0 && (
        <p className="text-xs text-muted-foreground">
          <span className="font-medium text-foreground">
            Off in the preset ({diff.off.length}):
          </span>{" "}
          {diff.off.join(", ")}.
        </p>
      )}
      <div>
        <Button variant="link" size="xs" aria-expanded={each} onClick={() => setEach(!each)}>
          {each ? "Hide each tool" : "Show each tool"}
        </Button>
      </div>
      {each && (
        <ul aria-label="Saved tool access" className="divide-y rounded-lg border">
          {access.families.map((family) => (
            <FamilyTools key={family.name} family={family} />
          ))}
        </ul>
      )}
    </div>
  )
}

function FamilyTools({ family }: { family: ToolFamilyAccess }) {
  return (
    <li>
      <details className="px-3 py-2">
        <summary aria-label={`${family.name}: ${family.state}`} className="cursor-pointer text-sm">
          <span className={family.state === "unavailable" ? "text-muted-foreground" : ""}>
            <span className="font-medium capitalize">{family.name}</span>
            <span className="float-end rounded bg-muted px-2 text-xs text-muted-foreground capitalize">
              {family.state}
            </span>
            <span className="block pt-0.5 text-xs text-muted-foreground">{family.reason}</span>
          </span>
        </summary>
        <p className="mt-1 text-xs text-muted-foreground">{family.description}</p>
        <ul aria-label={`${family.name} tools`} className="mt-2 divide-y border-t">
          {family.tools.map((tool) => (
            <li key={tool.name} className="py-2 text-xs">
              <span className="font-mono break-all">{tool.name}</span>
              <span className="ms-2 text-muted-foreground capitalize">{tool.state}</span>
              <p className="text-muted-foreground">
                {tool.reason} · {tool.source}
              </p>
            </li>
          ))}
        </ul>
      </details>
    </li>
  )
}
