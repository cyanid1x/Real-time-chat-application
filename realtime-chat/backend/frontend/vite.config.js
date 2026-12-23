import react from '@vitejs/plugin-react'
import { defineConfig } from 'vite'

// https://vite.dev/config/
export default defineConfig({
  devtools: {
    apply: 'serve',
  },
  plugins: [react()],
  server: {
    proxy: {
      '/register': 'http://localhost:8080',
      '/login': 'http://localhost:8080',
      '/profile': 'http://localhost:8080',
      '/users': 'http://localhost:8080',
      '/conversations': 'http://localhost:8080',
      '/health': 'http://localhost:8080',
    },
  },
})
