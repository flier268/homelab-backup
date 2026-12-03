import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'

// `pnpm run dev` proxies /api to a running `backupctl web serve`. The
// server checks the Host header, so add the dev server's host
// (localhost:5173) to trusted_hosts in web.yaml; see webui/README.md.
const env = (globalThis as { process?: { env: Record<string, string | undefined> } }).process?.env ?? {}

export default defineConfig({
  plugins: [vue()],
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    // Hashed files under assets/: the server caches them for a year.
    assetsDir: 'assets',
    // Keep every asset a file; the CSP refuses inline data scripts.
    assetsInlineLimit: 0,
    // One bundle for a locally served admin app; no need to split it.
    chunkSizeWarningLimit: 2000,
  },
  server: {
    proxy: {
      '/api': {
        target: env.HB_API ?? 'http://127.0.0.1:8765',
        changeOrigin: false,
      },
    },
  },
})
