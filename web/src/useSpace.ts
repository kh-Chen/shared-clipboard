import { useCallback, useEffect, useRef, useState } from 'preact/hooks'
import * as api from './api'
import type { Item, SpaceStat } from './api'

const POLL_MS = 15_000
const RESUME_MIN_GAP_MS = 5_000
const PAGE = 30

export interface SpaceState {
  items: Item[]
  stat: SpaceStat
  hasMore: boolean
  syncing: boolean
}

const emptyStat: SpaceStat = { item_count: 0, used_bytes: 0, revision: 0 }

/**
 * 打开拉取 + 手动刷新 + 页面可见时 15s 轮询。
 * 页面隐藏时停止定时器；上一次请求未返回时跳过本次触发。
 */
export function useSpace(active: boolean, onError: (e: unknown) => void) {
  const [items, setItems] = useState<Item[]>([])
  const [stat, setStat] = useState<SpaceStat>(emptyStat)
  const [hasMore, setHasMore] = useState(false)
  const [syncing, setSyncing] = useState(false)

  const hasMoreRef = useRef(hasMore)
  hasMoreRef.current = hasMore
  const query = useRef('')
  const inflight = useRef(false)
  const lastSync = useRef(0)
  const state = useRef({ items, stat })
  state.current = { items, stat }
  const onErrorRef = useRef(onError)
  onErrorRef.current = onError

  const apply = useCallback((next: Item[], st: SpaceStat, more: boolean) => {
    setItems(next)
    setStat(st)
    setHasMore(more)
    api.pruneThumbs(new Set(next.map((i) => i.id)))
  }, [])

  const run = useCallback(async (fn: () => Promise<void>, showSpinner: boolean): Promise<boolean> => {
    if (inflight.current) return false
    inflight.current = true
    if (showSpinner) setSyncing(true)
    try {
      await fn()
      lastSync.current = Date.now()
      return true
    } catch (e) {
      onErrorRef.current(e)
      return false
    } finally {
      inflight.current = false
      setSyncing(false)
    }
  }, [])

  const fullLoad = useCallback(async () => {
    const r = await api.listItems({ limit: PAGE, q: query.current || undefined })
    apply(r.items, r, r.has_more)
  }, [apply])

  const refresh = useCallback(() => run(fullLoad, true), [run, fullLoad])

  const poll = useCallback(
    () =>
      run(async () => {
        const { items: cur, stat: curStat } = state.current
        if (query.current || cur.length === 0) return fullLoad()
        const r = await api.listItems({ sinceId: cur[0].id, limit: 100 })
        if (r.revision === curStat.revision) return
        const expected = curStat.item_count + r.items.length
        if (!r.has_more && r.items.length > 0 && r.item_count === expected) {
          apply([...r.items, ...cur], r, hasMoreRef.current)
          return
        }
        return fullLoad()
      }, false),
    [run, fullLoad, apply],
  )

  const loadMore = useCallback(
    () =>
      run(async () => {
        const cur = state.current.items
        if (cur.length === 0) return
        const r = await api.listItems({ limit: PAGE, beforeId: cur[cur.length - 1].id, q: query.current || undefined })
        const seen = new Set(cur.map((i) => i.id))
        apply([...cur, ...r.items.filter((i) => !seen.has(i.id))], r, r.has_more)
      }, true),
    [run, apply],
  )

  const search = useCallback(
    (q: string) => {
      query.current = q
      return refresh()
    },
    [refresh],
  )

  const reset = useCallback(() => {
    query.current = ''
    setItems([])
    setStat(emptyStat)
    setHasMore(false)
    api.clearThumbs()
  }, [])

  const seed = useCallback(
    (r: api.ListResult) => {
      query.current = ''
      lastSync.current = Date.now()
      apply(r.items, r, r.has_more)
    },
    [apply],
  )

  useEffect(() => {
    if (!active) return
    let timer: ReturnType<typeof setInterval> | undefined
    const stop = () => {
      if (timer) clearInterval(timer)
      timer = undefined
    }
    const start = () => {
      stop()
      timer = setInterval(() => void poll(), POLL_MS)
    }
    const onVis = () => {
      if (document.visibilityState === 'visible') {
        if (Date.now() - lastSync.current > RESUME_MIN_GAP_MS) void poll()
        start()
      } else {
        stop()
      }
    }
    if (document.visibilityState === 'visible') start()
    document.addEventListener('visibilitychange', onVis)
    return () => {
      stop()
      document.removeEventListener('visibilitychange', onVis)
    }
  }, [active, poll])

  return { items, stat, hasMore, syncing, refresh, loadMore, search, reset, seed }
}
