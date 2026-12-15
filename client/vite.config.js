import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'

// https://vite.dev/config/
export default defineConfig({
  plugins: [vue()],
  // 前端和媒体请求共用同源 Cookie，后端收到浏览器的原始 Host。
  server: { proxy: { '/api': { target: 'http://127.0.0.1:9090', rewrite: path => path.slice(4) } } },
})
