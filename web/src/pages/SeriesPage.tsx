import { useState } from 'react'
import { Link } from 'react-router'
import { useQuery } from '@tanstack/react-query'
import {
  CheckCircle2,
  ChevronDown,
  Download,
  Layers,
  Loader2,
  RefreshCw,
  Search,
  Sparkles,
} from 'lucide-react'
import { BookCover } from '../components/BookCover'
import { SeriesRefreshModal } from '../components/SeriesRefreshModal'
import { api } from '../lib/api'
import { coverUrl, formatSeriesIndex } from '../lib/format'
import { seriesUrl } from '../lib/series'
import type { SeriesSummary, User } from '../lib/types'

export function SeriesPage({ user }: { user: User }) {
  const [filter, setFilter] = useState('')
  const [refreshOpen, setRefreshOpen] = useState(false)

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

        <div className="flex w-full flex-wrap gap-2 sm:w-auto">
          {allSeries.length > 0 && (
            <div className="relative w-full sm:w-60">
              <Search className="pointer-events-none absolute left-3 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-fg-subtle" />
              <input
                type="text"
                value={filter}
                onChange={(e) => setFilter(e.target.value)}
                placeholder="Filter series..."
                className="w-full rounded-lg border border-border bg-surface py-2 pl-8 pr-3 text-xs text-fg placeholder:text-fg-subtle focus:border-border-strong focus:outline-none"
              />
            </div>
          )}
          {user.role === 'admin' && (
            <button
              type="button"
              onClick={() => setRefreshOpen(true)}
              className="inline-flex w-full sm:w-auto items-center justify-center gap-1.5 rounded-lg border border-border bg-surface px-3 py-2 text-xs font-medium text-fg hover:bg-fill-hover cursor-pointer"
            >
              <RefreshCw className="h-3.5 w-3.5" /> Refresh series from Hardcover
            </button>
          )}
        </div>
      </header>

      {user.role === 'admin' && refreshOpen && (
        <SeriesRefreshModal onClose={() => setRefreshOpen(false)} />
      )}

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
        <div className="grid gap-4 sm:grid-cols-2 xl:grid-cols-3 items-start">
          {filtered.map((s) => (
            <SeriesCard key={s.name} series={s} />
          ))}
        </div>
      )}
    </div>
  )
}

function SeriesCard({ series: s }: { series: SeriesSummary }) {
  const [checked, setChecked] = useState(false)
  const [trayOpen, setTrayOpen] = useState(true)

  const missingQuery = useQuery({
    queryKey: ['series', 'missing', s.name],
    queryFn: () => api.getMissingSeriesBooks(s.name),
    enabled: checked,
    retry: false,
  })

  const pct = s.book_count > 0 ? Math.round((s.finished_count / s.book_count) * 100) : 0
  const missingData = missingQuery.data
  const missingBooks = missingData?.missing ?? []

  const handleCheckMissing = () => {
    setTrayOpen(true)
    if (!checked) {
      setChecked(true)
    } else {
      void missingQuery.refetch()
    }
  }

  return (
    <article className="flex flex-col overflow-hidden rounded-xl border border-border bg-surface-raised hover:border-border-strong transition-colors">
      <div className="flex gap-4 p-4">
        <Link
          to={seriesUrl(s.name)}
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
              to={seriesUrl(s.name)}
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
              to={seriesUrl(s.name)}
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
      </div>

      {/* Missing books footer / trigger */}
      <div className="flex items-center justify-between gap-2 border-t border-border bg-surface-sunken/40 px-4 py-2.5">
        {!checked ? (
          <button
            type="button"
            onClick={handleCheckMissing}
            className="inline-flex items-center gap-1.5 text-xs font-medium text-fg-muted hover:text-fg transition-colors cursor-pointer"
          >
            <Sparkles className="h-3.5 w-3.5 text-fg-subtle" />
            Check missing books
          </button>
        ) : missingQuery.isLoading ? (
          <span className="inline-flex items-center gap-1.5 text-xs text-fg-muted">
            <Loader2 className="h-3.5 w-3.5 animate-spin" />
            Checking Hardcover...
          </span>
        ) : missingQuery.isError ? (
          <div className="flex w-full items-center justify-between gap-2">
            <span
              title={missingQuery.error.message}
              className="truncate text-xs text-danger-fg"
            >
              {missingQuery.error.message}
            </span>
            <button
              type="button"
              onClick={handleCheckMissing}
              className="shrink-0 text-xs font-medium text-fg hover:underline cursor-pointer"
            >
              Retry
            </button>
          </div>
        ) : missingData && missingBooks.length === 0 ? (
          <>
            <span className="inline-flex items-center gap-1.5 rounded-full border border-success-border bg-success-soft px-2.5 py-0.5 text-[11px] font-medium text-success-fg">
              <CheckCircle2 className="h-3 w-3 shrink-0" />
              Complete on Hardcover ({missingData.owned_count}/{missingData.total_in_series})
            </span>
            <button
              type="button"
              disabled={missingQuery.isFetching}
              onClick={handleCheckMissing}
              aria-label={`Recheck missing books for ${s.name}`}
              title="Check again"
              className="rounded-md p-1 text-fg-subtle hover:bg-fill-hover hover:text-fg transition-colors cursor-pointer"
            >
              <RefreshCw
                className={`h-3 w-3 ${missingQuery.isFetching ? 'animate-spin' : ''}`}
              />
            </button>
          </>
        ) : missingData ? (
          <>
            <button
              type="button"
              aria-expanded={trayOpen}
              onClick={() => setTrayOpen((prev) => !prev)}
              className="inline-flex items-center gap-1.5 text-xs font-medium text-fg hover:underline cursor-pointer"
            >
              <span className="rounded-full border border-border-strong bg-surface-raised px-2 py-0.5 font-mono text-[11px] tabular-nums">
                {missingBooks.length} missing
              </span>
              <span className="font-mono text-[11px] text-fg-muted tabular-nums">
                ({missingData.owned_count}/{missingData.total_in_series} owned)
              </span>
              <ChevronDown
                className={`h-3.5 w-3.5 text-fg-subtle transition-transform ${
                  trayOpen ? 'rotate-180' : ''
                }`}
              />
            </button>
            <button
              type="button"
              disabled={missingQuery.isFetching}
              onClick={handleCheckMissing}
              aria-label={`Refresh missing books for ${s.name}`}
              title="Refresh"
              className="rounded-md p-1 text-fg-subtle hover:bg-fill-hover hover:text-fg transition-colors cursor-pointer"
            >
              <RefreshCw
                className={`h-3 w-3 ${missingQuery.isFetching ? 'animate-spin' : ''}`}
              />
            </button>
          </>
        ) : null}
      </div>

      {/* Inline Missing Books Tray */}
      {checked && missingData && missingBooks.length > 0 && trayOpen && (
        <ul className="divide-y divide-border border-t border-border bg-surface-sunken/70">
          {missingBooks.map((item) => {
            const authorsText = item.authors.join(', ')
            const query = [item.title, item.authors[0]].filter(Boolean).join(' ')
            return (
              <li
                key={item.hardcover_id}
                className="flex items-center gap-3 px-4 py-3 hover:bg-fill-row-hover transition-colors"
              >
                <BookCover
                  src={item.cover_url || null}
                  title={item.title}
                  author={authorsText}
                  size="xs"
                />

                <div className="min-w-0 flex-1 space-y-0.5">
                  <div className="flex items-baseline gap-1.5">
                    {item.position != null && (
                      <span className="rounded bg-fill-muted px-1.5 py-0.5 font-mono text-[10px] font-medium text-fg-muted tabular-nums shrink-0">
                        {formatSeriesIndex(item.position)}
                      </span>
                    )}
                    <p className="text-xs font-medium text-fg leading-snug line-clamp-2">
                      {item.title}
                    </p>
                  </div>
                  <p className="text-[11px] text-fg-muted truncate">
                    {authorsText || 'Unknown author'}
                    {item.release_year ? (
                      <span className="font-mono text-fg-subtle tabular-nums">
                        {' '}
                        · {item.release_year}
                      </span>
                    ) : null}
                  </p>
                </div>

                <Link
                  to={`/acquire?q=${encodeURIComponent(query)}&hardcover_id=${item.hardcover_id}`}
                  className="inline-flex items-center gap-1 rounded-lg bg-primary px-2.5 py-1.5 text-[11px] font-medium text-primary-fg hover:bg-primary-hover transition-colors shrink-0"
                >
                  <Search className="h-3 w-3" />
                  Search MAM
                </Link>
              </li>
            )
          })}
        </ul>
      )}
    </article>
  )
}
