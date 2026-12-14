import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'

export default defineConfig({
  plugins: [react()],
  // Served at {APP_BASE_URL}/brand/ by the Go server (registerBrandPortal).
  base: '/brand/',
  server: {
    port: 5174,
    proxy: {
      // Only the brand API goes to Go; the portal's own pages under /brand/
      // are served by Vite.
      '^/brand/(register|login|logout|me|verify|unsubscribe|dashboard|deals|category-intel|deal-performance|optimize|pricing-tiers|transactions|funding|statement|deposit|export|stripe-webhook|competitive-intel|category-alerts|category-report|subscription|feedback|logo)': 'http://localhost:8080',
      '/api': 'http://localhost:8080',
    },
  },
  build: {
    outDir: '../static-brand',
  },
  // vitest, set up as in frontend/vite.config.ts.
  // @ts-expect-error vitest/config extends vite config
  test: {
    environment: 'jsdom',
    globals: true,
    setupFiles: ['./src/test-setup.ts'],
    include: ['src/**/*.{test,spec}.{ts,tsx}'],
  },
})
