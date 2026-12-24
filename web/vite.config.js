import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'

// 开发模式：Vite dev server 将 /api 代理到本地 Go 服务（默认 127.0.0.1:8080）。
// 生产模式：vite build 产出 dist/，由 Go 服务直接托管（同源，适配 fnOS iframe 网关）。
export default defineConfig({
  plugins: [vue()],
  server: {
    host: '127.0.0.1',
    port: 5173,
    proxy: {
      '/api': process.env.MA_API || 'http://127.0.0.1:8080',
      // 飞牛宿主 SDK（Go 服务嵌入托管）：dev 模式下代理到同一服务，避免 404
      '/trim-web-app.js': process.env.MA_API || 'http://127.0.0.1:8080',
    },
  },
  build: {
    outDir: 'dist',
    target: 'esnext',
    sourcemap: false,
  },
})
