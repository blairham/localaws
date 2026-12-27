import { defineConfig } from "@playwright/test";

// The console's end-to-end tests: a real localaws (built from this tree, with
// the console from `make ui` embedded) on a port of its own, driven in a
// browser. Run them with `make ui-test`.
const port = process.env.LOCALAWS_E2E_PORT ?? "4610";

export default defineConfig({
  testDir: "e2e",
  // One server holds the state, and each test resets it first.
  workers: 1,
  fullyParallel: false,
  forbidOnly: !!process.env.CI,
  timeout: 60_000,
  expect: { timeout: 10_000 },
  reporter: process.env.CI ? [["list"], ["html", { open: "never" }]] : "list",
  use: {
    baseURL: `http://127.0.0.1:${port}`,
    // Locally, the Chrome already installed (PLAYWRIGHT_CHANNEL=chrome) saves
    // downloading Playwright's; CI installs its Chromium.
    channel: process.env.PLAYWRIGHT_CHANNEL || undefined,
    trace: "retain-on-failure",
    screenshot: "only-on-failure",
  },
  webServer: {
    command: `go run ../cmd/localaws serve -listen 127.0.0.1:${port}`,
    url: `http://127.0.0.1:${port}/_localaws/health`,
    timeout: 180_000,
    reuseExistingServer: false,
    stdout: "ignore",
    stderr: process.env.LOCALAWS_E2E_LOG ? "pipe" : "ignore",
    // No user configuration or project file decides the services: all run.
    env: { XDG_CONFIG_HOME: "/nonexistent-localaws-e2e", LOCALAWS_SERVICES: "" },
  },
});
