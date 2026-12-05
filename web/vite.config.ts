import { fileURLToPath, URL } from 'node:url'
import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'

// 构建产物直接输出到 Go 的 embed 目录，随二进制一起发布。
export default defineConfig({
  plugins: [vue()],
  resolve: {
    alias: {
      '@': fileURLToPath(new URL('./src', import.meta.url)),
    },
  },
  build: {
    outDir: '../internal/api/webdist',
    // 沙箱环境下 Vite 的目录清空会走 safe-delete 并超时；产物目录由部署脚本自行管理。
    emptyOutDir: false,
    target: 'es2020',
    rollupOptions: {
      output: {
        // 把三方依赖拆成独立 vendor chunk：应用代码变动时，vue/vue-router 这类
        // 稳定的运行时不跟着重新下载，命中缓存、首屏更快。
        manualChunks(id: string) {
          if (id.includes('node_modules')) {
            if (/[\\/]node_modules[\\/](vue|vue-router|@vue|@vueuse|pinia)[\\/]/.test(id)) {
              return 'vendor-vue'
            }
            return 'vendor'
          }
        },
      },
    },
  },
  server: {
    port: 5173,
    proxy: {
      '/api': 'http://127.0.0.1:8787',
      '/v1': 'http://127.0.0.1:8787',
    },
  },
})
