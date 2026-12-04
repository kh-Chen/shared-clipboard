import { useRef, useState } from 'preact/hooks'
import * as api from '../api'
import { FILE_MAX_BYTES, TEXT_MAX_BYTES, fileTooLargeMessage, formatBytes, utf8Length } from '../util'

interface Props {
  onPublished: () => void
  onError: (e: unknown) => void
  onNotice: (msg: string) => void
}

export function Composer({ onPublished, onError, onNotice }: Props) {
  const [text, setText] = useState('')
  const [files, setFiles] = useState<File[]>([])
  const [sendingText, setSendingText] = useState(false)
  const [upload, setUpload] = useState<{ name: string; loaded: number; total: number; idx: number; count: number } | null>(null)
  const [dragging, setDragging] = useState(false)
  const abort = useRef<AbortController | null>(null)
  const fileInput = useRef<HTMLInputElement>(null)

  const bytes = utf8Length(text)
  const over = bytes > TEXT_MAX_BYTES
  const canSendText = text.trim() !== '' && !over && !sendingText

  const addFiles = (list: FileList | File[]) => {
    const accepted: File[] = []
    for (const f of Array.from(list)) {
      const msg = fileTooLargeMessage(f.name, f.size)
      if (msg) onNotice(msg)
      else accepted.push(f)
    }
    if (accepted.length) setFiles((cur) => [...cur, ...accepted])
  }

  const sendText = async () => {
    if (!canSendText) return
    setSendingText(true)
    try {
      await api.postText(text)
      setText('')
      onNotice('文本已发布')
      onPublished()
    } catch (e) {
      onError(e)
    } finally {
      setSendingText(false)
    }
  }

  const sendFiles = async () => {
    if (!files.length || upload) return
    const queue = [...files]
    const ctl = new AbortController()
    abort.current = ctl
    let done = 0
    try {
      for (let i = 0; i < queue.length; i++) {
        const f = queue[i]
        setUpload({ name: f.name, loaded: 0, total: f.size, idx: i + 1, count: queue.length })
        await api.uploadFile(f, (loaded, total) => setUpload({ name: f.name, loaded, total, idx: i + 1, count: queue.length }), ctl.signal)
        done++
        setFiles((cur) => cur.filter((x) => x !== f))
      }
      onNotice(done > 1 ? `已发布 ${done} 个文件` : '文件已发布')
    } catch (e) {
      onError(e)
    } finally {
      abort.current = null
      setUpload(null)
      if (done > 0) onPublished()
    }
  }

  return (
    <section
      class={`rounded-2xl border bg-white p-4 shadow-sm transition ${dragging ? 'border-sky-500 ring-2 ring-sky-200' : 'border-slate-200'}`}
      onDragOver={(e) => {
        e.preventDefault()
        setDragging(true)
      }}
      onDragLeave={() => setDragging(false)}
      onDrop={(e) => {
        e.preventDefault()
        setDragging(false)
        if (e.dataTransfer?.files?.length) addFiles(e.dataTransfer.files)
      }}
    >
      <textarea
        value={text}
        placeholder="输入要共享的文本；也可以把文件拖到这里，或在此处粘贴图片"
        rows={4}
        spellcheck={false}
        class="w-full resize-y rounded-xl border border-slate-300 px-3.5 py-2.5 text-[15px] outline-none focus:border-sky-500 focus:ring-2 focus:ring-sky-200"
        onInput={(e) => setText((e.target as HTMLTextAreaElement).value)}
        onKeyDown={(e) => {
          if (e.key === 'Enter' && (e.ctrlKey || e.metaKey) && !e.isComposing) {
            e.preventDefault()
            void sendText()
          }
        }}
        onPaste={(e) => {
          const fl = e.clipboardData?.files
          if (fl && fl.length > 0) {
            e.preventDefault()
            addFiles(fl)
          }
        }}
      />
      <div class="mt-2 flex flex-wrap items-center gap-2">
        <span class={`text-xs ${over ? 'font-medium text-red-600' : 'text-slate-500'}`} data-testid="byte-count">
          {formatBytes(bytes)} / {formatBytes(TEXT_MAX_BYTES)}
          {over && '，超出上限，请改以文件发布'}
        </span>
        <div class="ml-auto flex gap-2">
          <input
            ref={fileInput}
            type="file"
            multiple
            class="hidden"
            data-testid="file-input"
            onChange={(e) => {
              const el = e.target as HTMLInputElement
              if (el.files) addFiles(el.files)
              el.value = ''
            }}
          />
          <button class="rounded-xl border border-slate-300 px-3.5 py-2 text-sm active:bg-slate-100" onClick={() => fileInput.current?.click()}>
            选择文件 / 图片
          </button>
          <button
            class="rounded-xl bg-slate-900 px-4 py-2 text-sm font-medium text-white disabled:cursor-not-allowed disabled:bg-slate-300"
            disabled={!canSendText}
            onClick={sendText}
          >
            {sendingText ? '发布中…' : '发布文本'}
          </button>
        </div>
      </div>

      {files.length > 0 && (
        <div class="mt-3 rounded-xl bg-slate-50 p-3">
          <ul class="space-y-1.5 text-sm">
            {files.map((f) => (
              <li key={f.name + f.size + f.lastModified} class="flex items-center gap-2">
                <span class="min-w-0 flex-1 truncate">{f.name}</span>
                <span class="shrink-0 text-xs text-slate-500">
                  {formatBytes(f.size)} / {formatBytes(FILE_MAX_BYTES)}
                </span>
                <button
                  class="shrink-0 text-xs text-slate-500 disabled:opacity-40"
                  disabled={!!upload}
                  onClick={() => setFiles((cur) => cur.filter((x) => x !== f))}
                >
                  移除
                </button>
              </li>
            ))}
          </ul>
          {upload ? (
            <div class="mt-3">
              <div class="mb-1 flex justify-between text-xs text-slate-600">
                <span class="truncate">
                  上传中 {upload.idx}/{upload.count}：{upload.name}
                </span>
                <span>{upload.total ? Math.round((upload.loaded / upload.total) * 100) : 0}%</span>
              </div>
              <div class="h-2 overflow-hidden rounded-full bg-slate-200">
                <div class="h-full bg-sky-500 transition-all" style={{ width: `${upload.total ? (upload.loaded / upload.total) * 100 : 0}%` }} />
              </div>
              <button class="mt-2 text-xs text-red-600" onClick={() => abort.current?.abort()}>
                取消上传
              </button>
            </div>
          ) : (
            <button class="mt-3 w-full rounded-xl bg-sky-600 px-4 py-2 text-sm font-medium text-white active:bg-sky-700" onClick={sendFiles}>
              发布 {files.length} 个文件
            </button>
          )}
        </div>
      )}
    </section>
  )
}
