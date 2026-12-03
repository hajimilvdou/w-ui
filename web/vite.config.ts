import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import path from 'path'

const app = process.env.APP || 'admin'
const validApps = new Set(['probe', 'user', 'admin'])
if (!validApps.has(app)) {
  throw new Error(`Invalid APP target: ${app}`)
}

export default defineConfig({
  plugins: [react()],
  root: path.resolve(__dirname, 'entries', app),
  // Relative base './' for admin & user allows hot-rotating random secret paths without rebuilding frontend!
  base: app === 'probe' ? '/' : './',
  resolve: {
    alias: {
      '@shared': path.resolve(__dirname, 'src/shared'),
      '@admin': path.resolve(__dirname, 'src/admin'),
      '@user': path.resolve(__dirname, 'src/user'),
      '@probe': path.resolve(__dirname, 'src/probe'),
    },
  },
  css: {
    postcss: path.resolve(__dirname, 'postcss.config.js'),
  },
  build: {
    outDir: path.resolve(__dirname, '../internal/master/webui/dist', app),
    emptyOutDir: true,
    sourcemap: false,
    minify: 'esbuild',
    rollupOptions:
      app === 'admin'
        ? {
            output: {
              // Consolidate lucide-react icons & shared UI modules into a single shared chunk
              // so lazy-loaded admin pages never trigger HTTP/1.1 waterfalls of tiny 0.4KB icon chunks.
              manualChunks(id) {
                if (id.includes('node_modules/lucide-react')) return 'icons'
                if (id.includes('/src/shared/')) return 'shared'
                return undefined
              },
            },
          }
        : undefined,
  },
})
