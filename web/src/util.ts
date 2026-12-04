export const TEXT_MAX_BYTES = 10 * 1024
export const FILE_MAX_BYTES = 5 * 1024 * 1024

const encoder = new TextEncoder()

export function utf8Length(s: string): number {
  return encoder.encode(s).length
}

/** 将任意字符串按 UTF-8 编码后做无填充 Base64URL，用于 X-Clipboard-Key 请求头。 */
export function encodeKey(key: string): string {
  const bytes = encoder.encode(key)
  let bin = ''
  for (let i = 0; i < bytes.length; i++) bin += String.fromCharCode(bytes[i])
  return btoa(bin).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')
}

export function formatBytes(n: number): string {
  if (n < 1024) return `${n} B`
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(n < 10 * 1024 ? 1 : 0)} KB`
  return `${(n / 1024 / 1024).toFixed(n < 10 * 1024 * 1024 ? 1 : 0)} MB`
}

export function formatTime(ms: number, now = Date.now()): string {
  const diff = Math.max(0, now - ms)
  const s = Math.floor(diff / 1000)
  if (s < 10) return '刚刚'
  if (s < 60) return `${s} 秒前`
  const m = Math.floor(s / 60)
  if (m < 60) return `${m} 分钟前`
  const h = Math.floor(m / 60)
  if (h < 24) return `${h} 小时前`
  const d = new Date(ms)
  const pad = (v: number) => String(v).padStart(2, '0')
  return `${d.getMonth() + 1}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`
}

export function formatFull(ms: number): string {
  return new Date(ms).toLocaleString('zh-CN', { hour12: false })
}

export function fileTooLargeMessage(name: string, size: number): string | null {
  if (size > FILE_MAX_BYTES) return `「${name}」为 ${formatBytes(size)}，超过 5 MB 上限`
  if (size === 0) return `「${name}」是空文件`
  return null
}
