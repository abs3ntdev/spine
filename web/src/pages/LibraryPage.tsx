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
  Sparkles,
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

const STATUS_OPTIONS = [
  { value: '', label: 'All' },
  { value: 'reading', label: 'Reading' },
  { value: 'unread', label: 'Unread' },
  { value: 'finished', label: 'Finished' },
] as const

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

  const shelfId = searchParams.get('shelf_id') ?? ''
  const seriesFilter = searchParams.get('series') ?? ''
  const statusFilter = searchParams.get('status') ?? ''
  const unmatchedFilter = searchParams.get('unmatched') === 'true'
  const sort = searchParams.get('sort') ?? ''
  const urlQuery = searchParams.get('q') ?? ''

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
      {/* Page Heading */}
      <header className="flex flex-wrap items-end justify-between gap-4 border-b border-rule pb-5">
        <div className="space-y-1">
          <div className="flex items-center gap-2.5 flex-wrap">
            <h1 className="font-serif text-3xl sm:text-4xl font-medium tracking-[-0.02em] text-ink">
              {headingTitle}
            </h1>
            {activeShelf?.is_shared && (
              <span className="inline-flex items-center gap-1 rounded-full bg-gilt-soft px-2.5 py-0.5 text-xs font-medium text-gilt">
                <Users className="h-3 w-3" />
                Shared shelf
              </span>
            )}
            {seriesFilter && (
              <button
                type="button"
                onClick={() => updateParam('series', '')}
                className="inline-flex items-center gap-1 rounded-full border border-rule bg-card px-2.5 py-0.5 text-xs text-ink-muted hover:text-ink cursor-pointer"
              >
                Series filter
                <X className="h-3 w-3" />
              </button>
            )}
          </div>
          <p className="text-sm text-ink-muted">
            <span className="font-mono tabular-nums">{total}</span>{' '}
            {total === 1 ? 'volume' : 'volumes'}
            {activeShelf
              ? ' on this shelf'
              : seriesFilter
                ? ' in this series'
                : unmatchedFilter
                  ? ' without a Hardcover match'
                  : ' cataloged'}
          </p>
        </div>

        {activeShelf && activeShelf.owner_user_id === user.id && (
          <button
            type="button"
            onClick={() => {
              if (window.confirm(`Delete shelf "${activeShelf.name}"? Books remain in your library.`)) {
                deleteShelfMutation.mutate(activeShelf.id)
              }
            }}
            className="inline-flex items-center gap-1.5 rounded-md border border-rule bg-card px-3 py-1.5 text-xs font-medium text-ink-muted hover:border-wax/40 hover:text-wax transition-colors cursor-pointer"
          >
            <Trash2 className="h-3.5 w-3.5" />
            Delete shelf
          </button>
        )}
      </header>

      {/* Continue Reading Horizontal Strip */}
      {showContinueReading && (
        <section className="space-y-3.5">
          <div className="flex items-baseline justify-between">
            <h2 className="font-serif text-xl font-medium text-ink">Continue reading</h2>
            <button
              type="button"
              onClick={() => updateParam('status', 'reading')}
              className="text-xs font-medium text-cloth hover:underline cursor-pointer"
            >
              View all in progress
            </button>
          </div>

          <div className="shelf-scroll flex gap-4 overflow-x-auto pb-3 -mx-1 px-1">
            {continueBooks.map((item) => {
              const pct = normalizePercent(item.reading_progress?.percentage)
              return (
                <Link
                  key={item.book.id}
                  to={`/books/${item.book.id}`}
                  className="group flex w-72 sm:w-80 shrink-0 items-center gap-4 rounded-lg border border-rule bg-card p-3.5 hover:border-rule-strong transition-colors"
                >
                  <BookCover
                    src={item.book.cover_path ? coverUrl(item.book.id, item.book.metadata_rev) : null}
                    title={item.book.title}
                    author={formatAuthors(item.book)}
                    size="sm"
                  />
                  <div className="min-w-0 flex-1 space-y-2">
                    <div>
                      <p className="font-serif text-base font-medium text-ink leading-snug line-clamp-1 group-hover:text-cloth transition-colors">
                        {item.book.title}
                      </p>
                      <p className="text-xs text-ink-muted truncate">{formatAuthors(item.book)}</p>
                    </div>

                    <div className="space-y-1">
                      <div className="flex items-center justify-between text-[11px]">
                        <span className="font-mono font-medium text-cloth tabular-nums">
                          {formatPercent(item.reading_progress?.percentage)}
                        </span>
                        {item.reading_progress?.device && (
                          <span className="inline-flex items-center gap-1 text-ink-faint truncate max-w-[130px]">
                            <Tablet className="h-3 w-3 shrink-0" />
                            <span className="truncate">{item.reading_progress.device}</span>
                          </span>
                        )}
                      </div>
                      <div className="h-1.5 w-full overflow-hidden rounded-full bg-surface">
                        <div
                          className="h-full rounded-full bg-cloth transition-all"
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

      {/* Search, Filters & Controls */}
      <section className="space-y-5">
        <div className="flex flex-col gap-3 md:flex-row md:items-center md:justify-between">
          <div className="relative flex-1 max-w-md">
            <Search className="pointer-events-none absolute left-3 top-1/2 h-4 w-4 -translate-y-1/2 text-ink-faint" />
            <input
              type="text"
              value={searchInput}
              onChange={(e) => setSearchInput(e.target.value)}
              placeholder="Search titles, authors, or series..."
              className="w-full rounded-md border border-rule bg-card py-2 pl-9 pr-8 text-sm text-ink placeholder:text-ink-faint focus:border-cloth focus:outline-none"
            />
            {searchInput && (
              <button
                type="button"
                onClick={() => {
                  setSearchInput('')
                  updateParam('q', '')
                }}
                aria-label="Clear search"
                className="absolute right-2.5 top-1/2 -translate-y-1/2 text-ink-faint hover:text-ink cursor-pointer"
              >
                <X className="h-4 w-4" />
              </button>
            )}
          </div>

          <div className="flex flex-wrap items-center gap-2.5">
            <div className="inline-flex rounded-md border border-rule bg-card p-0.5">
              {STATUS_OPTIONS.map((opt) => {
                const active = statusFilter === opt.value
                return (
                  <button
                    key={opt.label}
                    type="button"
                    onClick={() => updateParam('status', opt.value)}
                    className={`rounded px-2.5 py-1 text-xs font-medium transition-colors cursor-pointer ${
                      active ? 'bg-cloth text-white' : 'text-ink-muted hover:text-ink'
                    }`}
                  >
                    {opt.label}
                  </button>
                )
              })}
            </div>

            <button
              type="button"
              aria-pressed={unmatchedFilter}
              onClick={() => updateParam('unmatched', unmatchedFilter ? '' : 'true')}
              className={`inline-flex items-center gap-1.5 rounded-md border px-3 py-1.5 text-xs font-medium transition-colors cursor-pointer ${
                unmatchedFilter
                  ? 'border-gilt bg-gilt-soft text-gilt'
                  : 'border-rule bg-card text-ink-muted hover:border-rule-strong hover:text-ink'
              }`}
            >
              <Sparkles className="h-3.5 w-3.5" />
              No Hardcover Match
            </button>

            <select
              aria-label="Sort books"
              value={sort}
              onChange={(e) => updateParam('sort', e.target.value)}
              className="rounded-md border border-rule bg-card px-3 py-1.5 text-xs font-medium text-ink focus:border-cloth focus:outline-none"
            >
              {SORT_OPTIONS.map((opt) => (
                <option key={opt.value} value={opt.value}>
                  {opt.label}
                </option>
              ))}
            </select>

            <div className="inline-flex rounded-md border border-rule bg-card p-0.5">
              <button
                type="button"
                onClick={() => toggleView('grid')}
                aria-label="Grid view"
                className={`rounded p-1.5 transition-colors cursor-pointer ${
                  viewMode === 'grid' ? 'bg-surface text-ink' : 'text-ink-faint hover:text-ink'
                }`}
              >
                <LayoutGrid className="h-4 w-4" />
              </button>
              <button
                type="button"
                onClick={() => toggleView('list')}
                aria-label="List view"
                className={`rounded p-1.5 transition-colors cursor-pointer ${
                  viewMode === 'list' ? 'bg-surface text-ink' : 'text-ink-faint hover:text-ink'
                }`}
              >
                <List className="h-4 w-4" />
              </button>
            </div>
          </div>
        </div>

        {/* Catalog Grid or List */}
        {booksQuery.isLoading ? (
          <div className="flex items-center justify-center py-20 text-sm text-ink-muted gap-2">
            <Loader2 className="h-4 w-4 animate-spin" />
            Loading catalog...
          </div>
        ) : booksQuery.isError ? (
          <div className="rounded-lg border border-wax/30 bg-wax-soft p-5 text-sm text-wax">
            Could not load books: {booksQuery.error.message}
          </div>
        ) : books.length === 0 ? (
          <div className="rounded-lg border border-dashed border-rule-strong bg-surface/40 px-6 py-16 text-center space-y-4">
            <div className="mx-auto flex h-12 w-12 items-center justify-center rounded-full bg-card border border-rule text-ink-muted">
              <BookOpen className="h-5 w-5" />
            </div>
            <div className="space-y-1 max-w-sm mx-auto">
              <h3 className="font-serif text-xl font-medium text-ink">
                {urlQuery || statusFilter || shelfId || seriesFilter || unmatchedFilter
                  ? 'No matching books'
                  : 'Your shelves are empty'}
              </h3>
              <p className="text-sm text-ink-muted">
                {urlQuery || statusFilter || shelfId || seriesFilter || unmatchedFilter
                  ? 'Try clearing a filter or searching by another title or author.'
                  : 'Upload an EPUB file, import an existing folder in Settings, or search MAM in Acquire.'}
              </p>
            </div>
            <div className="flex flex-wrap items-center justify-center gap-2.5 pt-1">
              {(urlQuery || statusFilter || shelfId || seriesFilter || unmatchedFilter) && (
                <button
                  type="button"
                  onClick={() => navigate('/')}
                  className="rounded-md border border-rule bg-card px-3.5 py-2 text-xs font-medium text-ink hover:bg-surface cursor-pointer"
                >
                  Reset filters
                </button>
              )}
              <button
                type="button"
                onClick={() => setUploadOpen(true)}
                className="inline-flex items-center gap-1.5 rounded-md bg-cloth px-3.5 py-2 text-xs font-medium text-white hover:bg-cloth-hover cursor-pointer"
              >
                <Upload className="h-3.5 w-3.5" />
                Upload EPUB
              </button>
            </div>
          </div>
        ) : viewMode === 'grid' ? (
          <div className="grid grid-cols-2 sm:grid-cols-3 md:grid-cols-4 xl:grid-cols-5 gap-x-6 gap-y-9">
            {books.map((item) => (
              <BookGridCard
                key={item.book.id}
                detail={item}
                onMarkRead={() => markReadMutation.mutate(item.book.id)}
              />
            ))}
          </div>
        ) : (
          <div className="divide-y divide-rule rounded-lg border border-rule bg-card overflow-hidden">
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
        <Link to={`/books/${book.id}`} className="block focus:outline-none">
          <BookCover
            src={book.cover_path ? coverUrl(book.id, book.metadata_rev) : null}
            title={book.title}
            author={formatAuthors(book)}
            size="md"
          />
        </Link>

        {/* Series pill */}
        {book.series_name && (
          <Link
            to={`/?series=${encodeURIComponent(book.series_name)}`}
            title={`${book.series_name} ${formatSeriesIndex(book.series_index)}`}
            className="absolute top-2 left-2 max-w-[85%] truncate rounded bg-paper/92 dark:bg-card/92 px-2 py-0.5 text-[11px] font-medium text-ink shadow-sm border border-rule/70 hover:border-cloth transition-colors"
          >
            {book.series_name}
            {book.series_index != null ? ` ${formatSeriesIndex(book.series_index)}` : ''}
          </Link>
        )}

        {/* Finished seal */}
        {isFinished && (
          <span
            title="Finished"
            className="absolute top-2 right-2 flex h-6 w-6 items-center justify-center rounded-full bg-cloth text-white shadow-sm"
          >
            <Check className="h-3.5 w-3.5" />
          </span>
        )}

        {/* Hover quick-actions */}
        <div className="pointer-events-none absolute inset-x-2 bottom-2.5 flex items-center justify-between gap-1.5 opacity-0 group-hover:opacity-100 focus-within:opacity-100 transition-opacity">
          <a
            href={downloadBookUrl(book.id, 'standard')}
            title="Download EPUB"
            className="pointer-events-auto inline-flex items-center gap-1 rounded bg-paper/95 dark:bg-card/95 px-2 py-1 text-[11px] font-medium text-ink shadow-sm border border-rule hover:border-cloth"
          >
            <Download className="h-3 w-3" />
            EPUB
          </a>
          {!isFinished && (
            <button
              type="button"
              onClick={onMarkRead}
              title="Mark as read"
              className="pointer-events-auto inline-flex items-center gap-1 rounded bg-cloth/95 px-2 py-1 text-[11px] font-medium text-white shadow-sm hover:bg-cloth cursor-pointer"
            >
              <Check className="h-3 w-3" />
              Mark read
            </button>
          )}
        </div>

        {/* Thin reading progress bar along bottom edge */}
        {(isReading || (pct > 0 && !isFinished)) && (
          <div className="absolute inset-x-0 bottom-0 h-1 bg-black/25 rounded-b-[4px] overflow-hidden">
            <div className="h-full bg-gilt" style={{ width: `${Math.max(pct, 3)}%` }} />
          </div>
        )}
      </div>

      <div className="mt-3 space-y-0.5">
        <Link
          to={`/books/${book.id}`}
          className="font-serif text-[15px] font-medium leading-snug text-ink line-clamp-2 hover:text-cloth transition-colors"
        >
          {book.title}
        </Link>
        <p className="text-xs text-ink-muted truncate">{formatAuthors(book)}</p>
        {(isReading || isFinished) && (
          <p className="pt-0.5 font-mono text-[11px] text-ink-faint tabular-nums">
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
    <div className="flex items-center gap-4 px-4 py-3 hover:bg-surface/45 transition-colors">
      <Link to={`/books/${book.id}`} className="shrink-0">
        <BookCover
          src={book.cover_path ? coverUrl(book.id, book.metadata_rev) : null}
          title={book.title}
          author={formatAuthors(book)}
          size="xs"
        />
      </Link>

      <div className="min-w-0 flex-1">
        <div className="flex items-baseline gap-2 flex-wrap">
          <Link
            to={`/books/${book.id}`}
            className="font-serif text-base font-medium text-ink hover:text-cloth truncate"
          >
            {book.title}
          </Link>
          {book.series_name && (
            <Link
              to={`/?series=${encodeURIComponent(book.series_name)}`}
              className="text-xs text-gilt hover:underline"
            >
              {book.series_name} {formatSeriesIndex(book.series_index)}
            </Link>
          )}
        </div>
        <p className="text-xs text-ink-muted truncate">
          {formatAuthors(book)}
          {book.published_year ? ` · ${book.published_year}` : ''}
          {book.page_count ? ` · ${book.page_count} pages` : ''}
        </p>
      </div>

      <div className="hidden sm:flex items-center gap-3 w-36 shrink-0">
        <div className="flex-1 h-1.5 rounded-full bg-surface overflow-hidden">
          <div
            className={`h-full rounded-full ${isFinished ? 'bg-cloth' : 'bg-gilt'}`}
            style={{ width: `${isFinished ? 100 : pct}%` }}
          />
        </div>
        <span className="font-mono text-xs text-ink-muted w-11 text-right tabular-nums">
          {formatPercent(progress?.percentage)}
        </span>
      </div>

      <span className="hidden md:block text-xs text-ink-faint w-20 text-right shrink-0">
        {formatRelativeTime(progress?.updated_at ?? book.created_at)}
      </span>

      <div className="flex items-center gap-1.5 shrink-0">
        {!isFinished && (
          <button
            type="button"
            onClick={onMarkRead}
            title="Mark as read"
            className="rounded-md border border-rule bg-paper p-1.5 text-ink-muted hover:border-cloth hover:text-cloth cursor-pointer"
          >
            <Check className="h-3.5 w-3.5" />
          </button>
        )}
        <a
          href={downloadBookUrl(book.id, 'standard')}
          title="Download EPUB"
          className="rounded-md border border-rule bg-paper p-1.5 text-ink-muted hover:border-cloth hover:text-cloth"
        >
          <Download className="h-3.5 w-3.5" />
        </a>
      </div>
    </div>
  )
}
