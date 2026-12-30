import type { SettingsTabItem } from "@/components/settings-search"

// What a feature adds to the core's screens, declared in its module.ts (issue #3060). The core finds the folders by
// itself, so nothing outside a feature's folder names it; its pages are its routes/ folder (vite.config.ts).
export type FeatureModule = {
  // A tab of the Integrations page, also found by the Settings search.
  integrationsTab: SettingsTabItem & { id: string; keywords: readonly string[] }
}

export const featureModules: readonly FeatureModule[] = Object.values(
  import.meta.glob<FeatureModule>("./features/*/module.ts", { eager: true, import: "default" }),
)
