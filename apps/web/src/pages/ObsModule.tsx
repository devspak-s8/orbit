import { useEffect, useState } from 'react'
import { Link, useParams } from 'react-router-dom'
import {
  ApiError,
  createMonitor,
  deleteMonitor,
  getStatusPage,
  listMonitors,
  renameStatusPage,
  updateMonitor,
  type Monitor,
} from '../lib/api'

function statusPill(m: Monitor): string {
  if (!m.enabled) return 'border-neutral-700 bg-neutral-800 text-neutral-400'
  switch (m.lastStatus) {
    case 'up':
      return 'border-emerald-700 bg-emerald-900/30 text-emerald-300'
    case 'down':
      return 'border-red-700 bg-red-900/30 text-red-300'
    default:
      return 'border-amber-700 bg-amber-900/30 text-amber-300'
  }
}

function statusLabel(m: Monitor): string {
  if (!m.enabled) return 'paused'
  if (m.lastStatus === 'never') return 'checking…'
  return m.lastStatus
}

export default function ObsModule() {
  const { id } = useParams<{ id: string }>()
  const [monitors, setMonitors] = useState<Monitor[] | null>(null)
  const [page, setPage] = useState<{ token: string; title: string } | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [showForm, setShowForm] = useState(false)
  const [busy, setBusy] = useState(false)
  const [name, setName] = useState('')
  const [url, setUrl] = useState('https://')
  const [interval, setIntervalSec] = useState(300)
  const [onStatusPage, setOnStatusPage] = useState(true)

  function load() {
    if (!id) return
    listMonitors(id).then(setMonitors).catch(showError)
    getStatusPage(id)
      .then((p) => setPage({ token: p.token, title: p.title }))
      .catch(() => {})
  }
  useEffect(load, [id])

  function showError(err: unknown) {
    setError(err instanceof ApiError ? err.message : 'Something went wrong')
  }

  async function submit() {
    if (!id) return
    setError(null)
    setBusy(true)
    try {
      await createMonitor(id, {
        name,
        url,
        intervalSec: interval,
        showOnStatusPage: onStatusPage,
      })
      setShowForm(false)
      setName('')
      setUrl('https://')
      load()
    } catch (err) {
      showError(err)
    } finally {
      setBusy(false)
    }
  }

  async function toggle(m: Monitor, patch: Partial<Monitor>) {
    if (!id) return
    setError(null)
    try {
      await updateMonitor(id, m.id, patch)
      load()
    } catch (err) {
      showError(err)
    }
  }

  async function remove(m: Monitor) {
    if (!id) return
    try {
      await deleteMonitor(id, m.id)
      load()
    } catch (err) {
      showError(err)
    }
  }

  async function renamePage() {
    if (!id) return
    const title = window.prompt('Status page title', page?.title ?? 'Status')
    if (!title) return
    try {
      const p = await renameStatusPage(id, title)
      setPage({ token: p.token, title: p.title })
    } catch (err) {
      showError(err)
    }
  }

  const statusURL = page ? `${window.location.origin}/status/${page.token}` : ''

  return (
    <div className="space-y-6">
      <div>
        <Link to={`/workspaces/${id}`} className="text-sm text-neutral-400 hover:text-neutral-200">
          ← Workspace
        </Link>
        <div className="mt-2 flex items-start justify-between">
          <div>
            <h1 className="text-2xl font-semibold">Observability</h1>
            <p className="mt-1 text-sm text-neutral-500">
              Uptime monitors. When a monitor goes down, a{' '}
              <code className="rounded bg-neutral-800 px-1 text-xs">monitor.down</code> event fires —
              wire it to a workflow to alert Slack, email, or anything else.
            </p>
          </div>
          <button
            onClick={() => setShowForm(!showForm)}
            className="rounded bg-neutral-100 px-3 py-1.5 text-sm font-medium text-neutral-900 hover:bg-white"
          >
            {showForm ? 'Cancel' : 'New monitor'}
          </button>
        </div>
      </div>

      {error && <p className="text-sm text-red-400">{error}</p>}

      {showForm && (
        <div className="max-w-xl space-y-3 rounded-lg border border-neutral-800 bg-neutral-900/50 p-4">
          <input
            value={name}
            onChange={(e) => setName(e.target.value)}
            placeholder="Monitor name, e.g. Payments API"
            className="w-full rounded border border-neutral-700 bg-neutral-950 px-3 py-1.5 text-sm focus:border-neutral-500 focus:outline-none"
          />
          <input
            value={url}
            onChange={(e) => setUrl(e.target.value)}
            placeholder="https://example.com/health"
            spellCheck={false}
            className="w-full rounded border border-neutral-700 bg-neutral-950 px-3 py-1.5 font-mono text-sm focus:border-neutral-500 focus:outline-none"
          />
          <div className="flex items-center gap-3">
            <label className="flex items-center gap-2 text-sm text-neutral-400">
              Every
              <input
                type="number"
                min={60}
                max={86400}
                value={interval}
                onChange={(e) => setIntervalSec(Number(e.target.value))}
                className="w-24 rounded border border-neutral-700 bg-neutral-950 px-2 py-1 text-sm"
              />
              seconds
            </label>
            <label className="flex items-center gap-2 text-sm text-neutral-400">
              <input
                type="checkbox"
                checked={onStatusPage}
                onChange={(e) => setOnStatusPage(e.target.checked)}
              />
              Show on public status page
            </label>
          </div>
          <button
            onClick={submit}
            disabled={busy || !name || !url.startsWith('http')}
            className="rounded bg-emerald-500 px-3 py-1.5 text-sm font-medium text-black hover:bg-emerald-400 disabled:opacity-50"
          >
            {busy ? 'Creating…' : 'Create monitor'}
          </button>
          <p className="text-xs text-neutral-600">
            Two consecutive failures mark it down (one blip never alerts). Checks expect HTTP 200 by
            default.
          </p>
        </div>
      )}

      {monitors === null ? (
        <p className="text-sm text-neutral-500">Loading…</p>
      ) : monitors.length === 0 ? (
        <p className="text-sm text-neutral-500">No monitors yet — add your first check above.</p>
      ) : (
        <ul className="max-w-3xl space-y-2">
          {monitors.map((m) => (
            <li key={m.id} className="rounded-lg border border-neutral-800 bg-neutral-900/50 p-4">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex items-center gap-3">
                  <span className={'rounded-full border px-2 py-0.5 text-xs font-medium ' + statusPill(m)}>
                    {statusLabel(m)}
                  </span>
                  <span className="font-medium">{m.name}</span>
                  <a
                    href={m.url}
                    target="_blank"
                    rel="noreferrer"
                    className="font-mono text-xs text-neutral-500 hover:text-neutral-300"
                  >
                    {m.url}
                  </a>
                </div>
                <div className="flex items-center gap-3 text-xs">
                  <span className="text-neutral-500">every {m.intervalSec}s</span>
                  {m.lastCheckedAt && (
                    <span className="text-neutral-500">{Math.round(m.uptime24h)}% 24h</span>
                  )}
                  <button onClick={() => toggle(m, { enabled: !m.enabled })} className="text-neutral-300 hover:text-white">
                    {m.enabled ? 'Pause' : 'Resume'}
                  </button>
                  <button
                    onClick={() => toggle(m, { showOnStatusPage: !m.showOnStatusPage })}
                    className={
                      m.showOnStatusPage ? 'text-emerald-400 hover:text-emerald-300' : 'text-neutral-500 hover:text-neutral-300'
                    }
                  >
                    {m.showOnStatusPage ? 'Public' : 'Hidden'}
                  </button>
                  <button onClick={() => remove(m)} className="text-red-400 hover:text-red-300">
                    Delete
                  </button>
                </div>
              </div>
            </li>
          ))}
        </ul>
      )}

      <div className="max-w-3xl rounded-lg border border-neutral-800 bg-neutral-900/50 p-4">
        <div className="flex items-center justify-between">
          <h2 className="text-sm font-medium">Public status page</h2>
          <button onClick={renamePage} className="text-xs text-neutral-400 hover:text-neutral-200">
            Rename
          </button>
        </div>
        {page ? (
          <div className="mt-2 flex items-center gap-2">
            <code className="flex-1 overflow-x-auto rounded bg-neutral-950 px-3 py-2 font-mono text-xs text-emerald-400">
              {statusURL}
            </code>
            <button
              onClick={() => {
                void navigator.clipboard.writeText(statusURL)
              }}
              className="rounded border border-neutral-700 px-3 py-2 text-xs hover:border-neutral-500"
            >
              Copy
            </button>
          </div>
        ) : (
          <p className="mt-1 text-xs text-neutral-500">The page is created on first load.</p>
        )}
        <p className="mt-2 text-xs text-neutral-600">
          Shows every monitor marked Public. The secret is the URL — unknown links 404, sharing it is
          your choice.
        </p>
      </div>
    </div>
  )
}
