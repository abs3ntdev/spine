import { useState } from 'react'
import { Link } from 'react-router'
import { useQuery } from '@tanstack/react-query'
import { Download, Layers, Loader2, Search } from 'lucide-react'
import { BookCover } from '../components/BookCover'
import { api } from '../lib/api'
import { coverUrl } from '../lib/format'

export function SeriesPage() {
  const [filter, setFilter] = useState('')

  const seriesQuery = useQuery({
    queryKey: ['series'],
    queryFn: api.listSeries,
  })

  const allSeries = seriesQuery.data ?? []
  const filtered = filter.trim()
    ? allSeries.filter((s) => s.name.toLowerCase().includes(filter.trim().toLowerCase()))
    : allSeries

  return (
    <div className="space-y-8">
      <header className="flex flex-wrap items-end justify-between gap-4 border-b border-border pb-5">
        <div className="space-y-1">
          <div className="flex items-center gap-2.5">
            <h1 className="font-display text-3xl sm:text-[34px] tracking-[-0.02em] text-fg leading-tight">
              Series
            </h1>
            <span className="rounded-md bg-fill-muted px-2 py-0.5 font-mono text-xs text-fg-muted tabular-nums">
              {allSeries.length}
            </span>
          </div>
          <p className="text-sm text-fg-muted">
            Grouped multi-volume works across your library.
          </p>
        </div>

        {allSeries.length > 0 && (
          <div className="relative w-full sm:w-64">
            <Search className="pointer-events-none absolute left-3 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-fg-subtle" />
            <input
              type="text"
              value={filter}
              onChange={(e) => setFilter(e.target.value)}
              placeholder="Filter series..."
              className="w-full rounded-lg border border-border bg-surface py-1.5 pl-8 pr-3 text-xs text-fg placeholder:text-fg-subtle focus:border-border-strong focus:outline-none"
            />
          </div>
        )}
      </header>

      {seriesQuery.isLoading ? (
        <div className="flex items-center justify-center py-20 text-sm text-fg-muted gap-2">
          <Loader2 className="h-4 w-4 animate-spin" />
          Loading series...
        </div>
      ) : seriesQuery.isError ? (
        <div className="rounded-xl border border-danger-border bg-danger-soft p-5 text-sm text-danger-fg">
          Could not load series: {seriesQuery.error.message}
        </div>
      ) : filtered.length === 0 ? (
        <div className="rounded-xl border border-dashed border-border bg-surface-sunken/50 px-6 py-16 text-center space-y-3">
          <div className="mx-auto flex h-11 w-11 items-center justify-center rounded-full border border-border bg-surface-raised text-fg-muted">
            <Layers className="h-5 w-5" />
          </div>
          <h2 className="font-display text-xl text-fg">
            {filter ? 'No matching series' : 'No series grouped yet'}
          </h2>
          <p className="text-sm text-fg-muted max-w-md mx-auto">
            {filter
              ? 'Try another search term.'
              : 'Books with a series name (set manually or matched via Hardcover) appear together here.'}
          </p>
        </div>
      ) : (
        <div className="grid gap-4 sm:grid-cols-2 xl:grid-cols-3">
          {filtered.map((s) => {
            const pct = s.book_count > 0 ? Math.round((s.finished_count / s.book_count) * 100) : 0
            return (
              <article
                key={s.name}
                className="flex gap-4 rounded-xl border border-border bg-surface-raised p-4 hover:border-border-strong transition-colors"
              >
                <Link
                  to={`/?series=${encodeURIComponent(s.name)}&sort=series`}
                  className="relative shrink-0"
                >
                  <div className="pointer-events-none absolute top-1.5 -right-1.5 bottom-1.5 w-2 rounded-r-[4px] border border-border bg-surface-sunken" />
                  <BookCover
                    src={s.cover_book_id ? coverUrl(s.cover_book_id) : null}
                    title={s.name}
                    size="sm"
                    className="relative z-10 w-16 sm:w-[70px]"
                  />
                </Link>

                <div className="min-w-0 flex-1 flex flex-col justify-between gap-3">
                  <div>
                    <Link
                      to={`/?series=${encodeURIComponent(s.name)}&sort=series`}
                      className="font-display text-base text-fg leading-snug line-clamp-2 hover:underline"
                    >
                      {s.name}
                    </Link>

                    <div className="mt-2.5 space-y-1.5">
                      <div className="flex items-center justify-between text-xs text-fg-muted">
                        <span className="font-mono tabular-nums">
                          {s.finished_count} / {s.book_count} read
                        </span>
                        <span className="font-mono tabular-nums text-fg-subtle">{pct}%</span>
                      </div>
                      <div className="h-1 w-full overflow-hidden rounded-full bg-fill-muted">
                        <div
                          className={`h-full rounded-full transition-all ${
                            pct === 100 ? 'bg-success-solid' : 'bg-fg'
                          }`}
                          style={{ width: `${pct}%` }}
                        />
                      </div>
                    </div>
                  </div>

                  <div className="flex items-center justify-between gap-2 pt-1">
                    <Link
                      to={`/?series=${encodeURIComponent(s.name)}&sort=series`}
                      className="text-xs font-medium text-fg-muted hover:text-fg"
                    >
                      View volumes
                    </Link>
                    <Link
                      to={`/acquire?q=${encodeURIComponent(s.name)}`}
                      className="inline-flex items-center gap-1 rounded-lg border border-border bg-surface px-2.5 py-1 text-xs font-medium text-fg hover:bg-fill-hover transition-colors"
                    >
                      <Download className="h-3 w-3" />
                      Find next
                    </Link>
                  </div>
                </div>
              </article>
            )
          })}
        </div>
      )}
    </div>
  )
}
