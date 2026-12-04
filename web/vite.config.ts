import { fileURLToPath } from 'node:url'
import { cloudflare } from '@cloudflare/vite-plugin'
import react from '@vitejs/plugin-react'
import { defineConfig } from 'vite'

// Standalone Wrangler and the Vite plugin pick different dev-registry defaults.
// Point both at one directory so the local realtime helper is discoverable.
process.env.CLOUDFLARE_DEV_REGISTRY_PATH ??= fileURLToPath(
  new URL('.dev-registry/', import.meta.url),
)

export default defineConfig({
  plugins: [react(), cloudflare()],
  server: {
    port: 5184,
    strictPort: true,
    proxy: {
      '/nychie-api': {
        target: 'http://127.0.0.1:8080',
        changeOrigin: true,
        rewrite: (p) => p.replace(/^\/nychie-api/, ''),
      },
    },
  },
})
