import { defineConfig, devices } from '@playwright/test'

export default defineConfig({
  testDir: './tests/e2e',
  timeout: 45_000,
  expect: { timeout: 15_000 },
  fullyParallel: false,
  workers: 1,
  retries: process.env.CI ? 1 : 0,
  reporter: 'line',
  use: {
    baseURL: 'http://127.0.0.1:4173',
    trace: 'retain-on-failure',
  },
  webServer: {
    // Exercise the production bundle so on-demand dev dependency optimization
    // cannot reload a page while an interaction is in progress. The dedicated
    // output directory avoids overwriting the developer's existing dist.
    command: 'npm run build:assets -- --outDir node_modules/.cache/novapanel-e2e-dist --base /app/ --emptyOutDir && npm run preview -- --outDir node_modules/.cache/novapanel-e2e-dist --base /app/ --host 127.0.0.1 --port 4173 --strictPort',
    url: 'http://127.0.0.1:4173/app/',
    reuseExistingServer: false,
    timeout: 120_000,
  },
  projects: [
    { name: 'chromium', use: { ...devices['Desktop Chrome'] } },
  ],
})
