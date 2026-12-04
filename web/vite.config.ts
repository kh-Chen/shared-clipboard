import { defineConfig } from 'vite'
import preact from '@preact/preset-vite'
import tailwindcss from '@tailwindcss/vite'
import { writeFileSync } from 'node:fs'
import { resolve } from 'node:path'

const outDir = resolve(__dirname, '../internal/webui/dist')

// 子路径由构建参数 BASE_PATH 决定（默认 /clip），"/" 表示根路径；需与 Go 的 server.Prefix 一致。
const trimmed = (process.env.BASE_PATH ?? '/clip').trim().replace(/^\/+|\/+$/g, '')
const basePath = trimmed === '' ? '/' : `/${trimmed}/`
const apiPath = `${basePath}api`.replace(/\/{2,}/g, '/')

export default defineConfig({
  base: basePath,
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
    proxy: { [apiPath]: 'http://127.0.0.1:8080' },
  },
  test: { environment: 'node' },
})
