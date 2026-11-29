import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'

export default defineConfig({
  plugins: [react(), tailwindcss()],
  server: {
    port: 5173,
    // In dev the browser talks to Vite; API calls are proxied to the Go server
    // so no CORS configuration is needed during development.
    proxy: {
      '/v1': 'http://localhost:8080',
      '/healthz': 'http://localhost:8080',
      '/hooks': 'http://localhost:8080',
      '/forms': 'http://localhost:8080',
      '/status-pages': 'http://localhost:8080',
    },
  },
})