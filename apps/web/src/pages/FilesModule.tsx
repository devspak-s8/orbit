import { useEffect, useRef, useState } from 'react'
import { Link, useParams } from 'react-router-dom'
import {
  ApiError,
  deleteFile,
  fileDownloadURL,
  listFiles,
  uploadFile,
  type StoredFile,
} from '../lib/api'

function prettySize(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`
}

export default function FilesModule() {
  const { id } = useParams<{ id: string }>()
  const [files, setFiles] = useState<StoredFile[] | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const inputRef = useRef<HTMLInputElement>(null)

  function load() {
    if (!id) return
    listFiles(id)
      .then(setFiles)
      .catch((err) => setError(err instanceof ApiError ? err.message : 'Could not load files'))
  }
  useEffect(load, [id])

  async function onPick(file: File) {
    if (!id) return
    setError(null)
    setBusy(true)
    try {
      await uploadFile(id, file)
      load()
    } catch (err) {
      setError(err instanceof ApiError ? err.message : 'Upload failed')
    } finally {
      setBusy(false)
      if (inputRef.current) inputRef.current.value = ''
    }
  }

  async function remove(f: StoredFile) {
    if (!id) return
    try {
      await deleteFile(id, f.id)
      load()
    } catch (err) {
      setError(err instanceof ApiError ? err.message : 'Delete failed')
    }
  }

  return (
    <div className="space-y-6">
      <div>
        <Link to={`/workspaces/${id}`} className="text-sm text-neutral-400 hover:text-neutral-200">
          ← Workspace
        </Link>
        <div className="mt-2 flex items-start justify-between">
          <div>
            <h1 className="text-2xl font-semibold">Files</h1>
            <p className="mt-1 text-sm text-neutral-500">
              Content-addressed storage — identical files dedupe automatically. Uploads fire{' '}
              <code className="rounded bg-neutral-800 px-1 text-xs">file.uploaded</code> events
              your workflows can react to.
            </p>
          </div>
          <div>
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
              className="rounded bg-neutral-100 px-3 py-1.5 text-sm font-medium text-neutral-900 hover:bg-white disabled:opacity-50"
            >
              {busy ? 'Uploading…' : 'Upload file'}
            </button>
          </div>
        </div>
      </div>

      {error && <p className="text-sm text-red-400">{error}</p>}

      {files === null ? (
        <p className="text-sm text-neutral-500">Loading…</p>
      ) : files.length === 0 ? (
        <p className="text-sm text-neutral-500">No files yet — 25 MB per upload.</p>
      ) : (
        <ul className="max-w-3xl space-y-2">
          {files.map((f) => (
            <li
              key={f.id}
              className="flex items-center justify-between rounded-lg border border-neutral-800 bg-neutral-900/50 px-4 py-3"
            >
              <div className="min-w-0">
                <a
                  href={fileDownloadURL(id!, f.id)}
                  className="block truncate text-sm font-medium hover:underline"
                >
                  {f.name}
                </a>
                <div className="text-xs text-neutral-500">
                  {prettySize(f.size)} · {f.mime} · {f.ownerType !== 'workspace' ? `attached to ${f.ownerType}` : 'workspace'}{' '}
                  · {new Date(f.createdAt).toLocaleDateString()}
                </div>
              </div>
              <div className="flex shrink-0 items-center gap-3 text-xs">
                <a
                  href={fileDownloadURL(id!, f.id)}
                  className="text-neutral-300 hover:text-white"
                  download={f.name}
                >
                  Download
                </a>
                <button onClick={() => remove(f)} className="text-red-400 hover:text-red-300">
                  Delete
                </button>
              </div>
            </li>
          ))}
        </ul>
      )}
    </div>
  )
}
