import { defineConfig } from "@playwright/test";

export default defineConfig({
  testDir: "./tests",
  fullyParallel: false,
  workers: 1,
  reporter: "list",
  use: {
    baseURL: "http://127.0.0.1:8788",
    channel: process.env.ANTON_BROWSER_CHANNEL || "chrome",
    viewport: { width: 1440, height: 1000 },
  },
  webServer: {
    command: "node tests/serve.mjs",
    url: "http://127.0.0.1:8788",
    reuseExistingServer: false,
    timeout: 60000,
  },
});
