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
  const { sessions, seconds, pages, page_seconds: pageTime } = totals
  const counts = []
  if (pages) counts.push(pages === 1 ? '1 page' : `${pages.toLocaleString()} pages`)
  if (sessions || seconds) {
    counts.push(sessions === 1 ? '1 session started' : `${sessions.toLocaleString()} sessions started`)
  }
  const summary = counts.length ? [counts.join(', ')] : []
  if (seconds && seconds === pageTime) {
    summary.push(`Session and page time: ${formatDuration(seconds)} each`)
  } else {
    if (sessions || seconds) summary.push(`Session time: ${formatDuration(seconds)}`)
    if (pageTime) summary.push(`Page time: ${formatDuration(pageTime)}`)
  }
  return summary.length ? `${summary.join('. ')}.` : 'No timed reading'
}

export function ReadingInsights({ log }: { log: ReadingLog }) {
  const { records, devices, in_progress: estimates } = log.analytics
  const ranked = Object.entries(devices).sort(([, a], [, b]) => b.seconds - a.seconds || b.pages - a.pages)

  return (
    <>
      <div className="grid gap-8 md:grid-cols-2">
        <section>
          <h2 className="text-lg font-semibold">Personal records</h2>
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
                  ? `${formatDuration(records.best_seconds)} on ${calendarDate(records.best_day)}`
                  : '—'}
              </dd>
            </div>
            <div className="flex justify-between gap-3 py-2">
              <dt>Most pages in a day</dt>
              <dd className="text-right">
                {records.most_pages_day
                  ? `${records.most_pages.toLocaleString()} on ${calendarDate(records.most_pages_day)}`
                  : '—'}
              </dd>
            </div>
          </dl>
        </section>
        <section className="min-w-0">
          <h2 className="text-lg font-semibold">Devices in {log.year}</h2>
          {ranked.length === 0 ? (
            <p className="mt-2 text-sm text-fg-muted">No device activity recorded this year.</p>
          ) : (
            <ul className="mt-2 divide-y divide-border text-sm">
              {ranked.map(([id, totals]) => (
                <li key={id} className="py-2 space-y-1">
                  <p className="wrap-anywhere font-semibold">{id || 'Unknown device'}</p>
                  <p className="text-fg-muted">{describeReading(totals)}</p>
                </li>
              ))}
            </ul>
          )}
        </section>
      </div>

      <section>
        <h2 className="text-lg font-semibold">Currently reading</h2>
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
                    <Link to={`/books/${book.book_id}`} className="text-base font-semibold hover:underline wrap-anywhere">
                      {book.title}
                    </Link>
                    <p className="mt-1 text-sm text-fg-muted">
                      {formatPercent(book.percentage)} read
                      {book.seconds > 0 && ` in ${formatDuration(book.seconds)} (${book.source})`}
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
