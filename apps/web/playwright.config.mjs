import { defineConfig } from "@playwright/test";

export default defineConfig({
  testDir: "./tests",
  timeout: 60_000,
  workers: 1,
  reporter: "line",
  use: {
    browserName: "chromium",
    channel: process.env.CHROMIUM ? undefined : "chromium",
    trace: "retain-on-failure",
    screenshot: "only-on-failure",
    actionTimeout: 9000,
    ignoreHTTPSErrors: true,
    launchOptions: { executablePath: process.env.CHROMIUM || undefined },
    locale: "en-US",
    timezoneId: "UTC"
  }
});
