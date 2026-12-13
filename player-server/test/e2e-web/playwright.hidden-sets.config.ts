import { defineConfig, devices } from '@playwright/test';
import base from './playwright.config';

// Isolated server from the scenario fixture. PLAYER_URL must be this origin
// so the fixture and the browser talk to the same loopback port.
const origin = process.env.PLAYER_URL || 'http://127.0.0.1:18083';

export default defineConfig({
  ...base,
  testIgnore: [],
  testMatch: /hidden-sets\.test\.ts$/,
  timeout: 120_000,
  workers: 1,
  fullyParallel: false,
  reporter: [['list']],
  use: { ...base.use, baseURL: origin },
  projects: [
    {
      name: 'chrome',
      use: { ...devices['Desktop Chrome'], channel: 'chrome' },
    },
    {
      name: 'firefox',
      use: {
        ...devices['Desktop Firefox'],
        channel: 'moz-firefox',
        launchOptions: {
          executablePath: process.env.PLAYER_FIREFOX || '/usr/lib64/firefox/firefox',
        },
      },
    },
  ],
});
