import { expect, test } from "vitest"

import {
  INTEGRATIONS_TABS,
  SETTINGS_NAV_GROUPS,
  isSectionActive,
  searchSettings,
} from "@/components/settings-search"

const path = "/settings/social-listening"

test("Social listening is a tab of Integrations and is found by the Settings search", () => {
  expect(INTEGRATIONS_TABS.map((tab) => tab.to)).toContain(path)

  const integrations = SETTINGS_NAV_GROUPS.flatMap((group) => group.sections).find(
    (section) => section.to === "/settings/integrations",
  )
  expect(integrations && isSectionActive(integrations, path)).toBe(true)

  expect(searchSettings("reddit")).toMatchObject([
    { to: path, label: "Social listening", parent: "Integrations", group: "Connections" },
  ])
})
