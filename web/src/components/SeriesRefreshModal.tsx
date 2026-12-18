import { useEffect, useRef, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { api, ApiError } from '../lib/api'
import { invalidateBooks } from '../lib/bookCache'
import { Modal } from './Modal'

interface Progress {
  total: number
  completed: number
  current: string
  skipped: number
  issues: { title: string; message: string; skipped: boolean }[]
}

export function SeriesRefreshModal({ onClose }: { onClose: () => void }) {
  const qc = useQueryClient()
  const [excluded, setExcluded] = useState(new Set<string>())
  const [progress, setProgress] = useState<Progress | null>(null)
  const [running, setRunning] = useState(false)
  const [stopping, setStopping] = useState(false)
  const stop = useRef(false)
  const candidates = useQuery({
    queryKey: ['series', 'refresh-candidates'],
    queryFn: api.seriesRefreshCandidates,
    enabled: !progress,
    gcTime: 0,
    retry: false,
    refetchOnWindowFocus: false,
  })
  const books = candidates.data ?? []
  const selected = progress ? [] : books.filter((book) => !excluded.has(book.id))

  useEffect(() => {
    return () => { stop.current = true }
  }, [])

  function dismiss() {
    if (!running) return onClose()
    // A PATCH may already have committed. Finish it and report its actual outcome.
    stop.current = true
    setStopping(true)
  }

  async function refresh() {
    stop.current = false
    setRunning(true)
    const result: Progress = {
      total: selected.length,
      completed: 0,
      current: '',
      skipped: 0,
      issues: [],
    }
    for (const book of selected) {
      if (stop.current) break
      setProgress({ ...result, current: book.title })
      try {
        await api.updateBook(book.id, { refresh_series_only: true })
      } catch (err) {
        const skipped = err instanceof ApiError && err.status === 422
        const message = err instanceof Error ? err.message : 'Request failed'
        if (skipped) result.skipped++
        result.issues = [...result.issues, { title: book.title, message, skipped }]
      }
      result.completed++
    }
    setProgress(result)
    setRunning(false)
    invalidateBooks(qc)
  }

  return (
    <Modal
      open
      title="Refresh series from Hardcover"
      maxWidth="md"
      onClose={dismiss}
      footer={
        <>
          <button
            type="button"
            onClick={dismiss}
            disabled={running && stopping}
            className="cursor-pointer rounded-lg border border-border bg-surface-raised px-3 py-2 text-sm font-medium text-fg hover:bg-fill-hover disabled:opacity-50"
          >
            {!progress ? 'Cancel' : !running ? 'Done' : stopping ? 'Stopping…' : 'Cancel refresh'}
          </button>
          {!progress && (
            <button
              type="button"
              disabled={!selected.length || candidates.isError || candidates.isFetching}
              onClick={refresh}
              className="cursor-pointer rounded-lg bg-primary px-3 py-2 text-sm font-medium text-primary-fg hover:bg-primary-hover disabled:opacity-50"
            >
              Replace series
            </button>
          )}
        </>
      }
    >
      {progress ? (
        <div className="space-y-3 text-sm">
          <div role="status" className="space-y-2">
            <p className="font-medium wrap-anywhere">
              {running
                ? `${stopping ? 'Stopping after' : 'Refreshing'}: ${progress.current}`
                : progress.completed < progress.total ? 'Refresh cancelled' : 'Refresh complete'}
            </p>
            <progress
              aria-label="Books processed"
              className="block h-1.5 w-full accent-primary"
              value={progress.completed}
              max={progress.total}
            />
            <p className="text-xs text-fg-muted tabular-nums">
              {progress.completed} of {progress.total} processed
              <br />
              {progress.completed - progress.issues.length} refreshed · {progress.skipped} skipped ·{' '}
              {progress.issues.length - progress.skipped} failed
            </p>
          </div>
          {progress.issues.length > 0 && (
            <ul className="divide-y divide-border text-xs wrap-anywhere">
              {progress.issues.map(({ title, message, skipped }, i) => (
                <li key={i} className="py-2">
                  <span className={skipped ? 'text-warning-fg' : 'text-danger-fg'}>
                    {skipped ? 'Skipped' : 'Failed'}: {title}
                  </span>
                  <p className="text-fg-muted">{message}</p>
                </li>
              ))}
            </ul>
          )}
        </div>
      ) : candidates.isLoading ? (
        <p className="text-sm text-fg-muted">Loading linked books…</p>
      ) : candidates.isError ? (
        <p role="alert" className="text-sm text-danger-fg">
          {candidates.error.message}{' '}
          <button type="button" className="cursor-pointer underline" onClick={() => candidates.refetch()}>Retry</button>
        </p>
      ) : books.length === 0 ? (
        <p className="text-sm text-fg-muted">No books are linked to Hardcover.</p>
      ) : (
        <div className="space-y-3 text-sm">
          <p className="rounded-lg border border-warning-border bg-warning-soft p-3 text-warning-fg">
            This <strong>replaces current series overrides</strong> with Hardcover memberships and
            removes series locks for the selected books. No other metadata or locks will change.
          </p>
          <p className="text-fg-muted">
            Books without series data will be skipped. Cancelling stops after the current book and
            does not undo completed changes.
          </p>
          <div className="flex flex-wrap items-center justify-between gap-2 text-xs font-medium">
            <span>{selected.length} of {books.length} linked books selected</span>
            <button
              type="button"
              className="cursor-pointer hover:underline"
              onClick={() => setExcluded(new Set(excluded.size ? [] : books.map((b) => b.id)))}
            >
              {excluded.size ? 'Select all' : 'Clear selection'}
            </button>
          </div>
          <div className="max-h-52 divide-y divide-border overflow-y-auto rounded-lg border border-border">
            {books.map(({ id, title }) => (
              <label key={id} className="flex cursor-pointer items-center gap-2 px-3 py-2 text-xs wrap-anywhere hover:bg-fill-hover">
                <input
                  type="checkbox"
                  className="shrink-0 accent-primary"
                  checked={!excluded.has(id)}
                  onChange={() => {
                    const next = new Set(excluded)
                    if (next.has(id)) next.delete(id)
                    else next.add(id)
                    setExcluded(next)
                  }}
                />
                {title}
              </label>
            ))}
          </div>
        </div>
      )}
    </Modal>
  )
}
