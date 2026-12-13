import { defineConfig, devices } from '@playwright/test'

// E2E_PORT runs the suite on another port when 8080 is busy (default 8080).
const port = process.env.E2E_PORT || '8080'
// Its own throwaway database per port, so two runs never drop each other's.
const db = port === '8080' ? 'pennyai_playwright' : `pennyai_playwright_${port}`

export default defineConfig({
  testDir: './e2e',
  timeout: 30_000,
  retries: 0,
  workers: 1,
  use: {
    baseURL: `http://localhost:${port}`,
    ...devices['Pixel 5'],
  },
  projects: [
    {
      name: 'chromium',
      use: { ...devices['Pixel 5'] },
    },
  ],
  webServer: {
    // A throwaway local PostgreSQL database per run (production is Postgres,
    // so the end-to-end suite must be too). TEST_MODE enables /auth/test-login
    // and nothing in this command reads the repo's .env secrets for sending:
    // Clerk is left unconfigured. SEED_DEMO_DEALS=1 seeds the demo swap deals
    // (e2e/swap.spec.ts relies on them); the server never seeds them otherwise.
    command:
      `cd .. && dropdb --if-exists ${db} && createdb ${db} && npm run --prefix frontend build && ` +
      `TEST_MODE=true SEED_DEMO_DEALS=1 PORT=${port} ` +
      `DATABASE_URL="postgres://localhost:5432/${db}?sslmode=disable" go run .`,
    url: `http://localhost:${port}/health`,
    reuseExistingServer: !process.env.CI,
    timeout: 60_000,
  },
})
