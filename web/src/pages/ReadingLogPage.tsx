import { useState } from 'react'
import { Link } from 'react-router'
import { useQuery } from '@tanstack/react-query'
import { ChevronLeft, ChevronRight, Loader2 } from 'lucide-react'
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
    <div className="space-y-8 max-w-5xl">
      {/* Header with Year Switcher */}
      <header className="flex flex-wrap items-center justify-between gap-3">
        <h1 className="font-display font-semibold text-3xl sm:text-[34px] leading-tight tracking-tight">
          Reading log
        </h1>

        <div className="flex items-center gap-2">
          {year !== currentYear && (
            <button
              type="button"
              onClick={() => setYear(currentYear)}
              className="px-2 py-1.5 text-sm font-medium text-primary hover:underline cursor-pointer"
            >
              {currentYear}
            </button>
          )}
          <div className="inline-flex items-center">
            <button
              type="button"
              onClick={() => setYear((y) => y - 1)}
              disabled={year <= 1900}
              aria-label="Previous year"
              className="rounded-md p-2 text-fg-muted hover:bg-fill-hover hover:text-fg disabled:opacity-35 disabled:cursor-not-allowed cursor-pointer"
            >
              <ChevronLeft className="h-4 w-4" />
            </button>
            <span aria-live="polite" className="px-2 font-semibold tabular-nums select-none">
              {year}
            </span>
            <button
              type="button"
              disabled={year >= currentYear}
              onClick={() => setYear((y) => Math.min(currentYear, y + 1))}
              aria-label="Next year"
              className="rounded-md p-2 text-fg-muted hover:bg-fill-hover hover:text-fg disabled:opacity-35 disabled:cursor-not-allowed cursor-pointer"
            >
              <ChevronRight className="h-4 w-4" />
            </button>
          </div>
        </div>
      </header>

      {log && <ReadingCalendar key={year} log={log} />}

      {/* Chronological Finished Books List */}
      <section id="finished-books" className="space-y-2 scroll-mt-16">
        <div className="flex items-baseline gap-3">
          <h2 className="text-lg font-semibold">Finished in {year}</h2>
          {!logQuery.isLoading && (
            <span className="text-sm text-fg-muted tabular-nums">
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
          <p className="text-sm text-fg-muted">
            No finished books in {year}. Books marked finished on your readers or in Spine appear here chronologically.
          </p>
        ) : (
          <div className="divide-y divide-border">
            {books.map((entry) => {
              const { book } = entry
              return (
                <div
                  key={book.id}
                  className="grid grid-cols-[auto_minmax(0,1fr)] sm:grid-cols-[auto_minmax(0,1fr)_auto] items-center gap-x-4 gap-y-1 py-3.5"
                >
                  <Link to={`/books/${book.id}`} className="row-span-2 sm:row-span-1">
                    <BookCover
                      src={
                        book.cover_path
                          ? coverUrl(book.id, book.metadata_rev, book.updated_at)
                          : null
                      }
                      title={book.title}
                      author={formatAuthors(book)}
                      size="sm"
                    />
                  </Link>

                  <div className="min-w-0 flex-1 space-y-0.5">
                    <div className="flex items-baseline gap-2 flex-wrap">
                      <Link
                        to={`/books/${book.id}`}
                        className="text-base font-semibold text-fg hover:underline wrap-anywhere"
                      >
                        {book.title}
                      </Link>
                      {book.series_name && (
                        <Link
                          to={`/?series=${encodeURIComponent(book.series_name)}`}
                          className="text-sm text-primary hover:underline wrap-anywhere"
                        >
                          {book.series_name}
                          {book.series_index != null
                            ? ` ${formatSeriesIndex(book.series_index)}`
                            : ''}
                        </Link>
                      )}
                    </div>
                    <p className="text-sm text-fg-muted wrap-anywhere">{formatAuthors(book)}</p>
                  </div>

                  <div className="col-start-2 flex flex-wrap items-center gap-x-3 sm:col-start-auto sm:block sm:text-right">
                    <p className="text-sm text-fg tabular-nums">
                      {calendarDate(entry.finished_on)}
                    </p>
                    <p className="text-xs text-fg-muted tabular-nums">
                      {entry.session_count > 0 || entry.total_seconds > 0
                        ? `${formatDuration(entry.total_seconds)} across ${entry.session_count} ${entry.session_count === 1 ? 'session' : 'sessions'}`
                        : 'Finished'}
                    </p>
                  </div>
                </div>
              )
            })}
          </div>
        )}
      </section>
      {log && <ReadingInsights log={log} />}
    </div>
  )
}
