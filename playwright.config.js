const { defineConfig, devices } = require('@playwright/test');

module.exports = defineConfig({
  testDir: './tests/e2e',
  timeout: 30_000,
  expect: { timeout: 5_000 },
  fullyParallel: false,
  // The disposable panel uses SQLite plus two durable workers. Keeping the
  // UI gate serial in CI avoids tests contending with that shared state and
  // keeps long customer journeys within their per-test timeout.
  ...(process.env.CI ? { workers: 1 } : {}),
  reporter: process.env.CI ? 'line' : 'list',
  use: {
    baseURL: process.env.STEPANEL_E2E_BASE_URL || 'http://127.0.0.1:18090',
    trace: 'retain-on-failure',
    screenshot: 'only-on-failure',
    video: 'retain-on-failure',
  },
  projects: [
    // PLAYWRIGHT_CHANNEL=chrome uses an installed Google Chrome on hosts
    // where Playwright's bundled Chromium is unsupported.
    {
      name: 'chromium',
      testIgnore: '**/*.parallel.spec.js',
      workers: 1,
      use: { ...devices['Desktop Chrome'], ...(process.env.PLAYWRIGHT_CHANNEL ? { channel: process.env.PLAYWRIGHT_CHANNEL } : {}) },
    },
    {
      // Keep the shared SQLite-backed UI suite deterministic. These tests use
      // independent authenticated sessions and read-only operations, and run
      // only after the serial project has finished.
      name: 'parallel-sessions',
      testMatch: '**/*.parallel.spec.js',
      dependencies: ['chromium'],
      workers: process.env.CI ? 2 : undefined,
      use: { ...devices['Desktop Chrome'], ...(process.env.PLAYWRIGHT_CHANNEL ? { channel: process.env.PLAYWRIGHT_CHANNEL } : {}) },
    },
  ],
});
