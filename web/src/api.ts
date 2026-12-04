import { encodeKey } from './util'

const BASE = import.meta.env.BASE_URL.replace(/\/$/, '')
const API = `${BASE}/api/v1`

export type Kind = 'text' | 'image' | 'file'

export interface Item {
  id: number
  kind: Kind
  text_content?: string
  filename?: string
  mime_type: string
  size_bytes: number
  has_thumb: boolean
  image_width?: number
  image_height?: number
  device_label: string
  created_at: number
}

export interface SpaceStat {
  item_count: number
  used_bytes: number
  revision: number
}

export interface ListResult extends SpaceStat {
  items: Item[]
  has_more: boolean
}

export interface SpaceInfo extends SpaceStat {
  limits: { text_max_bytes: number; file_max_bytes: number; max_items: number; max_space_bytes: number }
}

export class ApiError extends Error {
  constructor(
    public status: number,
    public code: string,
    message: string,
    public retryAfter?: number,
  ) {
    super(message)
  }
}

// key 只存在于这个模块变量中，不写入任何浏览器存储。
let currentKey: string | null = null

export function setKey(key: string | null) {
  currentKey = key
}

function headers(extra?: Record<string, string>): Record<string, string> {
  if (currentKey === null) throw new ApiError(401, 'INVALID_KEY', '未输入访问口令')
  return { 'X-Clipboard-Key': encodeKey(currentKey), ...extra }
}

async function toError(resp: Response): Promise<ApiError> {
  let code = 'HTTP_' + resp.status
  let msg = `请求失败（HTTP ${resp.status}）`
  try {
    const body = await resp.json()
    if (body?.error) {
      code = body.error.code
      msg = body.error.message
    }
  } catch {
    /* 非 JSON 响应（如反代返回的 413 页面） */
    if (resp.status === 413) {
      code = 'FILE_TOO_LARGE'
      msg = '内容超过服务器允许的大小'
    }
  }
  const ra = Number(resp.headers.get('Retry-After'))
  return new ApiError(resp.status, code, msg, Number.isFinite(ra) && ra > 0 ? ra : undefined)
}

async function request(path: string, init: RequestInit = {}): Promise<Response> {
  let resp: Response
  try {
    resp = await fetch(API + path, { ...init, cache: 'no-store', credentials: 'omit', referrerPolicy: 'no-referrer' })
  } catch {
    throw new ApiError(0, 'NETWORK', '网络异常，无法连接服务器')
  }
  if (!resp.ok) throw await toError(resp)
  return resp
}

export async function getSpace(): Promise<SpaceInfo> {
  return (await request('/space', { headers: headers() })).json()
}

export interface ListParams {
  limit?: number
  beforeId?: number
  sinceId?: number
  q?: string
}

export async function listItems(p: ListParams = {}): Promise<ListResult> {
  const qs = new URLSearchParams()
  if (p.limit) qs.set('limit', String(p.limit))
  if (p.beforeId) qs.set('before_id', String(p.beforeId))
  if (p.sinceId) qs.set('since_id', String(p.sinceId))
  if (p.q) qs.set('q', p.q)
  const s = qs.toString()
  return (await request('/items' + (s ? `?${s}` : ''), { headers: headers() })).json()
}

export async function postText(text: string): Promise<{ item: Item; space: SpaceStat }> {
  return (
    await request('/items/text', {
      method: 'POST',
      headers: headers({ 'Content-Type': 'application/json' }),
      body: JSON.stringify({ text }),
    })
  ).json()
}

export function uploadFile(
  file: File,
  onProgress: (loaded: number, total: number) => void,
  signal?: AbortSignal,
): Promise<{ item: Item; space: SpaceStat }> {
  return new Promise((resolve, reject) => {
    const xhr = new XMLHttpRequest()
    xhr.open('POST', `${API}/items/file`)
    try {
      const h = headers()
      for (const k in h) xhr.setRequestHeader(k, h[k])
    } catch (e) {
      reject(e)
      return
    }
    xhr.upload.onprogress = (e) => {
      if (e.lengthComputable) onProgress(e.loaded, e.total)
    }
    xhr.onload = () => {
      let body: any = null
      try {
        body = JSON.parse(xhr.responseText)
      } catch {
        /* ignore */
      }
      if (xhr.status >= 200 && xhr.status < 300 && body) return resolve(body)
      if (body?.error) {
        const ra = Number(xhr.getResponseHeader('Retry-After'))
        return reject(new ApiError(xhr.status, body.error.code, body.error.message, ra > 0 ? ra : undefined))
      }
      if (xhr.status === 413) return reject(new ApiError(413, 'FILE_TOO_LARGE', '文件超过服务器允许的大小'))
      reject(new ApiError(xhr.status, 'HTTP_' + xhr.status, `上传失败（HTTP ${xhr.status}）`))
    }
    xhr.onerror = () => reject(new ApiError(0, 'NETWORK', '网络异常，上传中断'))
    xhr.onabort = () => reject(new ApiError(0, 'ABORTED', '已取消上传'))
    signal?.addEventListener('abort', () => xhr.abort())
    const fd = new FormData()
    fd.append('file', file, file.name)
    xhr.send(fd)
  })
}

export async function deleteItem(id: number): Promise<SpaceStat> {
  return (await (await request(`/items/${id}`, { method: 'DELETE', headers: headers() })).json()).space
}

export async function clearAll(): Promise<SpaceStat> {
  return (
    await (await request('/items', { method: 'DELETE', headers: headers({ 'X-Clipboard-Confirm': 'true' }) })).json()
  ).space
}

export async function fetchBlob(id: number, kind: 'thumb' | 'blob', download = false): Promise<Blob> {
  const resp = await request(`/items/${id}/${kind}${download ? '?download=1' : ''}`, { headers: headers() })
  return resp.blob()
}

const thumbCache = new Map<number, string>()
const thumbInflight = new Map<number, Promise<string>>()

/** 缩略图经带头的 fetch 取回并转为 ObjectURL，避免 key 出现在 URL 中。 */
export function getThumbURL(id: number): Promise<string> {
  const hit = thumbCache.get(id)
  if (hit) return Promise.resolve(hit)
  let p = thumbInflight.get(id)
  if (!p) {
    p = fetchBlob(id, 'thumb')
      .then((b) => {
        const u = URL.createObjectURL(b)
        thumbCache.set(id, u)
        return u
      })
      .finally(() => thumbInflight.delete(id))
    thumbInflight.set(id, p)
  }
  return p
}

export function pruneThumbs(keep: Set<number>) {
  for (const [id, u] of thumbCache) {
    if (!keep.has(id)) {
      URL.revokeObjectURL(u)
      thumbCache.delete(id)
    }
  }
}

export function clearThumbs() {
  for (const u of thumbCache.values()) URL.revokeObjectURL(u)
  thumbCache.clear()
}

export function saveBlob(blob: Blob, filename: string) {
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = filename
  a.rel = 'noopener'
  a.style.display = 'none'
  document.body.appendChild(a)
  a.click()
  a.remove()
  setTimeout(() => URL.revokeObjectURL(url), 30_000)
}
