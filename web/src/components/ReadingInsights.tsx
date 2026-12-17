import { Link } from 'react-router'
import { formatDuration, formatPercent } from '../lib/format'
import type { ReadingLog, ReadingTotals } from '../lib/types'

const dateFormat = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeZone: 'UTC' })

export function calendarDate(key: string) {
  return dateFormat.format(new Date(key))
}

function streak(n: number) {
  return `${n} ${n === 1 ? 'day' : 'days'}`
}

export function describeReading(totals?: ReadingTotals) {
  if (!totals) return 'No timed reading'
  const parts = []
  if (totals.sessions || totals.seconds) {
    const starts = totals.sessions === 1 ? '1 session started' : `${totals.sessions} sessions started`
    parts.push(`${formatDuration(totals.seconds)} in sessions (${starts})`)
  }
  if (totals.pages || totals.page_seconds) {
    const visits = totals.pages === 1 ? '1 page visit' : `${totals.pages.toLocaleString()} page visits`
    parts.push(`${visits} (${formatDuration(totals.page_seconds)} on page timers)`)
  }
  return parts.join(' · ')
}

export function ReadingInsights({ log }: { log: ReadingLog }) {
  const { records, devices, in_progress: estimates } = log.analytics
  const ranked = Object.entries(devices).sort(([, a], [, b]) => b.seconds - a.seconds || b.pages - a.pages)

  return (
    <>
      <div className="grid gap-8 md:grid-cols-2">
        <section>
          <h2 className="font-display text-xl">Personal records</h2>
          <p className="mt-1 text-xs text-fg-muted">All years, including days with only page timers.</p>
          <dl className="mt-3 divide-y divide-border text-sm tabular-nums">
            <div className="flex justify-between gap-3 py-2">
              <dt>Current streak</dt>
              <dd>{streak(records.current_streak)}</dd>
            </div>
            <div className="flex justify-between gap-3 py-2">
              <dt>Longest streak</dt>
              <dd>{streak(records.longest_streak)}</dd>
            </div>
            <div className="flex justify-between gap-3 py-2">
              <dt>Most session time</dt>
              <dd className="text-right">
                {records.best_day
                  ? `${formatDuration(records.best_seconds)} · ${calendarDate(records.best_day)}`
                  : '—'}
              </dd>
            </div>
            <div className="flex justify-between gap-3 py-2">
              <dt>Most page visits</dt>
              <dd className="text-right">
                {records.most_pages_day
                  ? `${records.most_pages} · ${calendarDate(records.most_pages_day)}`
                  : '—'}
              </dd>
            </div>
          </dl>
        </section>
        <section className="min-w-0">
          <h2 className="font-display text-xl">Devices in {log.year}</h2>
          {ranked.length === 0 ? (
            <p className="mt-2 text-sm text-fg-muted">No device activity recorded this year.</p>
          ) : (
            <ul className="mt-2 divide-y divide-border text-sm">
              {ranked.map(([id, totals]) => (
                <li key={id} className="py-2 space-y-1">
                  <p className="break-all font-medium">{id || 'Unknown device'}</p>
                  <p className="text-xs tabular-nums text-fg-muted">{describeReading(totals)}</p>
                </li>
              ))}
            </ul>
          )}
        </section>
      </div>

      <section>
        <h2 className="font-display text-xl">Currently reading</h2>
        {estimates.length === 0 ? (
          <p className="mt-2 text-sm text-fg-muted">No books in progress.</p>
        ) : (
          <>
            <p className="mt-1 text-xs text-fg-muted">
              Estimates use each book’s lifetime recorded time and current progress. Read past 5% and log at
              least five minutes to see an estimate.
            </p>
            <ul className="mt-3 divide-y divide-border">
              {estimates.map((book) => (
                <li
                  key={book.book_id}
                  className="flex flex-wrap items-baseline justify-between gap-x-4 gap-y-1 py-3 text-sm"
                >
                  <div className="min-w-0">
                    <Link to={`/books/${book.book_id}`} className="font-medium hover:underline break-words">
                      {book.title}
                    </Link>
                    <p className="mt-1 text-xs text-fg-muted">
                      {formatPercent(book.percentage)} read
                      {book.seconds > 0 && ` · ${formatDuration(book.seconds)} from ${book.source}`}
                    </p>
                  </div>
                  {book.remaining_seconds == null ? (
                    <span className="text-xs text-fg-muted">Not enough data</span>
                  ) : (
                    <span className="tabular-nums">About {formatDuration(book.remaining_seconds)} left</span>
                  )}
                </li>
              ))}
            </ul>
          </>
        )}
      </section>
    </>
  )
}
