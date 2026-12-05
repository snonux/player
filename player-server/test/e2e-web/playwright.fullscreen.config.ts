import { defineConfig, devices } from '@playwright/test';
import base from './playwright.config';

// Fullscreen video chrome (mouse-at-bottom reveal of the progress bar and its
// frame preview) in installed Chrome and installed Firefox, against the
// standard testdata server described in README.md. Playwright's bundled
// Firefox cannot decode the H.264 fixture, so the system Firefox is used.
export default defineConfig(base, {
  testMatch: /\/fullscreen-video-chrome\.test\.ts$/,
  reporter: 'list',
  projects: [
    { name: 'chrome', use: { ...devices['Desktop Chrome'], channel: 'chrome' } },
    { name: 'firefox', use: { ...devices['Desktop Firefox'], channel: 'moz-firefox',
      launchOptions: { executablePath: process.env.PLAYER_FIREFOX || '/usr/lib64/firefox/firefox' } } },
  ],
});
