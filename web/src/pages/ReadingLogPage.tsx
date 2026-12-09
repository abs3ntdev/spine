import { useState } from 'react'
import { Link } from 'react-router'
import { useQuery } from '@tanstack/react-query'
import { BookOpenCheck, ChevronLeft, ChevronRight, Clock, Loader2 } from 'lucide-react'
import { BookCover } from '../components/BookCover'
import { api } from '../lib/api'
import {
  coverUrl,
  formatAuthors,
  formatDuration,
  formatSeriesIndex,
  formatShortDate,
} from '../lib/format'

export function ReadingLogPage() {
  const currentYear = new Date().getFullYear()
  const [year, setYear] = useState(currentYear)

  const logQuery = useQuery({
    queryKey: ['reading-log', year],
    queryFn: () => api.getReadingLog(year),
  })

  const log = logQuery.data
  const books = log?.books ?? []

  return (
    <div className="space-y-8 max-w-4xl">
      {/* Header with Year Switcher */}
      <header className="flex flex-wrap items-end justify-between gap-4 border-b border-rule pb-5">
        <div className="space-y-1">
          <h1 className="font-serif text-3xl sm:text-4xl font-medium tracking-[-0.02em] text-ink">
            Reading log
          </h1>
          <p className="text-sm text-ink-muted">
            A quiet record of finished volumes and time spent reading.
          </p>
        </div>

        <div className="flex items-center gap-2">
          {year !== currentYear && (
            <button
              type="button"
              onClick={() => setYear(currentYear)}
              className="rounded-md border border-rule bg-card px-2.5 py-1.5 text-xs font-medium text-ink-muted hover:border-rule-strong hover:text-ink transition-colors cursor-pointer"
            >
              {currentYear}
            </button>
          )}
          <div className="inline-flex items-center rounded-md border border-rule bg-card p-0.5">
            <button
              type="button"
              onClick={() => setYear((y) => y - 1)}
              aria-label="Previous year"
              className="rounded p-1.5 text-ink-muted hover:bg-surface hover:text-ink transition-colors cursor-pointer"
            >
              <ChevronLeft className="h-4 w-4" />
            </button>
            <span className="px-3 font-mono text-sm font-medium text-ink tabular-nums select-none">
              {year}
            </span>
            <button
              type="button"
              disabled={year >= currentYear}
              onClick={() => setYear((y) => Math.min(currentYear, y + 1))}
              aria-label="Next year"
              className="rounded p-1.5 text-ink-muted hover:bg-surface hover:text-ink disabled:opacity-35 disabled:cursor-not-allowed transition-colors cursor-pointer"
            >
              <ChevronRight className="h-4 w-4" />
            </button>
          </div>
        </div>
      </header>

      {/* Quiet Editorial Summary Strip */}
      <section className="grid grid-cols-3 divide-x divide-rule rounded-lg border border-rule bg-card overflow-hidden">
        <div className="px-5 py-4 space-y-1">
          <p className="text-xs font-medium text-ink-faint">Finished</p>
          <p className="font-serif text-2xl sm:text-3xl font-medium text-ink tabular-nums">
            {logQuery.isLoading ? '—' : (log?.finished_count ?? 0)}
          </p>
        </div>
        <div className="px-5 py-4 space-y-1">
          <p className="text-xs font-medium text-ink-faint">Reading time</p>
          <p className="font-serif text-2xl sm:text-3xl font-medium text-ink tabular-nums">
            {logQuery.isLoading ? '—' : formatDuration(log?.total_seconds)}
          </p>
        </div>
        <div className="px-5 py-4 space-y-1">
          <p className="text-xs font-medium text-ink-faint">Sessions</p>
          <p className="font-serif text-2xl sm:text-3xl font-medium text-ink tabular-nums">
            {logQuery.isLoading ? '—' : (log?.total_sessions ?? 0)}
          </p>
        </div>
      </section>

      {/* Chronological Finished Books List */}
      <section className="space-y-3">
        <div className="flex items-baseline justify-between">
          <h2 className="font-serif text-xl font-medium text-ink">Finished in {year}</h2>
          {!logQuery.isLoading && (
            <span className="font-mono text-xs text-ink-faint tabular-nums">
              {books.length} {books.length === 1 ? 'volume' : 'volumes'}
            </span>
          )}
        </div>

        {logQuery.isLoading ? (
          <div className="flex items-center justify-center py-16 text-sm text-ink-muted gap-2">
            <Loader2 className="h-4 w-4 animate-spin" />
            Loading {year} reading log...
          </div>
        ) : logQuery.isError ? (
          <div className="rounded-lg border border-wax/30 bg-wax-soft p-5 text-sm text-wax">
            Could not load reading log: {logQuery.error.message}
          </div>
        ) : books.length === 0 ? (
          <div className="rounded-lg border border-dashed border-rule-strong bg-surface/40 px-6 py-14 text-center space-y-3">
            <div className="mx-auto flex h-11 w-11 items-center justify-center rounded-full bg-card border border-rule text-ink-muted">
              <BookOpenCheck className="h-5 w-5" />
            </div>
            <div className="space-y-1 max-w-sm mx-auto">
              <h3 className="font-serif text-lg font-medium text-ink">
                No finished books in {year}
              </h3>
              <p className="text-sm text-ink-muted">
                Books marked finished on your readers or in Spine appear here chronologically.
              </p>
            </div>
          </div>
        ) : (
          <div className="divide-y divide-rule rounded-lg border border-rule bg-card overflow-hidden">
            {books.map((entry) => {
              const { book, reading_progress: progress } = entry
              return (
                <div
                  key={book.id}
                  className="flex items-center gap-4 px-4 sm:px-5 py-3.5 hover:bg-surface/45 transition-colors"
                >
                  <Link to={`/books/${book.id}`} className="shrink-0">
                    <BookCover
                      src={book.cover_path ? coverUrl(book.id, book.metadata_rev) : null}
                      title={book.title}
                      author={formatAuthors(book)}
                      size="xs"
                    />
                  </Link>

                  <div className="min-w-0 flex-1 space-y-0.5">
                    <div className="flex items-baseline gap-2 flex-wrap">
                      <Link
                        to={`/books/${book.id}`}
                        className="font-serif text-base font-medium text-ink hover:text-cloth transition-colors truncate"
                      >
                        {book.title}
                      </Link>
                      {book.series_name && (
                        <Link
                          to={`/?series=${encodeURIComponent(book.series_name)}`}
                          className="text-xs text-gilt hover:underline shrink-0"
                        >
                          {book.series_name}
                          {book.series_index != null
                            ? ` ${formatSeriesIndex(book.series_index)}`
                            : ''}
                        </Link>
                      )}
                    </div>
                    <p className="text-xs text-ink-muted truncate">{formatAuthors(book)}</p>
                  </div>

                  <div className="text-right shrink-0 space-y-0.5">
                    <p className="font-mono text-xs font-medium text-ink tabular-nums">
                      {formatShortDate(progress.finished_at ?? progress.updated_at)}
                    </p>
                    <p className="inline-flex items-center justify-end gap-1 font-mono text-[11px] text-ink-faint tabular-nums">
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
