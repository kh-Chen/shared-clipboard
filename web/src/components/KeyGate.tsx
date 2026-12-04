import { useState } from 'preact/hooks'

interface Props {
  busy: boolean
  error: string
  onSubmit: (key: string) => void
}

export function KeyGate({ busy, error, onSubmit }: Props) {
  const [key, setKey] = useState('')
  const [show, setShow] = useState(false)

  const submit = () => {
    if (key === '' || busy) return
    onSubmit(key)
  }

  return (
    <div class="mx-auto flex min-h-screen max-w-md flex-col justify-center px-5 py-10">
      <div class="mb-8 text-center">
        <div class="mx-auto mb-4 flex h-14 w-14 items-center justify-center rounded-2xl bg-slate-900 text-2xl text-sky-300">
          📋
        </div>
        <h1 class="text-2xl font-semibold tracking-tight">共享剪贴板</h1>
        <p class="mt-2 text-sm text-slate-500">输入访问口令后，同一口令的设备共享内容。口令只保存在本页内存中，刷新即清除。</p>
      </div>
      <div class="rounded-2xl border border-slate-200 bg-white p-5 shadow-sm">
        <label class="mb-2 block text-sm font-medium text-slate-700" for="key-input">
          访问口令
        </label>
        <div class="flex gap-2">
          <input
            id="key-input"
            type={show ? 'text' : 'password'}
            value={key}
            autoComplete="off"
            autoCapitalize="off"
            autoCorrect="off"
            spellcheck={false}
            data-lpignore="true"
            data-1p-ignore="true"
            disabled={busy}
            placeholder="请输入口令"
            class="min-w-0 flex-1 rounded-xl border border-slate-300 px-3.5 py-2.5 text-base outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-200 disabled:bg-slate-100"
            onInput={(e) => setKey((e.target as HTMLInputElement).value)}
            onKeyDown={(e) => {
              if (e.key === 'Enter' && !e.isComposing) submit()
            }}
          />
          <button
            type="button"
            class="shrink-0 rounded-xl border border-slate-300 px-3 text-sm text-slate-600 active:bg-slate-100"
            onClick={() => setShow(!show)}
          >
            {show ? '隐藏' : '显示'}
          </button>
        </div>
        {error && (
          <p class="mt-3 rounded-lg bg-red-50 px-3 py-2 text-sm text-red-700" role="alert">
            {error}
          </p>
        )}
        <button
          type="button"
          disabled={key === '' || busy}
          class="mt-4 w-full rounded-xl bg-slate-900 px-4 py-3 text-base font-medium text-white transition active:scale-[0.99] disabled:cursor-not-allowed disabled:bg-slate-300"
          onClick={submit}
        >
          {busy ? '验证中…' : '进入'}
        </button>
      </div>
      <p class="mt-6 text-center text-xs text-slate-400">内容在服务端以明文保存，请勿长期存放高度敏感信息。</p>
    </div>
  )
}
