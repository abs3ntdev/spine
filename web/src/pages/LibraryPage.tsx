import { useEffect, useState } from 'react'
import { Link, useNavigate, useSearchParams } from 'react-router'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  BookOpen,
  Check,
  Download,
  LayoutGrid,
  List,
  Loader2,
  Search,
  Tablet,
  Trash2,
  Upload,
  Users,
  X,
} from 'lucide-react'
import { BookCover } from '../components/BookCover'
import { UploadModal } from '../components/UploadModal'
import { api } from '../lib/api'
import {
  coverUrl,
  downloadBookUrl,
  formatAuthors,
  formatPercent,
  formatRelativeTime,
  formatSeriesIndex,
  normalizePercent,
} from '../lib/format'
import type { BookDetail, User } from '../lib/types'

interface LibraryPageProps {
  user: User
}

type SegmentTab = 'all' | 'reading' | 'unread' | 'finished' | 'unmatched'

const SEGMENT_TABS: { value: SegmentTab; label: string }[] = [
  { value: 'all', label: 'All' },
  { value: 'reading', label: 'Reading' },
  { value: 'unread', label: 'Unread' },
  { value: 'finished', label: 'Finished' },
  { value: 'unmatched', label: 'Unmatched' },
]

const SORT_OPTIONS = [
  { value: '', label: 'Recently added' },
  { value: 'progress', label: 'Recently read' },
  { value: 'title', label: 'Title A–Z' },
  { value: 'author', label: 'Author A–Z' },
  { value: 'series', label: 'Series order' },
] as const

export function LibraryPage({ user }: LibraryPageProps) {
  const navigate = useNavigate()
  const qc = useQueryClient()
  const [searchParams, setSearchParams] = useSearchParams()

  const shelfId = searchParams.get('shelf_id') ?? searchParams.get('shelf') ?? ''
  const seriesFilter = searchParams.get('series') ?? ''
  const statusFilter = searchParams.get('status') ?? ''
  const unmatchedFilter = searchParams.get('unmatched') === 'true'
  const sort = searchParams.get('sort') ?? ''
  const urlQuery = searchParams.get('q') ?? ''

  const activeSegment: SegmentTab = unmatchedFilter
    ? 'unmatched'
    : statusFilter === 'reading' || statusFilter === 'unread' || statusFilter === 'finished'
      ? statusFilter
      : 'all'

  const [searchInput, setSearchInput] = useState(urlQuery)
  const [viewMode, setViewMode] = useState<'grid' | 'list'>(() => {
    try {
      return localStorage.getItem('spine-library-view') === 'list' ? 'list' : 'grid'
    } catch {
      return 'grid'
    }
  })
  const [uploadOpen, setUploadOpen] = useState(false)

  useEffect(() => {
    setSearchInput(urlQuery)
  }, [urlQuery])

  useEffect(() => {
    const timer = window.setTimeout(() => {
      if (searchInput.trim() !== urlQuery) {
        updateParam('q', searchInput.trim())
      }
    }, 220)
    return () => window.clearTimeout(timer)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [searchInput])

  const updateParam = (key: string, value: string) => {
    const next = new URLSearchParams(searchParams)
    if (value) {
      next.set(key, value)
    } else {
      next.delete(key)
    }
    setSearchParams(next, { replace: true })
  }

  const selectSegment = (seg: SegmentTab) => {
    const next = new URLSearchParams(searchParams)
    if (seg === 'unmatched') {
      next.delete('status')
      next.set('unmatched', 'true')
    } else {
      next.delete('unmatched')
      if (seg === 'all') {
        next.delete('status')
      } else {
        next.set('status', seg)
      }
    }
    setSearchParams(next, { replace: true })
  }

  const toggleView = (mode: 'grid' | 'list') => {
    setViewMode(mode)
    try {
      localStorage.setItem('spine-library-view', mode)
    } catch {
      // ignore
    }
  }

  const shelvesQuery = useQuery({
    queryKey: ['shelves'],
    queryFn: api.listShelves,
  })
  const shelves = shelvesQuery.data ?? []
  const activeShelf = shelves.find((s) => s.id === shelfId)

  const readingQuery = useQuery({
    queryKey: ['books', 'continue-reading'],
    queryFn: () => api.listBooks({ status: 'reading', sort: 'progress', limit: 12 }),
    enabled: !shelfId && !seriesFilter && !urlQuery && !statusFilter && !unmatchedFilter,
  })

  const booksQuery = useQuery({
    queryKey: ['books', { q: urlQuery, shelfId, seriesFilter, statusFilter, unmatchedFilter, sort }],
    queryFn: () =>
      api.listBooks({
        q: urlQuery || undefined,
        shelf_id: shelfId || undefined,
        series: seriesFilter || undefined,
        status: statusFilter || undefined,
        unmatched: unmatchedFilter || undefined,
        sort,
        limit: 120,
      }),
  })

  const markReadMutation = useMutation({
    mutationFn: (bookId: string) =>
      api.updateProgress(bookId, { percentage: 1, status: 'finished', force: true }),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['books'] })
      void qc.invalidateQueries({ queryKey: ['series'] })
      void qc.invalidateQueries({ queryKey: ['reading-log'] })
    },
  })

  const deleteShelfMutation = useMutation({
    mutationFn: (id: string) => api.deleteShelf(id),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['shelves'] })
      navigate('/', { replace: true })
    },
  })

  const continueBooks = readingQuery.data?.books ?? []
  const books = booksQuery.data?.books ?? []
  const total = booksQuery.data?.total ?? books.length
  const showContinueReading =
    !shelfId &&
    !seriesFilter &&
    !urlQuery &&
    !statusFilter &&
    !unmatchedFilter &&
    continueBooks.length > 0

  const headingTitle = activeShelf
    ? activeShelf.name
    : seriesFilter
      ? seriesFilter
      : 'Library'

  return (
    <div className="space-y-8">
      {/* Pocket ID PageHeader */}
      <header className="flex flex-wrap items-end justify-between gap-4 border-b border-border pb-5">
        <div className="space-y-1">
          <div className="flex items-center gap-2.5 flex-wrap">
            <h1 className="font-display text-3xl sm:text-[34px] tracking-[-0.02em] text-fg leading-tight">
              {headingTitle}
            </h1>
            <span className="rounded-md bg-fill-muted px-2 py-0.5 font-mono text-xs text-fg-muted tabular-nums">
              {total}
            </span>
            {activeShelf?.is_shared && (
              <span className="inline-flex items-center gap-1 rounded-full border border-border bg-surface-sunken px-2.5 py-0.5 text-xs font-medium text-fg-muted">
                <Users className="h-3 w-3" />
                Shared shelf
              </span>
            )}
            {seriesFilter && (
              <button
                type="button"
                onClick={() => updateParam('series', '')}
                className="inline-flex items-center gap-1 rounded-full border border-border bg-surface-raised px-2.5 py-0.5 text-xs text-fg-muted hover:text-fg cursor-pointer"
              >
                Series filter
                <X className="h-3 w-3" />
              </button>
            )}
          </div>
          <p className="text-sm text-fg-muted">
            {activeShelf
              ? `${total} ${total === 1 ? 'volume' : 'volumes'} on this shelf`
              : seriesFilter
                ? `${total} ${total === 1 ? 'volume' : 'volumes'} in this series`
                : unmatchedFilter
                  ? `${total} ${total === 1 ? 'volume' : 'volumes'} without a Hardcover match`
                  : `${total} ${total === 1 ? 'volume' : 'volumes'} in your catalog`}
          </p>
        </div>

        <div className="flex items-center gap-2">
          {activeShelf && activeShelf.owner_user_id === user.id && (
            <button
              type="button"
              onClick={() => {
                if (
                  window.confirm(
                    `Delete shelf "${activeShelf.name}"? Books remain in your library.`,
                  )
                ) {
                  deleteShelfMutation.mutate(activeShelf.id)
                }
              }}
              className="inline-flex items-center gap-1.5 rounded-lg border border-border bg-surface-raised px-3 py-2 text-xs font-medium text-fg-muted hover:border-danger-border hover:bg-danger-soft hover:text-danger-fg transition-colors cursor-pointer"
            >
              <Trash2 className="h-3.5 w-3.5" />
              Delete shelf
            </button>
          )}
          <button
            type="button"
            onClick={() => setUploadOpen(true)}
            className="inline-flex items-center gap-2 rounded-lg bg-primary px-3.5 py-2 text-sm font-medium text-primary-fg hover:bg-primary-hover transition-colors cursor-pointer"
          >
            <Upload className="h-4 w-4" />
            Upload EPUB
          </button>
        </div>
      </header>

      {/* Continue Reading Strip */}
      {showContinueReading && (
        <section className="space-y-3">
          <div className="flex items-baseline justify-between">
            <h2 className="font-display text-lg text-fg">Continue reading</h2>
            <button
              type="button"
              onClick={() => selectSegment('reading')}
              className="text-xs font-medium text-fg-muted hover:text-fg transition-colors cursor-pointer"
            >
              View all in progress
            </button>
          </div>

          <div className="shelf-scroll flex gap-3.5 overflow-x-auto pb-2 -mx-1 px-1">
            {continueBooks.map((item) => {
              const pct = normalizePercent(item.reading_progress?.percentage)
              return (
                <Link
                  key={item.book.id}
                  to={`/books/${item.book.id}`}
                  className="group flex w-72 sm:w-80 shrink-0 items-center gap-3.5 rounded-xl border border-border bg-surface-raised p-3 hover:border-border-strong transition-colors"
                >
                  <BookCover
                    src={
                      item.book.cover_path
                        ? coverUrl(item.book.id, item.book.metadata_rev, item.book.updated_at)
                        : null
                    }
                    title={item.book.title}
                    author={formatAuthors(item.book)}
                    size="sm"
                  />
                  <div className="min-w-0 flex-1 space-y-2">
                    <div>
                      <p className="text-sm font-semibold text-fg leading-snug line-clamp-1 group-hover:underline">
                        {item.book.title}
                      </p>
                      <p className="text-xs text-fg-muted truncate">{formatAuthors(item.book)}</p>
                    </div>

                    <div className="space-y-1.5">
                      <div className="flex items-center justify-between text-[11px]">
                        <span className="font-mono font-medium text-fg tabular-nums">
                          {formatPercent(item.reading_progress?.percentage)}
                        </span>
                        {item.reading_progress?.device && (
                          <span className="inline-flex items-center gap-1 text-fg-subtle truncate max-w-[135px]">
                            <Tablet className="h-3 w-3 shrink-0" />
                            <span className="truncate">{item.reading_progress.device}</span>
                          </span>
                        )}
                      </div>
                      <div className="h-1 w-full overflow-hidden rounded-full bg-fill-muted">
                        <div
                          className="h-full rounded-full bg-fg transition-all"
                          style={{ width: `${Math.max(pct, 2)}%` }}
                        />
                      </div>
                    </div>
                  </div>
                </Link>
              )
            })}
          </div>
        </section>
      )}

      {/* Compact Filter Bar */}
      <section className="space-y-6">
        <div className="flex flex-col gap-3 lg:flex-row lg:items-center lg:justify-between">
          <div className="inline-flex flex-wrap rounded-lg border border-border bg-surface-sunken p-0.5 self-start">
            {SEGMENT_TABS.map((opt) => {
              const active = activeSegment === opt.value
              return (
                <button
                  key={opt.value}
                  type="button"
                  onClick={() => selectSegment(opt.value)}
                  className={`rounded-md px-3 py-1 text-xs font-medium transition-colors cursor-pointer ${
                    active
                      ? 'bg-surface-raised text-fg shadow-xs ring-1 ring-border'
                      : 'text-fg-muted hover:text-fg'
                  }`}
                >
                  {opt.label}
                </button>
              )
            })}
          </div>

          <div className="flex flex-wrap items-center gap-2">
            <div className="relative flex-1 min-w-[200px] sm:w-64 sm:flex-none">
              <Search className="pointer-events-none absolute left-3 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-fg-subtle" />
              <input
                type="text"
                value={searchInput}
                onChange={(e) => setSearchInput(e.target.value)}
                placeholder="Filter titles, authors, series..."
                className="w-full rounded-lg border border-border bg-surface py-1.5 pl-8 pr-8 text-xs text-fg placeholder:text-fg-subtle focus:border-border-strong focus:outline-none"
              />
              {searchInput && (
                <button
                  type="button"
                  onClick={() => {
                    setSearchInput('')
                    updateParam('q', '')
                  }}
                  aria-label="Clear search"
                  className="absolute right-2.5 top-1/2 -translate-y-1/2 text-fg-subtle hover:text-fg cursor-pointer"
                >
                  <X className="h-3.5 w-3.5" />
                </button>
              )}
            </div>

            <select
              aria-label="Sort books"
              value={sort}
              onChange={(e) => updateParam('sort', e.target.value)}
              className="rounded-lg border border-border bg-surface px-2.5 py-1.5 text-xs font-medium text-fg focus:border-border-strong focus:outline-none"
            >
              {SORT_OPTIONS.map((opt) => (
                <option key={opt.value} value={opt.value}>
                  {opt.label}
                </option>
              ))}
            </select>

            <div className="inline-flex rounded-lg border border-border bg-surface-sunken p-0.5">
              <button
                type="button"
                onClick={() => toggleView('grid')}
                aria-label="Grid view"
                className={`rounded-md p-1.5 transition-colors cursor-pointer ${
                  viewMode === 'grid'
                    ? 'bg-surface-raised text-fg shadow-xs ring-1 ring-border'
                    : 'text-fg-subtle hover:text-fg'
                }`}
              >
                <LayoutGrid className="h-3.5 w-3.5" />
              </button>
              <button
                type="button"
                onClick={() => toggleView('list')}
                aria-label="List view"
                className={`rounded-md p-1.5 transition-colors cursor-pointer ${
                  viewMode === 'list'
                    ? 'bg-surface-raised text-fg shadow-xs ring-1 ring-border'
                    : 'text-fg-subtle hover:text-fg'
                }`}
              >
                <List className="h-3.5 w-3.5" />
              </button>
            </div>
          </div>
        </div>

        {/* Catalog Grid or List */}
        {booksQuery.isLoading ? (
          <div className="flex items-center justify-center py-20 text-sm text-fg-muted gap-2">
            <Loader2 className="h-4 w-4 animate-spin" />
            Loading catalog...
          </div>
        ) : booksQuery.isError ? (
          <div className="rounded-xl border border-danger-border bg-danger-soft p-5 text-sm text-danger-fg">
            Could not load books: {booksQuery.error.message}
          </div>
        ) : books.length === 0 ? (
          <div className="rounded-xl border border-dashed border-border bg-surface-sunken/50 px-6 py-16 text-center space-y-4">
            <div className="mx-auto flex h-11 w-11 items-center justify-center rounded-full border border-border bg-surface-raised text-fg-muted">
              <BookOpen className="h-5 w-5" />
            </div>
            <div className="space-y-1 max-w-sm mx-auto">
              <h3 className="font-display text-xl text-fg">
                {urlQuery || statusFilter || shelfId || seriesFilter || unmatchedFilter
                  ? 'No matching books'
                  : 'Your library is empty'}
              </h3>
              <p className="text-sm text-fg-muted">
                {urlQuery || statusFilter || shelfId || seriesFilter || unmatchedFilter
                  ? 'Try clearing a filter or searching by another title or author.'
                  : 'Upload an EPUB file, import an existing folder in Settings, or search in Acquire.'}
              </p>
            </div>
            <div className="flex flex-wrap items-center justify-center gap-2.5 pt-1">
              {(urlQuery || statusFilter || shelfId || seriesFilter || unmatchedFilter) && (
                <button
                  type="button"
                  onClick={() => navigate('/')}
                  className="rounded-lg border border-border bg-surface-raised px-3.5 py-2 text-xs font-medium text-fg hover:bg-fill-hover cursor-pointer"
                >
                  Reset filters
                </button>
              )}
              <button
                type="button"
                onClick={() => setUploadOpen(true)}
                className="inline-flex items-center gap-1.5 rounded-lg bg-primary px-3.5 py-2 text-xs font-medium text-primary-fg hover:bg-primary-hover cursor-pointer"
              >
                <Upload className="h-3.5 w-3.5" />
                Upload EPUB
              </button>
            </div>
          </div>
        ) : viewMode === 'grid' ? (
          <div className="grid grid-cols-2 sm:grid-cols-3 md:grid-cols-4 xl:grid-cols-5 gap-x-5 gap-y-8">
            {books.map((item) => (
              <BookGridCard
                key={item.book.id}
                detail={item}
                onMarkRead={() => markReadMutation.mutate(item.book.id)}
              />
            ))}
          </div>
        ) : (
          <div className="divide-y divide-border rounded-xl border border-border bg-surface-raised overflow-hidden">
            {books.map((item) => (
              <BookListRow
                key={item.book.id}
                detail={item}
                onMarkRead={() => markReadMutation.mutate(item.book.id)}
              />
            ))}
          </div>
        )}
      </section>

      <UploadModal
        open={uploadOpen}
        onClose={() => setUploadOpen(false)}
        shelves={shelves}
        defaultShelfId={shelfId}
      />
    </div>
  )
}

function BookGridCard({ detail, onMarkRead }: { detail: BookDetail; onMarkRead: () => void }) {
  const { book, reading_progress: progress } = detail
  const pct = normalizePercent(progress?.percentage)
  const isFinished = progress?.status === 'finished'
  const isReading = progress?.status === 'reading'

  return (
    <article className="group flex flex-col">
      <div className="relative">
        <Link
          to={`/books/${book.id}`}
          className="block rounded-[6px] focus:outline-none focus:ring-2 focus:ring-primary/30"
        >
          <BookCover
            src={
              book.cover_path ? coverUrl(book.id, book.metadata_rev, book.updated_at) : null
            }
            title={book.title}
            author={formatAuthors(book)}
            size="md"
            className="transition-transform duration-200 group-hover:-translate-y-0.5"
          />
        </Link>

        {/* Series pill */}
        {book.series_name && (
          <Link
            to={`/?series=${encodeURIComponent(book.series_name)}`}
            title={`${book.series_name} ${formatSeriesIndex(book.series_index)}`}
            className="absolute top-2 left-2 max-w-[82%] truncate rounded-md border border-border bg-surface-raised/92 px-2 py-0.5 text-[11px] font-medium text-fg backdrop-blur-xs hover:border-border-strong transition-colors"
          >
            {book.series_name}
            {book.series_index != null ? ` ${formatSeriesIndex(book.series_index)}` : ''}
          </Link>
        )}

        {/* Finished indicator */}
        {isFinished && (
          <span
            title="Finished"
            className="absolute top-2 right-2 flex h-5 w-5 items-center justify-center rounded-full bg-success-solid text-white shadow-xs"
          >
            <Check className="h-3 w-3" />
          </span>
        )}

        {/* Hover quick-actions */}
        <div className="pointer-events-none absolute inset-x-2 bottom-2.5 flex items-center justify-between gap-1.5 opacity-0 group-hover:opacity-100 focus-within:opacity-100 transition-opacity">
          <a
            href={downloadBookUrl(book.id, 'standard')}
            title="Download EPUB"
            className="pointer-events-auto inline-flex items-center gap-1 rounded-md border border-border bg-surface-raised/95 px-2 py-1 text-[11px] font-medium text-fg backdrop-blur-xs hover:bg-fill-hover"
          >
            <Download className="h-3 w-3" />
            EPUB
          </a>
          {!isFinished && (
            <button
              type="button"
              onClick={onMarkRead}
              title="Mark as read"
              className="pointer-events-auto inline-flex items-center gap-1 rounded-md bg-primary px-2 py-1 text-[11px] font-medium text-primary-fg hover:bg-primary-hover cursor-pointer"
            >
              <Check className="h-3 w-3" />
              Mark read
            </button>
          )}
        </div>

        {/* Discreet reading progress bar along bottom edge */}
        {(isReading || (pct > 0 && !isFinished)) && (
          <div className="absolute inset-x-0 bottom-0 h-1 bg-black/30 rounded-b-[6px] overflow-hidden">
            <div className="h-full bg-white" style={{ width: `${Math.max(pct, 3)}%` }} />
          </div>
        )}
      </div>

      <div className="mt-2.5 space-y-0.5">
        <Link
          to={`/books/${book.id}`}
          className="text-sm font-medium leading-snug text-fg line-clamp-2 hover:underline"
        >
          {book.title}
        </Link>
        <p className="text-xs text-fg-muted truncate">{formatAuthors(book)}</p>
        {(isReading || isFinished) && (
          <p className="pt-0.5 font-mono text-[11px] text-fg-subtle tabular-nums">
            {isFinished ? 'Finished' : formatPercent(progress?.percentage)}
            {progress?.device ? ` · ${progress.device}` : ''}
          </p>
        )}
      </div>
    </article>
  )
}

function BookListRow({ detail, onMarkRead }: { detail: BookDetail; onMarkRead: () => void }) {
  const { book, reading_progress: progress } = detail
  const isFinished = progress?.status === 'finished'
  const pct = normalizePercent(progress?.percentage)

  return (
    <div className="flex items-center gap-4 px-4 py-3 hover:bg-fill-row-hover transition-colors">
      <Link to={`/books/${book.id}`} className="shrink-0">
        <BookCover
          src={book.cover_path ? coverUrl(book.id, book.metadata_rev, book.updated_at) : null}
          title={book.title}
          author={formatAuthors(book)}
          size="xs"
        />
      </Link>

      <div className="min-w-0 flex-1">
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
              className="text-xs text-fg-muted hover:text-fg hover:underline"
            >
              {book.series_name} {formatSeriesIndex(book.series_index)}
            </Link>
          )}
        </div>
        <p className="text-xs text-fg-muted truncate">
          {formatAuthors(book)}
          {book.published_year ? ` · ${book.published_year}` : ''}
          {book.page_count ? ` · ${book.page_count} pages` : ''}
        </p>
      </div>

      <div className="hidden sm:flex items-center gap-3 w-36 shrink-0">
        <div className="flex-1 h-1 rounded-full bg-fill-muted overflow-hidden">
          <div
            className={`h-full rounded-full ${isFinished ? 'bg-success-solid' : 'bg-fg'}`}
            style={{ width: `${isFinished ? 100 : pct}%` }}
          />
        </div>
        <span className="font-mono text-xs text-fg-muted w-11 text-right tabular-nums">
          {formatPercent(progress?.percentage)}
        </span>
      </div>

      <span className="hidden md:block font-mono text-xs text-fg-subtle w-20 text-right shrink-0 tabular-nums">
        {formatRelativeTime(progress?.updated_at ?? book.created_at)}
      </span>

      <div className="flex items-center gap-1.5 shrink-0">
        {!isFinished && (
          <button
            type="button"
            onClick={onMarkRead}
            title="Mark as read"
            className="rounded-lg border border-border bg-surface p-1.5 text-fg-muted hover:border-border-strong hover:text-fg cursor-pointer"
          >
            <Check className="h-3.5 w-3.5" />
          </button>
        )}
        <a
          href={downloadBookUrl(book.id, 'standard')}
          title="Download EPUB"
          className="rounded-lg border border-border bg-surface p-1.5 text-fg-muted hover:border-border-strong hover:text-fg"
        >
          <Download className="h-3.5 w-3.5" />
        </a>
      </div>
    </div>
  )
}
