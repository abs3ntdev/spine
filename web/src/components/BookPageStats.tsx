import { useMemo, useState } from 'react'
import { formatDuration } from '../lib/format'
import type { DailyPages, ReadingStatsSummary } from '../lib/types'

const DAYS_PER_VIEW = 7
const paceFormat = new Intl.NumberFormat(undefined, { maximumFractionDigits: 1 })
// The reader's day is already resolved. Format the date without applying the browser's offset.
const dayFormat = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeZone: 'UTC' })

function formatPace(value: number) {
  return value < 0.1 ? `< ${paceFormat.format(0.1)}` : paceFormat.format(value)
}

function formatPageTime(seconds: number) {
  if (!Number.isFinite(seconds) || seconds < 0) return '—'
  const remainder = seconds % 60
  if (!remainder) return formatDuration(seconds)
  if (seconds < 60) return `${seconds}s`
  return `${formatDuration(seconds - remainder)} ${remainder}s`
}

export function BookPageStats({ summary }: { summary: ReadingStatsSummary }) {
  const visits = summary.pages_read ?? 0
  const seconds = summary.page_seconds ?? 0
  const days = useMemo(
    () => summary.daily_pages?.filter(
      (day) => Number.isFinite(day?.pages) && day.pages >= 0 && Number.isFinite(Date.parse(day.date)),
    ) ?? [],
    [summary.daily_pages],
  )
  if (visits <= 0 && seconds <= 0 && !days.length) return null

  const hasPace = visits > 0 && seconds > 0
  return (
    <section className="overflow-hidden rounded-xl border border-border bg-surface-raised">
      <div className={`grid gap-3 px-4 py-3 sm:items-center ${hasPace ? 'sm:grid-cols-2' : ''}`}>
        <div>
          <h2 className="font-display text-lg text-fg">{hasPace ? 'Reading pace' : 'Timed pages'}</h2>
          {(visits > 0 || seconds > 0) && (
            <p className="text-sm text-fg tabular-nums">
              {visits > 0 && `${visits.toLocaleString()} timed page ${visits === 1 ? 'visit' : 'visits'}`}
              {seconds > 0 && `${hasPace ? ' in ' : 'Page time: '}${formatPageTime(seconds)}`}
            </p>
          )}
          <p className="mt-1 text-xs leading-relaxed text-fg-muted">
            We count timed visits, not unique pages. Measured page time can overlap session time.
          </p>
        </div>
        {hasPace && (
          <dl className="grid grid-cols-2 gap-3">
            <div>
              <dt className="text-xs font-medium text-fg-muted">Pages per hour</dt>
              <dd className="font-display text-xl text-fg tabular-nums">{formatPace((visits * 3600) / seconds)}</dd>
            </div>
            <div>
              <dt className="text-xs font-medium text-fg-muted">Seconds per page</dt>
              <dd className="font-display text-xl text-fg tabular-nums">{formatPace(seconds / visits)}</dd>
            </div>
          </dl>
        )}
      </div>
      {days.length > 0 && <DailyVisits days={days} />}
    </section>
  )
}

function DailyVisits({ days }: { days: DailyPages[] }) {
  const [page, setPage] = useState(0)
  // Keep the API's chronological order, starting with the most recent recorded days.
  const current = Math.min(page, Math.ceil(days.length / DAYS_PER_VIEW) - 1)
  const end = days.length - current * DAYS_PER_VIEW
  const start = Math.max(0, end - DAYS_PER_VIEW)
  const peak = useMemo(() => days.reduce((max, day) => Math.max(max, day.pages), 1), [days])

  return (
    <>
      <table className="w-full text-left text-xs tabular-nums">
        <caption className="sr-only">Daily timed page visits by reader-local date</caption>
        <thead className="border-y border-border bg-surface-sunken text-fg-muted">
          <tr>
            <th scope="col" className="px-3 py-2 sm:w-1/4 sm:px-4">Local date</th>
            <th scope="col" className="py-2 text-right">Page visits</th>
            <th scope="col" className="px-3 py-2 text-right sm:w-1/4 sm:px-4">Page time</th>
          </tr>
        </thead>
        <tbody className="divide-y divide-border">
          {days.slice(start, end).map(({ date, pages, seconds }) => (
            <tr key={date}>
              <th scope="row" className="px-3 py-2 font-normal text-fg sm:px-4">
                <time dateTime={date}>{dayFormat.format(Date.parse(date))}</time>
              </th>
              <td className="py-2">
                <div className="flex items-center gap-2">
                  <div aria-hidden="true" className="h-1.5 flex-1 rounded-full bg-fill-muted">
                    <div className="h-full rounded-full bg-fg-muted" style={{ width: `${(pages / peak) * 100}%` }} />
                  </div>
                  <span className="min-w-7 text-right font-mono text-fg">{pages.toLocaleString()}</span>
                </div>
              </td>
              <td className="px-3 py-2 text-right font-mono text-fg-muted sm:px-4">{formatPageTime(seconds)}</td>
            </tr>
          ))}
        </tbody>
      </table>
      {days.length > DAYS_PER_VIEW && (
        <div className="flex flex-wrap items-center justify-between gap-2 border-t border-border px-3 py-2 text-xs sm:px-4">
          <button
            type="button"
            disabled={start === 0}
            onClick={() => setPage(current + 1)}
            className="cursor-pointer rounded-lg border border-border px-3 py-2 hover:bg-fill-hover disabled:cursor-default disabled:opacity-40"
          >
            Older
          </button>
          <span aria-live="polite" className="text-fg-muted tabular-nums">
            {start + 1}–{end} of {days.length} days
          </span>
          <button
            type="button"
            disabled={end === days.length}
            onClick={() => setPage(current - 1)}
            className="cursor-pointer rounded-lg border border-border px-3 py-2 hover:bg-fill-hover disabled:cursor-default disabled:opacity-40"
          >
            Newer
          </button>
        </div>
      )}
    </>
  )
}
