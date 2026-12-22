import { useRef, useState, type KeyboardEvent } from 'react'
import { Link } from 'react-router'
import { formatDuration } from '../lib/format'
import type { ReadingLog, ReadingTotals } from '../lib/types'
import { describeReading } from './ReadingInsights'

// These are civil dates already assigned by the reader. Do calendar arithmetic
// and formatting in UTC so the browser never shifts them to a different day.
const dayKey = (date: Date) => date.toISOString().slice(0, 10)
const longDate = new Intl.DateTimeFormat(undefined, { dateStyle: 'full', timeZone: 'UTC' })
const monthName = new Intl.DateTimeFormat(undefined, { month: 'long', timeZone: 'UTC' })
const shortMonth = new Intl.DateTimeFormat(undefined, { month: 'short', timeZone: 'UTC' })
const shortDate = new Intl.DateTimeFormat(undefined, { month: 'short', day: 'numeric', timeZone: 'UTC' })
const weekday = new Intl.DateTimeFormat(undefined, { weekday: 'short', timeZone: 'UTC' })

const levels = [
  'bg-fill-muted text-fg-muted',
  'bg-success-solid/20 text-fg',
  'bg-success-solid/45 text-fg',
  'bg-success-solid/75 text-fg dark:text-black',
  'bg-success-fg text-white dark:text-black',
]

function heat(day?: ReadingTotals) {
  if (!day) return levels[0]
  const seconds = day.seconds || day.page_seconds
  return levels[seconds >= 3600 ? 4 : seconds >= 1800 ? 3 : seconds >= 900 ? 2 : 1]
}

function Period({ label, totals }: { label: string; totals?: ReadingTotals }) {
  return (
    <tr className="border-t border-border tabular-nums">
      <th scope="row" className="py-2 text-left font-medium">
        {label}
      </th>
      <td>{formatDuration(totals?.seconds)}</td>
      <td>{totals?.sessions ?? 0}</td>
      <td>{totals?.pages ?? 0}</td>
      <td>{formatDuration(totals?.page_seconds)}</td>
    </tr>
  )
}

export function ReadingCalendar({ log }: { log: ReadingLog }) {
  const { year, analytics: a } = log
  const [selected, setSelected] = useState(
    () =>
      a.days.at(-1)?.date ??
      log.books[0]?.finished_on ??
      (a.today.startsWith(`${year}-`) ? a.today : `${year}-01-01`),
  )
  const selectedButton = useRef<HTMLButtonElement>(null)
  const days = new Map(a.days.map((d) => [d.date, d]))
  const date = new Date(selected)
  const month = date.getUTCMonth()
  const inMonth = (m: number, d = 1) => new Date(Date.UTC(year, m, d))
  const firstColumn = (inMonth(month).getUTCDay() + 6) % 7
  const monday = inMonth(month, date.getUTCDate() - ((date.getUTCDay() + 6) % 7))
  const active = days.get(selected)
  const finished = log.books.filter((entry) => entry.finished_on === selected)
  const counts = a.months.map(() => 0)
  for (const day of a.days) counts[new Date(day.date).getUTCMonth()]++
  const busiest = Math.max(...counts)

  function move(event: KeyboardEvent<HTMLButtonElement>) {
    const steps: Record<string, number> = { ArrowLeft: -1, ArrowRight: 1, ArrowUp: -7, ArrowDown: 7 }
    const step = steps[event.key]
    if (!step) return
    event.preventDefault()
    const next = inMonth(month, date.getUTCDate() + step)
    if (next.getUTCFullYear() !== year) return
    setSelected(dayKey(next))
    requestAnimationFrame(() => selectedButton.current?.focus())
  }

  return (
    <section aria-label="Reading calendar" className="rounded-xl border border-border bg-surface-raised">
      <div className="p-4 sm:p-5 border-b border-border">
        <div className="flex flex-wrap items-baseline justify-between gap-2">
          <h2 className="font-display text-xl">{year} recap</h2>
          <a href="#finished-books" className="text-sm underline underline-offset-4">
            {log.finished_count} {log.finished_count === 1 ? 'book' : 'books'} finished
          </a>
        </div>
        <p className="mt-1 text-sm text-fg-muted">
          {busiest ? (
            <>
              {a.days.length} reading {a.days.length === 1 ? 'day' : 'days'} · {describeReading(a.year)}
              <span className="block mt-1">
                Most active month: {monthName.format(inMonth(counts.indexOf(busiest)))} ({busiest}{' '}
                {busiest === 1 ? 'day' : 'days'}).
              </span>
            </>
          ) : (
            'No timed reading this year. Sync sessions or page times from your reader to fill the calendar.'
          )}
        </p>
        <div
          className="mt-4 grid grid-cols-6 sm:grid-cols-12 gap-1"
          role="group"
          aria-label="Reading days by month"
        >
          {counts.map((count, m) => {
            const label = `${monthName.format(inMonth(m))}: ${count} reading days`
            return (
              <button
                key={m}
                type="button"
                aria-label={label}
                title={label}
                aria-pressed={m === month}
                onClick={() => {
                  const prefix = dayKey(inMonth(m)).slice(0, 7)
                  setSelected(a.days.find((d) => d.date.startsWith(prefix))?.date ?? `${prefix}-01`)
                }}
                className="flex flex-col items-center justify-end gap-1 rounded-md py-1.5 text-xs text-fg-muted hover:bg-fill-hover aria-pressed:bg-fill-selected aria-pressed:text-fg aria-pressed:font-semibold focus-visible:outline-2 cursor-pointer"
              >
                <span
                  aria-hidden="true"
                  className={`w-3/5 rounded-t-sm ${count ? 'bg-success-fg' : 'bg-border-strong'}`}
                  style={{ height: count ? 4 + (30 * count) / busiest : 1 }}
                />
                {shortMonth.format(inMonth(m))}
              </button>
            )
          })}
        </div>
      </div>

      <div className="grid md:grid-cols-[0.9fr_1.1fr] divide-y md:divide-y-0 md:divide-x divide-border">
        <div className="min-w-0 space-y-3 p-4 sm:p-5">
          <div className="flex justify-between items-baseline gap-2">
            <h3 className="font-display text-lg">
              {monthName.format(date)} {year}
            </h3>
            {a.today.startsWith(`${year}-`) && (
              <button
                type="button"
                onClick={() => setSelected(a.today)}
                className="text-xs underline underline-offset-4 cursor-pointer"
              >
                Today
              </button>
            )}
          </div>
          <div
            role="group"
            aria-label="Select a date. Use arrow keys to move by day or week."
            className="grid grid-cols-7 gap-1.5 text-center text-xs"
          >
            {Array.from({ length: 7 }, (_, i) => (
              <span key={i} className="text-fg-muted pb-1">
                {weekday.format(inMonth(month, 1 - firstColumn + i))}
              </span>
            ))}
            {Array.from({ length: inMonth(month + 1, 0).getUTCDate() }, (_, i) => {
              const cell = inMonth(month, i + 1)
              const key = dayKey(cell)
              const day = days.get(key)
              const label = `${longDate.format(cell)}: ${describeReading(day)}`
              return (
                <button
                  key={key}
                  ref={selected === key ? selectedButton : null}
                  type="button"
                  style={i === 0 ? { gridColumnStart: firstColumn + 1 } : undefined}
                  className={`h-9 rounded-md tabular-nums cursor-pointer hover:ring-1 hover:ring-fg aria-pressed:ring-2 aria-pressed:ring-fg aria-pressed:ring-offset-1 aria-pressed:ring-offset-surface-raised focus-visible:outline-2 focus-visible:outline-offset-3 focus-visible:outline-fg ${heat(day)} ${day ? 'font-bold' : ''}`}
                  title={label}
                  aria-label={label}
                  aria-current={key === a.today ? 'date' : undefined}
                  aria-pressed={selected === key}
                  tabIndex={selected === key ? 0 : -1}
                  onKeyDown={move}
                  onClick={() => setSelected(key)}
                >
                  {i + 1}
                </button>
              )
            })}
          </div>
          <div className="flex items-center gap-1.5 text-xs text-fg-muted">
            None{' '}
            {levels.map((color) => (
              <span key={color} className={`size-3 rounded-sm ${color}`} />
            ))}{' '}
            1h+
          </div>
          <p className="text-xs text-fg-muted">
            Shading uses session time, or page time on days without sessions. Dates follow your reader’s local
            clock.
          </p>
        </div>

        <div className="min-w-0 p-4 sm:p-5 space-y-4">
          <h3 aria-live="polite" className="font-display text-lg">
            {longDate.format(date)}
          </h3>
          <table className="w-full text-right text-xs sm:text-sm [&_td]:pl-1 [&_th:not(:first-child)]:pl-1">
            <caption className="sr-only">
              Reading totals for {longDate.format(date)} and surrounding periods
            </caption>
            <thead className="text-fg-muted text-xs">
              <tr>
                <th className="text-left pb-2 font-normal">Period</th>
                <th className="font-normal">
                  Session
                  <br />
                  time
                </th>
                <th className="font-normal">Starts</th>
                <th className="font-normal">Pages</th>
                <th className="font-normal">
                  Page
                  <br />
                  time
                </th>
              </tr>
            </thead>
            <tbody>
              <Period label="Day" totals={active} />
              <Period label={`Week of ${shortDate.format(monday)}`} totals={a.weeks[dayKey(monday)]} />
              <Period label={monthName.format(date)} totals={a.months[month]} />
              <Period label={String(year)} totals={a.year} />
            </tbody>
          </table>
          <p className="text-xs text-fg-muted">
            Weeks start Monday. Pages count timed visits. On days without page timers for a book,
            daily session progress may add an estimate of print pages. Page time can overlap session time.
          </p>
          <div className="space-y-3 border-t border-border pt-3 text-sm">
            {!active && !finished.length && (
              <p className="text-fg-muted">No reading recorded on this date.</p>
            )}
            {finished.map(({ book }) => (
              <p key={book.id}>
                Finished{' '}
                <Link className="underline break-words" to={`/books/${book.id}`}>
                  {book.title}
                </Link>
              </p>
            ))}
            {active?.items.map((item) => (
              <div key={`${item.book_id}:${item.device_id}`} className="break-words">
                {item.book_id ? (
                  <Link to={`/books/${item.book_id}`} className="font-medium hover:underline">
                    {item.title}
                  </Link>
                ) : (
                  item.title
                )}
                <p className="text-xs text-fg-muted mt-1">
                  {item.device_id || 'Unknown device'} · {describeReading(item)}
                </p>
              </div>
            ))}
          </div>
        </div>
      </div>
    </section>
  )
}
