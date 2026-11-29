import { useEffect, useState } from 'react'
import { useParams } from 'react-router-dom'
import { fetchPublicStatusPage } from '../lib/api'

type StatusData = Awaited<ReturnType<typeof fetchPublicStatusPage>>

function statusColor(s: string): string {
  switch (s) {
    case 'up':
      return 'text-emerald-400'
    case 'down':
      return 'text-red-400'
    default:
      return 'text-amber-400'
  }
}

function ago(iso: string | null): string {
  if (!iso) return ''
  const mins = Math.floor((Date.now() - new Date(iso).getTime()) / 60000)
  if (mins < 1) return 'just now'
  if (mins < 60) return `${mins}m ago`
  const hours = Math.floor(mins / 60)
  if (hours < 24) return `${hours}h ago`
  return `${Math.floor(hours / 24)}d ago`
}

export default function PublicStatusPage() {
  const { token } = useParams<{ token: string }>()
  const [data, setData] = useState<StatusData | null>(null)
  const [missing, setMissing] = useState(false)

  useEffect(() => {
    if (!token) return
    fetchPublicStatusPage(token)
      .then(setData)
      .catch(() => setMissing(true))
  }, [token])

  if (missing) {
    return (
      <div className="flex min-h-screen items-center justify-center bg-neutral-950">
        <p className="text-sm text-neutral-500">This status page does not exist.</p>
      </div>
    )
  }

  if (!data) {
    return (
      <div className="flex min-h-screen items-center justify-center bg-neutral-950">
        <p className="text-sm text-neutral-500">Loading…</p>
      </div>
    )
  }

  const allUp = data.monitors.length > 0 && data.monitors.every((m) => m.status === 'up')
  const openIncidents = data.incidents.filter((i) => !i.resolvedAt)

  return (
    <div className="min-h-screen bg-neutral-950 px-6 py-16">
      <div className="mx-auto max-w-2xl space-y-10">
        <header className="space-y-3">
          <div className="flex items-center gap-3">
            <div className="relative flex h-12 w-12 items-center justify-center rounded-xl border border-emerald-800 bg-emerald-950">
              <div className="h-4 w-4 rounded-full bg-emerald-500 shadow-[0_0_18px_rgba(16,185,129,0.6)]" />
            </div>
            <div>
              <h1 className="text-xl font-semibold text-neutral-100">{data.title}</h1>
              <p className="text-xs text-neutral-500">Powered by ORBIT · self-hosted</p>
            </div>
          </div>
          <p className={'text-sm font-medium ' + (allUp ? 'text-emerald-400' : 'text-red-400')}>
            {allUp ? 'All systems operational' : 'Some systems are having issues'}
          </p>
        </header>

        <section className="space-y-3">
          {data.monitors.map((m) => (
            <div
              key={m.name}
              className="flex items-center justify-between rounded-lg border border-neutral-800 bg-neutral-900/50 px-4 py-3"
            >
              <div>
                <div className="text-sm font-medium text-neutral-200">{m.name}</div>
                <div className="text-xs text-neutral-600">
                  checked {ago(m.lastCheckedAt)} · {Math.round(m.uptime24h)}% today
                </div>
              </div>
              <div className="text-right">
                <div className={'text-sm font-semibold uppercase ' + statusColor(m.status)}>
                  {m.status === 'never' ? 'checking…' : m.status}
                </div>
                {m.status === 'down' && <div className="text-xs text-red-500">outage in progress</div>}
              </div>
            </div>
          ))}
          {data.monitors.length === 0 && (
            <p className="text-sm text-neutral-600">No services are published on this page.</p>
          )}
        </section>

        {openIncidents.length > 0 && (
          <section className="space-y-2">
            <h2 className="text-sm font-semibold text-neutral-400">Current incidents</h2>
            {openIncidents.map((i, idx) => (
              <div key={idx} className="rounded-lg border border-red-900/50 bg-red-950/30 px-4 py-3 text-sm">
                <span className="font-medium text-red-300">{i.monitorName}</span>
                <span className="text-neutral-500"> — down for {ago(i.startedAt)}</span>
              </div>
            ))}
          </section>
        )}

        {data.incidents.length > 0 && (
          <section className="space-y-2">
            <h2 className="text-sm font-semibold text-neutral-400">History</h2>
            <ul className="space-y-1 text-sm text-neutral-500">
              {data.incidents.map((i, idx) => (
                <li key={idx} className="flex justify-between border-b border-neutral-900 py-1">
                  <span>
                    <span className={i.resolvedAt ? 'text-neutral-300' : 'text-red-400'}>
                      {i.monitorName}
                    </span>{' '}
                    — {i.resolvedAt ? 'resolved' : 'ongoing'}
                  </span>
                  <span className="text-xs text-neutral-600">
                    {new Date(i.startedAt).toLocaleString()}
                    {i.resolvedAt && ` → ${new Date(i.resolvedAt).toLocaleTimeString()}`}
                  </span>
                </li>
              ))}
            </ul>
          </section>
        )}
      </div>
    </div>
  )
}
