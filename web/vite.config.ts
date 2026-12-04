import { defineConfig } from 'vite'
import preact from '@preact/preset-vite'
import tailwindcss from '@tailwindcss/vite'
import { writeFileSync } from 'node:fs'
import { resolve } from 'node:path'

const outDir = resolve(__dirname, '../internal/webui/dist')

export default defineConfig({
  base: '/clip/',
  plugins: [
    preact(),
    tailwindcss(),
    {
      // go:embed 需要目录非空；构建会清空 outDir，这里补回占位文件以保持 git 状态干净。
      name: 'keep-embed-placeholder',
      closeBundle() {
        writeFileSync(resolve(outDir, '.gitkeep'), '')
      },
    },
  ],
  build: { outDir, emptyOutDir: true, target: 'es2020' },
  server: {
    proxy: { '/clip/api': 'http://127.0.0.1:8080' },
  },
  test: { environment: 'node' },
})
