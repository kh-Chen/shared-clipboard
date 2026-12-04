import { useEffect } from 'preact/hooks'

interface Props {
  title: string
  message: string
  confirmText: string
  onConfirm: () => void
  onCancel: () => void
}

export function ConfirmDialog({ title, message, confirmText, onConfirm, onCancel }: Props) {
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => e.key === 'Escape' && onCancel()
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [onCancel])

  return (
    <div class="fixed inset-0 z-40 flex items-end justify-center bg-slate-900/50 p-4 sm:items-center" onClick={onCancel}>
      <div
        role="dialog"
        aria-modal="true"
        class="w-full max-w-sm rounded-2xl bg-white p-5 shadow-xl"
        onClick={(e) => e.stopPropagation()}
      >
        <h2 class="text-lg font-semibold">{title}</h2>
        <p class="mt-2 text-sm text-slate-600">{message}</p>
        <div class="mt-5 flex justify-end gap-2">
          <button class="rounded-xl border border-slate-300 px-4 py-2 text-sm" onClick={onCancel}>
            取消
          </button>
          <button class="rounded-xl bg-red-600 px-4 py-2 text-sm font-medium text-white" onClick={onConfirm}>
            {confirmText}
          </button>
        </div>
      </div>
    </div>
  )
}
