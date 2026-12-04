import { describe, expect, it } from 'vitest'
import { encodeKey, fileTooLargeMessage, formatBytes, formatTime, utf8Length } from './util'

describe('encodeKey', () => {
  it('ASCII 与服务端 base64url 一致', () => {
    expect(encodeKey('k1')).toBe('azE')
    expect(encodeKey('a')).toBe('YQ')
  })
  it('支持中文、emoji 与特殊字符（无填充、URL 安全）', () => {
    const k = '中文 key 🔑 ??>>'
    const enc = encodeKey(k)
    expect(enc).toMatch(/^[A-Za-z0-9_-]+$/)
    const pad = '='.repeat((4 - (enc.length % 4)) % 4)
    const bin = atob(enc.replace(/-/g, '+').replace(/_/g, '/') + pad)
    const bytes = Uint8Array.from(bin, (c) => c.charCodeAt(0))
    expect(new TextDecoder().decode(bytes)).toBe(k)
  })
})

describe('utf8Length', () => {
  it('按 UTF-8 字节计数', () => {
    expect(utf8Length('abc')).toBe(3)
    expect(utf8Length('中')).toBe(3)
    expect(utf8Length('🔑')).toBe(4)
  })
})

describe('format', () => {
  it('formatBytes', () => {
    expect(formatBytes(512)).toBe('512 B')
    expect(formatBytes(2048)).toBe('2.0 KB')
    expect(formatBytes(5 * 1024 * 1024)).toBe('5.0 MB')
  })
  it('formatTime', () => {
    const now = 1_700_000_000_000
    expect(formatTime(now - 3000, now)).toBe('刚刚')
    expect(formatTime(now - 30_000, now)).toBe('30 秒前')
    expect(formatTime(now - 5 * 60_000, now)).toBe('5 分钟前')
    expect(formatTime(now - 3 * 3600_000, now)).toBe('3 小时前')
  })
  it('fileTooLargeMessage', () => {
    expect(fileTooLargeMessage('a', 5 * 1024 * 1024)).toBeNull()
    expect(fileTooLargeMessage('a', 5 * 1024 * 1024 + 1)).toContain('5 MB')
    expect(fileTooLargeMessage('a', 0)).toContain('空文件')
  })
})
