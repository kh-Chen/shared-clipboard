import { useCallback, useEffect, useRef, useState } from 'preact/hooks'
import * as api from './api'
import { ApiError } from './api'
import type { Item, SpaceInfo } from './api'
import { Composer } from './components/Composer'
import { ConfirmDialog } from './components/ConfirmDialog'
import { ItemCard } from './components/ItemCard'
import { KeyGate } from './components/KeyGate'
import { Lightbox } from './components/Lightbox'
import { useSpace } from './useSpace'
import { formatBytes } from './util'

interface Toast {
  text: string
  kind: 'ok' | 'err'
}

const defaultLimits: SpaceInfo['limits'] = {
  text_max_bytes: 10 * 1024,
  file_max_bytes: 5 * 1024 * 1024,
  max_items: 100,
  max_space_bytes: 200 * 1024 * 1024,
}

function describe(e: unknown): string {
  if (e instanceof ApiError) {
    if (e.status === 429 && e.retryAfter) return `${e.message}（约 ${e.retryAfter} 秒后重试）`
    return e.message
  }
  return e instanceof Error ? e.message : '发生未知错误'
}

export function App() {
  const [active, setActive] = useState(false)
  const [entering, setEntering] = useState(false)
  const [gateError, setGateError] = useState('')
  const [limits, setLimits] = useState(defaultLimits)
  const [toast, setToast] = useState<Toast | null>(null)
  const [confirmClear, setConfirmClear] = useState(false)
  const [lightbox, setLightbox] = useState<Item | null>(null)
  const [now, setNow] = useState(Date.now())
  const [queryInput, setQueryInput] = useState('')
  const toastTimer = useRef<ReturnType<typeof setTimeout>>()
  const appliedQuery = useRef('')

  const notify = useCallback((text: string, kind: Toast['kind'] = 'ok') => {
    setToast({ text, kind })
    clearTimeout(toastTimer.current)
    toastTimer.current = setTimeout(() => setToast(null), 4000)
  }, [])

  const space = useSpace(active, (e) => handleError(e))

  const logout = useCallback(
    (msg = '') => {
      api.setKey(null)
      setActive(false)
      setLightbox(null)
      setConfirmClear(false)
      setQueryInput('')
      appliedQuery.current = ''
      setToast(null)
      space.reset()
      setGateError(msg)
    },
    [space.reset],
  )

  function handleError(e: unknown) {
    if (e instanceof ApiError) {
      if (e.status === 401) return logout('访问口令无效或已不在白名单，请重新输入')
      if (e.code === 'ABORTED') return notify('已取消上传', 'err')
    }
    notify(describe(e), 'err')
  }

  const enter = async (key: string) => {
    setEntering(true)
    setGateError('')
    api.setKey(key)
    try {
      const [info, list] = await Promise.all([api.getSpace(), api.listItems({ limit: 30 })])
      setLimits(info.limits)
      space.seed(list)
      setActive(true)
    } catch (e) {
      api.setKey(null)
      if (e instanceof ApiError && e.status === 401) setGateError('访问口令无效或未授权')
      else setGateError(describe(e))
    } finally {
      setEntering(false)
    }
  }

  useEffect(() => {
    if (!active) return
    const t = setInterval(() => setNow(Date.now()), 30_000)
    return () => clearInterval(t)
  }, [active])

  useEffect(() => {
    if (!active || queryInput.trim() === appliedQuery.current) return
    const t = setTimeout(() => {
      appliedQuery.current = queryInput.trim()
      void space.search(appliedQuery.current)
    }, 300)
    return () => clearTimeout(t)
  }, [queryInput, active])

  const remove = async (item: Item) => {
    try {
      await api.deleteItem(item.id)
      notify('已删除')
    } catch (e) {
      if (e instanceof ApiError && e.status === 404) notify('该条目已不存在')
      else return handleError(e)
    }
    void space.refresh()
  }

  const clear = async () => {
    setConfirmClear(false)
    try {
      await api.clearAll()
      notify('已清空全部历史')
      void space.refresh()
    } catch (e) {
      handleError(e)
    }
  }

  if (!active) return <KeyGate busy={entering} error={gateError} onSubmit={enter} />

  const { stat } = space
  const pct = Math.min(100, Math.round((stat.used_bytes / limits.max_space_bytes) * 100))

  return (
    <div class="mx-auto max-w-3xl px-4 pb-16">
      <header class="sticky top-0 z-30 -mx-4 mb-4 border-b border-slate-200 bg-slate-50/90 px-4 py-3 backdrop-blur">
        <div class="flex items-center gap-2">
          <h1 class="text-lg font-semibold tracking-tight">共享剪贴板</h1>
          <div class="ml-auto flex gap-2">
            <button
              class="rounded-lg border border-slate-300 bg-white px-3 py-1.5 text-sm active:bg-slate-100 disabled:opacity-60"
              disabled={space.syncing}
              onClick={() => void space.refresh()}
            >
              <span class={space.syncing ? 'inline-block animate-spin' : 'inline-block'}>↻</span> 刷新
            </button>
            <button class="rounded-lg border border-slate-300 bg-white px-3 py-1.5 text-sm active:bg-slate-100" onClick={() => logout()}>
              更换口令 / 退出
            </button>
          </div>
        </div>
        <div class="mt-2 flex items-center gap-3 text-xs text-slate-500" data-testid="quota">
          <span>
            {stat.item_count}/{limits.max_items} 条
          </span>
          <span>
            {formatBytes(stat.used_bytes)} / {formatBytes(limits.max_space_bytes)}
          </span>
          <div class="h-1.5 flex-1 overflow-hidden rounded-full bg-slate-200">
            <div class={`h-full ${pct > 85 ? 'bg-amber-500' : 'bg-sky-500'}`} style={{ width: `${pct}%` }} />
          </div>
        </div>
      </header>

      <Composer onPublished={() => void space.refresh()} onError={handleError} onNotice={(m) => notify(m)} />

      <div class="mb-3 mt-6 flex items-center gap-2">
        <h2 class="text-sm font-medium text-slate-700">历史</h2>
        <input
          type="search"
          value={queryInput}
          placeholder="搜索文本或文件名"
          autoComplete="off"
          class="ml-auto w-48 rounded-lg border border-slate-300 bg-white px-3 py-1.5 text-sm outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-200"
          onInput={(e) => setQueryInput((e.target as HTMLInputElement).value)}
        />
        <button
          class="rounded-lg border border-red-200 bg-white px-3 py-1.5 text-sm text-red-600 disabled:opacity-40"
          disabled={stat.item_count === 0}
          onClick={() => setConfirmClear(true)}
        >
          清空
        </button>
      </div>

      <div class="space-y-3" data-testid="list">
        {space.items.map((it) => (
          <ItemCard key={it.id} item={it} now={now} onDelete={remove} onOpenImage={setLightbox} onError={handleError} onNotice={(m) => notify(m)} />
        ))}
        {space.items.length === 0 && (
          <p class="rounded-2xl border border-dashed border-slate-300 py-12 text-center text-sm text-slate-400">
            {appliedQuery.current ? '没有匹配的内容' : '还没有内容，发布第一条吧'}
          </p>
        )}
        {space.hasMore && (
          <button
            class="w-full rounded-xl border border-slate-300 bg-white py-2.5 text-sm text-slate-600 disabled:opacity-60"
            disabled={space.syncing}
            onClick={() => void space.loadMore()}
          >
            加载更多
          </button>
        )}
      </div>

      {confirmClear && (
        <ConfirmDialog
          title="清空全部历史？"
          message={`将永久删除当前空间的 ${stat.item_count} 条内容及其文件，所有使用同一口令的设备都会看到清空结果，且无法恢复。`}
          confirmText="确认清空"
          onConfirm={clear}
          onCancel={() => setConfirmClear(false)}
        />
      )}
      {lightbox && <Lightbox item={lightbox} onClose={() => setLightbox(null)} onError={handleError} />}

      {toast && (
        <div class="pointer-events-none fixed inset-x-0 bottom-5 z-[60] flex justify-center px-4" role="status">
          <div class={`pointer-events-auto max-w-md rounded-xl px-4 py-2.5 text-sm text-white shadow-lg ${toast.kind === 'ok' ? 'bg-slate-900' : 'bg-red-600'}`}>
            {toast.text}
          </div>
        </div>
      )}
    </div>
  )
}
