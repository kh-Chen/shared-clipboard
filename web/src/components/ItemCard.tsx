import { useEffect, useState } from 'preact/hooks'
import * as api from '../api'
import type { Item } from '../api'
import { formatBytes, formatFull, formatTime } from '../util'

interface Props {
  item: Item
  now: number
  onDelete: (item: Item) => void
  onOpenImage: (item: Item) => void
  onError: (e: unknown) => void
  onNotice: (msg: string) => void
}

async function copyText(text: string): Promise<boolean> {
  try {
    await navigator.clipboard.writeText(text)
    return true
  } catch {
    const ta = document.createElement('textarea')
    ta.value = text
    ta.setAttribute('readonly', '')
    ta.style.position = 'fixed'
    ta.style.opacity = '0'
    document.body.appendChild(ta)
    ta.select()
    let ok = false
    try {
      ok = document.execCommand('copy')
    } catch {
      ok = false
    }
    ta.remove()
    return ok
  }
}

function Thumb({ item, onClick }: { item: Item; onClick: () => void }) {
  const [url, setUrl] = useState<string | null>(null)
  const [failed, setFailed] = useState(false)
  useEffect(() => {
    let alive = true
    if (!item.has_thumb) return
    api
      .getThumbURL(item.id)
      .then((u) => alive && setUrl(u))
      .catch(() => alive && setFailed(true))
    return () => {
      alive = false
    }
  }, [item.id, item.has_thumb])

  const ratio =
    item.image_width && item.image_height ? { aspectRatio: `${item.image_width} / ${item.image_height}` } : undefined
  return (
    <button
      type="button"
      onClick={onClick}
      class="block max-w-full overflow-hidden rounded-xl border border-slate-200 bg-slate-100"
      style={{ maxWidth: 320, ...ratio }}
      aria-label={`查看原图 ${item.filename ?? ''}`}
    >
      {url ? (
        <img src={url} alt={item.filename} class="block h-auto max-h-72 w-full object-contain" />
      ) : (
        <div class="flex h-28 w-48 items-center justify-center text-xs text-slate-400">{failed ? '缩略图加载失败' : '加载中…'}</div>
      )}
    </button>
  )
}

const kindLabel: Record<string, string> = { text: '文本', image: '图片', file: '文件' }
const kindColor: Record<string, string> = {
  text: 'bg-emerald-100 text-emerald-700',
  image: 'bg-violet-100 text-violet-700',
  file: 'bg-amber-100 text-amber-700',
}

export function ItemCard({ item, now, onDelete, onOpenImage, onError, onNotice }: Props) {
  const [expanded, setExpanded] = useState(false)
  const [busy, setBusy] = useState(false)
  const text = item.text_content ?? ''
  const long = text.length > 280 || text.split('\n').length > 6

  const download = async () => {
    setBusy(true)
    try {
      api.saveBlob(await api.fetchBlob(item.id, 'blob', true), item.filename || `file-${item.id}`)
    } catch (e) {
      onError(e)
    } finally {
      setBusy(false)
    }
  }

  const copy = async () => onNotice((await copyText(text)) ? '已复制到剪贴板' : '复制失败，请手动选中文本复制')

  const btn = 'rounded-lg border border-slate-200 px-3 py-1.5 text-sm text-slate-700 active:bg-slate-100 disabled:opacity-50'

  return (
    <article class="rounded-2xl border border-slate-200 bg-white p-4 shadow-sm" data-testid="item">
      <header class="mb-2 flex flex-wrap items-center gap-x-2 gap-y-1 text-xs text-slate-500">
        <span class={`rounded-md px-1.5 py-0.5 font-medium ${kindColor[item.kind]}`}>{kindLabel[item.kind]}</span>
        <span>{item.device_label}</span>
        <span aria-hidden="true">·</span>
        <time title={formatFull(item.created_at)}>{formatTime(item.created_at, now)}</time>
        <span aria-hidden="true">·</span>
        <span>{formatBytes(item.size_bytes)}</span>
      </header>

      {item.kind === 'text' && (
        <div>
          <p class={`whitespace-pre-wrap break-words text-[15px] leading-relaxed ${long && !expanded ? 'line-clamp-6' : ''}`}>{text}</p>
          {long && (
            <button class="mt-1 text-sm text-sky-600" onClick={() => setExpanded(!expanded)}>
              {expanded ? '收起' : '展开全文'}
            </button>
          )}
        </div>
      )}

      {item.kind === 'image' && <Thumb item={item} onClick={() => onOpenImage(item)} />}

      {(item.kind === 'image' || item.kind === 'file') && (
        <div class={`${item.kind === 'file' ? '' : 'mt-2 '}min-w-0`}>
          <div class="truncate text-sm font-medium" title={item.filename}>
            {item.kind === 'file' ? '📄 ' : ''}
            {item.filename}
          </div>
          <div class="text-xs text-slate-500">{item.mime_type}</div>
        </div>
      )}

      <footer class="mt-3 flex flex-wrap gap-2">
        {item.kind === 'text' && (
          <button class={btn} onClick={copy}>
            复制
          </button>
        )}
        {item.kind === 'image' && (
          <button class={btn} onClick={() => onOpenImage(item)}>
            查看原图
          </button>
        )}
        {item.kind !== 'text' && (
          <button class={btn} disabled={busy} onClick={download}>
            {busy ? '下载中…' : '下载'}
          </button>
        )}
        <button class={`${btn} ml-auto text-red-600`} onClick={() => onDelete(item)}>
          删除
        </button>
      </footer>
    </article>
  )
}
