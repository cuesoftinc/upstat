import { defineConfig, devices } from "@playwright/test";

/**
 * E2E harness — runs in TEST_MODE against the in-app mock server (org web
 * standard: Playwright journeys mirror design.md §8.4, TEST_MODE only).
 *
 * PW_PORT overrides the server port; each repo reserves its own default
 * lane so parallel local runs across sibling repos never collide. CI builds
 * first and runs against `next start`; local runs use the dev server.
 */
const PORT = Number(process.env.PW_PORT ?? 3131);

export default defineConfig({
  testDir: "./e2e",
  timeout: 60_000,
  // Repo-specific: the mock store is one shared, mutable narrative per
  // server — the W3 journey mutates it (orgs, incidents), so specs run
  // one at a time.
  fullyParallel: false,
  workers: 1,
  forbidOnly: !!process.env.CI,
  retries: 0,
  reporter: process.env.CI ? "github" : "list",
  use: {
    baseURL: `http://127.0.0.1:${PORT}`,
    trace: "on-first-retry",
    // The app's default theme is dark (key absent); the suite runs light.
    storageState: {
      cookies: [],
      origins: [
        {
          origin: `http://127.0.0.1:${PORT}`,
          localStorage: [{ name: "upstat.theme", value: "light" }],
        },
      ],
    },
  },
  projects: [
    {
      name: "chromium",
      use: { ...devices["Desktop Chrome"], colorScheme: "light" },
    },
  ],
  webServer: {
    command: process.env.CI
      ? `npm run start -- -p ${PORT} --hostname 127.0.0.1`
      : `npm run dev -- -p ${PORT} --hostname 127.0.0.1`,
    url: `http://127.0.0.1:${PORT}/signin`,
    reuseExistingServer: !process.env.CI,
    // CI post-mortems: two runner-side server deaths (ERR_ABORTED
    // mid-suite) left no evidence — Playwright discards webServer
    // output unless piped; piping lands it in the report artifact.
    stdout: "pipe",
    stderr: "pipe",
    timeout: 120_000,
    env: {
      NEXT_PUBLIC_TEST_MODE: "true",
      PORT: String(PORT),
    },
  },
});
