import { useState } from 'react'
import { Link } from 'react-router'
import { useQuery } from '@tanstack/react-query'
import { Activity, ChevronLeft, ChevronRight, Clock, Loader2 } from 'lucide-react'
import { BookCover } from '../components/BookCover'
import { ReadingCalendar } from '../components/ReadingCalendar'
import { calendarDate, ReadingInsights } from '../components/ReadingInsights'
import { api } from '../lib/api'
import {
  coverUrl,
  formatAuthors,
  formatDuration,
  formatSeriesIndex,
} from '../lib/format'

export function ReadingLogPage() {
  const currentYear = new Date().getFullYear()
  const timezone = Intl.DateTimeFormat().resolvedOptions().timeZone
  const [year, setYear] = useState(currentYear)

  const logQuery = useQuery({
    queryKey: ['reading-log', year, timezone],
    queryFn: () => api.getReadingLog(year, timezone),
  })

  const log = logQuery.data
  const books = log?.books ?? []

  return (
    <div className="space-y-8 max-w-4xl">
      {/* Header with Year Switcher */}
      <header className="flex flex-wrap items-end justify-between gap-4 border-b border-border pb-5">
        <div className="space-y-1">
          <h1 className="font-display text-3xl sm:text-[34px] tracking-[-0.02em] text-fg leading-tight">
            Reading Log
          </h1>
          <p className="text-sm text-fg-muted">
            Reading time, page visits and finished books.
          </p>
        </div>

        <div className="flex items-center gap-2">
          {year !== currentYear && (
            <button
              type="button"
              onClick={() => setYear(currentYear)}
              className="rounded-lg border border-border bg-surface-raised px-2.5 py-1.5 text-xs font-medium text-fg-muted hover:border-border-strong hover:text-fg transition-colors cursor-pointer"
            >
              {currentYear}
            </button>
          )}
          <div className="inline-flex items-center rounded-lg border border-border bg-surface-raised p-0.5">
            <button
              type="button"
              onClick={() => setYear((y) => y - 1)}
              disabled={year <= 1900}
              aria-label="Previous year"
              className="rounded-md p-1.5 text-fg-muted hover:bg-fill-hover hover:text-fg transition-colors cursor-pointer"
            >
              <ChevronLeft className="h-4 w-4" />
            </button>
            <span className="px-3 font-mono text-sm font-medium text-fg tabular-nums select-none">
              {year}
            </span>
            <button
              type="button"
              disabled={year >= currentYear}
              onClick={() => setYear((y) => Math.min(currentYear, y + 1))}
              aria-label="Next year"
              className="rounded-md p-1.5 text-fg-muted hover:bg-fill-hover hover:text-fg disabled:opacity-35 disabled:cursor-not-allowed transition-colors cursor-pointer"
            >
              <ChevronRight className="h-4 w-4" />
            </button>
          </div>
        </div>
      </header>

      {log && <ReadingCalendar key={year} log={log} />}
      {log && <ReadingInsights log={log} />}

      {/* Chronological Finished Books List */}
      <section id="finished-books" className="space-y-3 scroll-mt-16">
        <div className="flex items-baseline justify-between">
          <h2 className="font-display text-xl text-fg">Finished in {year}</h2>
          {!logQuery.isLoading && (
            <span className="font-mono text-xs text-fg-subtle tabular-nums">
              {books.length} {books.length === 1 ? 'volume' : 'volumes'}
            </span>
          )}
        </div>

        {logQuery.isLoading ? (
          <div className="flex items-center justify-center py-16 text-sm text-fg-muted gap-2">
            <Loader2 className="h-4 w-4 animate-spin" />
            Loading {year} reading log...
          </div>
        ) : logQuery.isError ? (
          <div className="rounded-xl border border-danger-border bg-danger-soft p-5 text-sm text-danger-fg">
            Could not load reading log: {logQuery.error.message}
          </div>
        ) : books.length === 0 ? (
          <div className="rounded-xl border border-dashed border-border bg-surface-sunken/50 px-6 py-14 text-center space-y-3">
            <div className="mx-auto flex h-11 w-11 items-center justify-center rounded-full border border-border bg-surface-raised text-fg-muted">
              <Activity className="h-5 w-5" />
            </div>
            <div className="space-y-1 max-w-sm mx-auto">
              <h3 className="font-display text-lg text-fg">No finished books in {year}</h3>
              <p className="text-sm text-fg-muted">
                Books marked finished on your readers or in Spine appear here chronologically.
              </p>
            </div>
          </div>
        ) : (
          <div className="divide-y divide-border rounded-xl border border-border bg-surface-raised overflow-hidden">
            {books.map((entry) => {
              const { book } = entry
              return (
                <div
                  key={book.id}
                  className="grid grid-cols-[auto_1fr] sm:grid-cols-[auto_1fr_auto] items-center gap-x-4 gap-y-2 px-4 sm:px-5 py-3.5 hover:bg-fill-row-hover transition-colors"
                >
                  <Link to={`/books/${book.id}`} className="shrink-0">
                    <BookCover
                      src={
                        book.cover_path
                          ? coverUrl(book.id, book.metadata_rev, book.updated_at)
                          : null
                      }
                      title={book.title}
                      author={formatAuthors(book)}
                      size="xs"
                    />
                  </Link>

                  <div className="min-w-0 flex-1 space-y-0.5">
                    <div className="flex items-baseline gap-2 flex-wrap">
                      <Link
                        to={`/books/${book.id}`}
                        className="text-sm font-medium text-fg hover:underline truncate"
                      >
                        {book.title}
                      </Link>
                      {book.series_name && (
                        <Link
                          to={`/?series=${encodeURIComponent(book.series_name)}`}
                          className="text-xs text-fg-muted hover:text-fg hover:underline truncate"
                        >
                          {book.series_name}
                          {book.series_index != null
                            ? ` ${formatSeriesIndex(book.series_index)}`
                            : ''}
                        </Link>
                      )}
                    </div>
                    <p className="text-xs text-fg-muted truncate">{formatAuthors(book)}</p>
                  </div>

                  <div className="col-start-2 flex flex-wrap items-center gap-x-3 sm:col-start-auto sm:block sm:text-right">
                    <p className="font-mono text-xs font-medium text-fg tabular-nums">
                      {calendarDate(entry.finished_on)}
                    </p>
                    <p className="inline-flex items-center justify-end gap-1 font-mono text-[11px] text-fg-muted tabular-nums">
                      {entry.session_count > 0 || entry.total_seconds > 0 ? (
                        <>
                          <Clock className="h-3 w-3 shrink-0" />
                          <span>
                            {formatDuration(entry.total_seconds)} · {entry.session_count}{' '}
                            {entry.session_count === 1 ? 'session' : 'sessions'}
                          </span>
                        </>
                      ) : (
                        <span>Finished</span>
                      )}
                    </p>
                  </div>
                </div>
              )
            })}
          </div>
        )}
      </section>
    </div>
  )
}
