import { defineConfig } from "@playwright/test";

export default defineConfig({
  testDir: "./tests",
  timeout: 60_000,
  workers: 1,
  reporter: "line",
  use: {
    browserName: "chromium",
    actionTimeout: 9000,
    ignoreHTTPSErrors: true,
    launchOptions: { executablePath: process.env.CHROMIUM || undefined },
    locale: "en-US",
    timezoneId: "UTC"
  }
});
