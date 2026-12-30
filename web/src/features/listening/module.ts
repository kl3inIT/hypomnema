import { Radar } from "lucide-react"

import type { FeatureModule } from "@/modules"

export default {
  integrationsTab: {
    id: "social-listening",
    to: "/settings/social-listening",
    label: "Social listening",
    icon: Radar,
    keywords: ["listening", "social", "reddit", "youtube", "sources", "monitoring", "trends"],
  },
} satisfies FeatureModule
