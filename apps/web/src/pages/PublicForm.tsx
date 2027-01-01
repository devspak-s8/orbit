import { useEffect, useState, type FormEvent } from 'react'
import { useParams } from 'react-router-dom'
import { ApiError, fetchPublicFormShape, submitPublicForm, type DataColumn } from '../lib/api'

/**
 * PublicForm is the public, unauthenticated face of a Data table: it
 * renders the table's columns and submits to POST /forms/{token}. The secret is the
 * URL; the experience is "fill and done".
 */
export default function PublicForm() {
  const { token } = useParams<{ token: string }>()
  const [columns, setColumns] = useState<DataColumn[]>([])
  const [values, setValues] = useState<FormValues>({})
  const [state, setState] = useState<'loading' | 'missing' | 'ready' | 'sent' | 'error'>('loading')
  const [message, setMessage] = useState('')

  useEffect(() => {
    if (!token) return
    fetchPublicFormShape(token)
      .then((cols) => {
        setColumns(cols)
        setState('ready')
      })
      .catch(() => setState('missing'))
  }, [token])

  async function handleSubmit(e: FormEvent) {
    e.preventDefault()
    if (!token) return
    const payload = toPayload(columns, values)
    if (Object.keys(payload).length === 0) {
      setMessage('Fill in at least one field.')
      setState('error')
      return
    }
    try {
      await submitPublicForm(token, payload)
      setState('sent')
    } catch (err) {
      if (err instanceof ApiError && err.code === 'invalid_values') {
        setMessage(err.message)
      } else {
        setMessage(err instanceof ApiError ? err.message : 'Something went wrong')
      }
      setState('error')
    }
  }

  return (
    <div className="flex min-h-screen items-center justify-center bg-neutral-950 px-4 py-10 text-neutral-100">
      <div className="w-full max-w-md">
        <div className="rounded-xl border border-neutral-800 bg-neutral-900/60 p-8">
          <div className="mb-6 text-lg font-semibold tracking-widest">ORBIT</div>
          {state === 'loading' && <p className="text-sm text-neutral-500">Loading…</p>}
          {state === 'missing' && (
            <div className="space-y-2">
              <h1 className="text-lg font-medium">This form isn't available.</h1>
              <p className="text-sm text-neutral-400">The link may be wrong, or the form may have been removed.</p>
            </div>
          )}
          {state === 'sent' && (
            <div className="space-y-3 text-center">
              <div className="mx-auto flex h-12 w-12 items-center justify-center rounded-full border border-emerald-700 bg-emerald-900/30 text-emerald-300">
                ✓
              </div>
              <h1 className="text-lg font-medium">Thank you!</h1>
              <p className="text-sm text-neutral-400">Your submission was received.</p>
            </div>
          )}
          {state === 'error' && (
            <div className="space-y-3">
              <h1 className="text-lg font-medium">We couldn't take that.</h1>
              <p className="text-sm text-red-400">{message}</p>
              <button
                onClick={() => setState('ready')}
                className="rounded border border-neutral-700 px-3 py-1.5 text-sm hover:border-neutral-500"
              >
                Try again
              </button>
            </div>
          )}
          {state === 'ready' && (
            <form onSubmit={handleSubmit} className="space-y-4">
              <div>
                <h1 className="text-lg font-medium">Send us a message</h1>
                <p className="mt-1 text-sm text-neutral-500">
                  Fill in the fields and submit — it goes straight into the team's workspace.
                </p>
              </div>
              {columns.map((c) => (
                <Field
                  key={c.id}
                  column={c}
                  value={values[c.id]}
                  onChange={(v) => setValues({ ...values, [c.id]: v })}
                />
              ))}
              <button
                type="submit"
                className="w-full rounded-lg bg-emerald-500 px-4 py-2.5 text-sm font-semibold text-black hover:bg-emerald-400"
              >
                Submit
              </button>
            </form>
          )}
        </div>
        <p className="mt-4 text-center text-xs text-neutral-600">
          Powered by <span className="text-neutral-400">ORBIT</span> — the open operations platform
        </p>
      </div>
    </div>
  )
}

type FormValues = Record<string, string | boolean>

/** Blank fields are omitted: the API rejects "" for numbers and dates. */
function toPayload(columns: DataColumn[], values: FormValues): Record<string, unknown> {
  const payload: Record<string, unknown> = {}
  for (const c of columns) {
    const v = values[c.id]
    if (v === undefined || v === '') continue
    payload[c.id] = c.type === 'number' ? Number(v) : v
  }
  return payload
}

function Field({
  column,
  value,
  onChange,
}: {
  column: DataColumn
  value: string | boolean | undefined
  onChange: (v: string | boolean) => void
}) {
  const inputClass =
    'mt-1 w-full rounded border border-neutral-700 bg-neutral-950 px-3 py-2 text-sm focus:border-emerald-600 focus:outline-none'

  if (column.type === 'checkbox') {
    return (
      <label className="flex items-center gap-2 text-sm">
        <input type="checkbox" checked={value === true} onChange={(e) => onChange(e.target.checked)} />
        {column.name}
      </label>
    )
  }

  const text = typeof value === 'string' ? value : ''
  return (
    <label className="block text-sm">
      {column.name}
      {column.type === 'select' && column.options?.length ? (
        <select value={text} onChange={(e) => onChange(e.target.value)} className={inputClass}>
          <option value="">Choose…</option>
          {column.options.map((o) => (
            <option key={o} value={o}>
              {o}
            </option>
          ))}
        </select>
      ) : (
        <input
          type={column.type === 'number' || column.type === 'date' ? column.type : 'text'}
          step={column.type === 'number' ? 'any' : undefined}
          value={text}
          onChange={(e) => onChange(e.target.value)}
          className={inputClass}
        />
      )}
    </label>
  )
}
