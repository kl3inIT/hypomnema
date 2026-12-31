import { defineConfig, devices, type PlaywrightTestConfig } from "@playwright/test"

// Runs against the production build, as the control plane serves it: the client's own tests on Vite's preview with a
// fake client API, and the server and notification renewal tests on the control plane itself (tests/server).
// The servers start in order, so the control plane embeds the build prepared by CI or the first server.
const server = "http://127.0.0.1:4180"
// The control plane's part that opens an example plugin's page (tests/plugins), beside the example itself.
const plugins = "http://127.0.0.1:4181"
const preview = "pnpm preview --host 127.0.0.1 --port 4173 --strictPort"
const prebuilt = process.env.PLAYWRIGHT_PREBUILT === "1"

function selectedProjects(argv: string[]): Set<string> | null {
  const selected = new Set<string>()
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i]
    if (arg.startsWith("--project=")) {
      selected.add(arg.slice("--project=".length))
    } else if (arg === "--project" && i + 1 < argv.length) {
      selected.add(argv[++i])
    }
  }
  return selected.size > 0 ? selected : null
}

const selected = selectedProjects(process.argv)
const needPreview = selected === null || selected.has("phone") || selected.has("desktop")
const needServer = selected === null || selected.has("server")
const needPlugins = selected === null || selected.has("plugins")

const webServer: NonNullable<PlaywrightTestConfig["webServer"]> = []
if (needPreview) {
  webServer.push({
    command: prebuilt ? preview : `pnpm build && ${preview}`,
    url: "http://127.0.0.1:4173",
    reuseExistingServer: !process.env.CI,
    // The build runs the React Compiler; on a busy machine it takes longer than the default minute.
    timeout: 180_000,
  })
}
if (needServer) {
  webServer.push({
    command:
      !needPreview && !prebuilt ? "pnpm build && go run ./tests/server" : "go run ./tests/server",
    url: `${server}/readyz`,
    reuseExistingServer: !process.env.CI,
    // The first build of the control plane on a fresh cache takes minutes.
    timeout: 600_000,
    gracefulShutdown: { signal: "SIGTERM", timeout: 5_000 },
  })
}
if (needPlugins) {
  webServer.push({
    command:
      !needPreview && !needServer && !prebuilt
        ? "pnpm build && go run ./tests/plugins"
        : "go run ./tests/plugins",
    url: `${plugins}/readyz`,
    reuseExistingServer: !process.env.CI,
    timeout: 600_000,
    gracefulShutdown: { signal: "SIGTERM", timeout: 5_000 },
  })
}

export default defineConfig({
  // A feature's own browser tests are in its folder (src/features/<feature>/tests), the others in tests/.
  testDir: ".",
  testMatch: ["tests/**/*.spec.ts", "src/features/*/tests/*.spec.ts"],
  fullyParallel: !!process.env.CI,
  forbidOnly: !!process.env.CI,
  reporter: process.env.CI ? "github" : "list",
  use: { baseURL: "http://127.0.0.1:4173" },
  projects: [
    {
      name: "phone",
      use: { ...devices["Pixel 7"] },
      testIgnore: ["server.spec.ts", "plugins.spec.ts"],
    },
    {
      name: "desktop",
      use: { ...devices["Desktop Chrome"] },
      testIgnore: ["server.spec.ts", "plugins.spec.ts"],
    },
    {
      name: "server",
      use: { ...devices["Desktop Chrome"], baseURL: server },
      testMatch: "server.spec.ts",
    },
    {
      name: "plugins",
      // One plugin and one owner for every test.
      fullyParallel: false,
      use: { ...devices["Desktop Chrome"], baseURL: plugins },
      testMatch: "plugins.spec.ts",
    },
  ],
  webServer,
})
