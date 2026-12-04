import { useEffect, useState } from 'preact/hooks'
import * as api from '../api'
import type { Item } from '../api'
import { formatBytes } from '../util'

interface Props {
  item: Item
  onClose: () => void
  onError: (e: unknown) => void
}

export function Lightbox({ item, onClose, onError }: Props) {
  const [url, setUrl] = useState<string | null>(null)

  useEffect(() => {
    let revoked = false
    let created: string | null = null
    api
      .fetchBlob(item.id, 'blob')
      .then((b) => {
        if (revoked) return
        created = URL.createObjectURL(b)
        setUrl(created)
      })
      .catch((e) => {
        onError(e)
        onClose()
      })
    const onKey = (e: KeyboardEvent) => e.key === 'Escape' && onClose()
    window.addEventListener('keydown', onKey)
    return () => {
      revoked = true
      if (created) URL.revokeObjectURL(created)
      window.removeEventListener('keydown', onKey)
    }
  }, [item.id])

  const download = async () => {
    try {
      api.saveBlob(await api.fetchBlob(item.id, 'blob', true), item.filename || `image-${item.id}`)
    } catch (e) {
      onError(e)
    }
  }

  return (
    <div class="fixed inset-0 z-50 flex flex-col bg-black/90" onClick={onClose}>
      <div class="flex items-center justify-between gap-3 px-4 py-3 text-white" onClick={(e) => e.stopPropagation()}>
        <div class="min-w-0">
          <div class="truncate text-sm font-medium">{item.filename}</div>
          <div class="text-xs text-slate-300">{formatBytes(item.size_bytes)}</div>
        </div>
        <div class="flex shrink-0 gap-2">
          <button class="rounded-lg bg-white/15 px-3 py-1.5 text-sm" onClick={download}>
            下载
          </button>
          <button class="rounded-lg bg-white/15 px-3 py-1.5 text-sm" onClick={onClose}>
            关闭
          </button>
        </div>
      </div>
      <div class="flex min-h-0 flex-1 items-center justify-center p-2">
        {url ? (
          <img src={url} alt={item.filename} class="max-h-full max-w-full object-contain" onClick={(e) => e.stopPropagation()} />
        ) : (
          <span class="text-sm text-slate-300">加载原图中…</span>
        )}
      </div>
    </div>
  )
}
