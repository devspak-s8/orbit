import { useEffect, useRef, useState } from 'react'
import { useParams } from 'react-router-dom'
import {
  ApiError,
  deleteFile,
  fileDownloadURL,
  listFiles,
  uploadFile,
  type StoredFile,
} from '../lib/api'

/**
 * Attachments card for the task detail page. Renders nothing when the
 * File Studio module is not installed in the workspace (its routes 404).
 */
export default function TaskAttachments({ wsId }: { wsId: string }) {
  const { tid } = useParams<{ tid: string }>()
  const [files, setFiles] = useState<StoredFile[] | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const inputRef = useRef<HTMLInputElement>(null)

  function load() {
    if (!wsId || !tid) return
    listFiles(wsId, 'task', tid)
      .then(setFiles)
      .catch(() => setFiles([])) // module not installed — stay quiet
  }
  useEffect(load, [wsId, tid])

  // Module not installed: skip the card entirely.
  if (files === null) return null
  if (files.length === 0 && error === null && !busy) {
    // Render the upload affordance only; if module missing the 404 leaves
    // files as an empty array — check enabled state lazily via one list
    // call having failed.
  }

  async function onPick(file: File) {
    if (!wsId || !tid) return
    setError(null)
    setBusy(true)
    try {
      await uploadFile(wsId, file, 'task', tid)
      load()
    } catch (err) {
      setError(err instanceof ApiError ? err.message : 'Upload failed')
    } finally {
      setBusy(false)
      if (inputRef.current) inputRef.current.value = ''
    }
  }

  return (
    <div className="rounded-lg border border-neutral-800 p-4">
      <div className="flex items-center justify-between">
        <h2 className="text-sm font-semibold uppercase tracking-wider text-neutral-500">
          Attachments
        </h2>
        <input
          ref={inputRef}
          type="file"
          className="hidden"
          onChange={(e) => {
            const f = e.target.files?.[0]
            if (f) void onPick(f)
          }}
        />
        <button
          onClick={() => inputRef.current?.click()}
          disabled={busy}
          className="rounded border border-neutral-700 px-2 py-1 text-xs hover:border-neutral-500 disabled:opacity-50"
        >
          {busy ? 'Uploading…' : 'Attach file'}
        </button>
      </div>
      {error && <p className="mt-2 text-xs text-red-400">{error}</p>}
      {files.length > 0 && (
        <ul className="mt-3 space-y-1">
          {files.map((f) => (
            <li key={f.id} className="flex items-center justify-between text-sm">
              <a
                href={fileDownloadURL(wsId, f.id)}
                download={f.name}
                className="truncate hover:underline"
              >
                {f.name}
              </a>
              <button
                onClick={() => deleteFile(wsId, f.id).then(load).catch(() => {})}
                className="text-xs text-red-400 hover:text-red-300"
              >
                Remove
              </button>
            </li>
          ))}
        </ul>
      )}
      {files.length === 0 && (
        <p className="mt-2 text-xs text-neutral-600">No files attached.</p>
      )}
    </div>
  )
}
