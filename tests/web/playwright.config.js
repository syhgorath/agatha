import { defineConfig } from "@playwright/test";

export default defineConfig({
  testMatch: "*.spec.js",
  globalSetup: "./build.js",
  fullyParallel: true,
  workers: 4,
  timeout: 30_000,
  retries: 0, // aralıklı düşen test gizlenmesin
  forbidOnly: true,
  reporter: "list",
  use: {
    channel: "chrome", // kurulu Chrome; ayrıca tarayıcı indirilmez
    locale: "tr-TR",
    trace: "retain-on-failure",
  },
});
