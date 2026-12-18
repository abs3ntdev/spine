import { useEffect, useRef, useState } from 'react'
import { Link, useNavigate, useSearchParams } from 'react-router'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  BookMarked,
  BookOpen,
  Check,
  CheckCircle2,
  CheckSquare,
  ChevronDown,
  ChevronLeft,
  ChevronRight,
  Download,
  FolderMinus,
  FolderPlus,
  LayoutGrid,
  List,
  Loader2,
  MoreHorizontal,
  Search,
  Tablet,
  Trash2,
  Upload,
  Users,
  X,
} from 'lucide-react'
import { BookCover } from '../components/BookCover'
import { Modal } from '../components/Modal'
import { UploadModal } from '../components/UploadModal'
import { api } from '../lib/api'
import { forgetBooks, invalidateBooks } from '../lib/bookCache'
import {
  coverUrl,
  downloadBookUrl,
  formatAuthors,
  formatPercent,
  formatRelativeTime,
  formatSeriesIndex,
  normalizePercent,
} from '../lib/format'
import { displaySeries, seriesUrl } from '../lib/series'
import type { BookDetail, BulkBooksRequest, ProgressStatus, Shelf, User } from '../lib/types'

interface LibraryPageProps {
  user: User
}

type SegmentTab = 'all' | 'reading' | 'unread' | 'finished' | 'unmatched'

const PAGE_SIZE = 48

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

const STATUS_OPTIONS: { value: ProgressStatus; label: string }[] = [
  { value: 'unread', label: 'Unread' },
  { value: 'reading', label: 'Reading' },
  { value: 'finished', label: 'Finished' },
]

export function LibraryPage({ user }: LibraryPageProps) {
  const navigate = useNavigate()
  const qc = useQueryClient()
  const [searchParams, setSearchParams] = useSearchParams()

  const shelfId = searchParams.get('shelf_id') ?? searchParams.get('shelf') ?? ''
  const seriesFilter = searchParams.get('series') ?? ''
  const statusFilter = searchParams.get('status') ?? ''
  const unmatchedFilter = searchParams.get('unmatched') === 'true'
  const sort = searchParams.get('sort') ?? (seriesFilter ? 'series' : '')
  const urlQuery = searchParams.get('q') ?? ''
  const rawPage = Number.parseInt(searchParams.get('page') ?? '1', 10)
  const page = Number.isFinite(rawPage) && rawPage >= 1 ? rawPage : 1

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

  // Select mode & bulk actions state
  const [selectMode, setSelectMode] = useState(false)
  const [selectedIds, setSelectedIds] = useState<Set<string>>(() => new Set())
  const [openCardMenuId, setOpenCardMenuId] = useState<string | null>(null)
  const [openBulkMenu, setOpenBulkMenu] = useState<'add' | 'remove' | 'status' | null>(null)
  const [bulkDeleteOpen, setBulkDeleteOpen] = useState(false)
  const [feedbackMessage, setFeedbackMessage] = useState<string | null>(null)
  const [feedbackError, setFeedbackError] = useState<string | null>(null)
  const feedbackTimerRef = useRef<number | null>(null)

  const showFeedback = (msg: string) => {
    setFeedbackError(null)
    setFeedbackMessage(msg)
    if (feedbackTimerRef.current) {
      window.clearTimeout(feedbackTimerRef.current)
    }
    feedbackTimerRef.current = window.setTimeout(() => {
      setFeedbackMessage(null)
    }, 3500)
  }

  useEffect(() => {
    return () => {
      if (feedbackTimerRef.current) {
        window.clearTimeout(feedbackTimerRef.current)
      }
    }
  }, [])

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

  // Escape exits select mode / clears selection / closes menus
  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key !== 'Escape' || document.querySelector('dialog[open]')) return
      if (bulkDeleteOpen) return
      if (openCardMenuId) {
        setOpenCardMenuId(null)
        return
      }
      if (openBulkMenu) {
        setOpenBulkMenu(null)
        return
      }
      if (selectMode || selectedIds.size > 0) {
        setSelectMode(false)
        setSelectedIds(new Set())
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [bulkDeleteOpen, openCardMenuId, openBulkMenu, selectMode, selectedIds.size])

  // Close menus on outside click
  useEffect(() => {
    if (!openCardMenuId && !openBulkMenu) return
    const onMouseDown = (e: MouseEvent) => {
      const target = e.target as HTMLElement | null
      if (openCardMenuId && !target?.closest('[data-card-menu]')) {
        setOpenCardMenuId(null)
      }
      if (openBulkMenu && !target?.closest('[data-bulk-menu]')) {
        setOpenBulkMenu(null)
      }
    }
    document.addEventListener('mousedown', onMouseDown)
    return () => document.removeEventListener('mousedown', onMouseDown)
  }, [openCardMenuId, openBulkMenu])

  // Reset open card menu when filter/page changes
  useEffect(() => {
    setOpenCardMenuId(null)
    setOpenBulkMenu(null)
  }, [urlQuery, shelfId, seriesFilter, statusFilter, unmatchedFilter, sort, page])

  const updateParam = (key: string, value: string) => {
    const next = new URLSearchParams(searchParams)
    // An explicit empty sort selects Recently added even inside a series.
    if (value || (key === 'sort' && seriesFilter)) {
      next.set(key, value)
    } else {
      next.delete(key)
      if (key === 'series' && sort === 'series') next.delete('sort')
    }
    if (key !== 'page') {
      next.delete('page')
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
    next.delete('page')
    setSearchParams(next, { replace: true })
  }

  const goToPage = (nextPage: number, smoothScroll = true) => {
    const clamped = Math.max(1, Math.min(nextPage, totalPages))
    const next = new URLSearchParams(searchParams)
    if (clamped <= 1) {
      next.delete('page')
    } else {
      next.set('page', String(clamped))
    }
    setSearchParams(next, { replace: false })
    if (smoothScroll) {
      window.scrollTo({ top: 0, behavior: 'smooth' })
    }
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
    enabled:
      page === 1 && !shelfId && !seriesFilter && !urlQuery && !statusFilter && !unmatchedFilter,
  })

  const booksQuery = useQuery({
    queryKey: [
      'books',
      { q: urlQuery, shelfId, seriesFilter, statusFilter, unmatchedFilter, sort, page },
    ],
    queryFn: () =>
      api.listBooks({
        q: urlQuery || undefined,
        shelf_id: shelfId || undefined,
        series: seriesFilter || undefined,
        status: statusFilter || undefined,
        unmatched: unmatchedFilter || undefined,
        sort,
        limit: PAGE_SIZE,
        offset: (page - 1) * PAGE_SIZE,
      }),
    placeholderData: (prev) => prev,
  })

  const showActionError = (err: Error) => {
    setFeedbackMessage(null)
    setFeedbackError(err.message)
  }

  const bulkMutation = useMutation({
    mutationFn: (payload: BulkBooksRequest) => api.bulkBooks(payload),
    onSuccess: (res, variables) => {
      const count = res?.affected ?? variables.book_ids.length
      const noun = count === 1 ? 'book' : 'books'
      if (variables.action === 'add_to_shelf') {
        const shelfName = shelves.find((s) => s.id === variables.shelf_id)?.name
        showFeedback(
          shelfName ? `Added ${count} ${noun} to ${shelfName}` : `Added ${count} ${noun} to shelf`,
        )
      } else if (variables.action === 'remove_from_shelf') {
        const shelfName = shelves.find((s) => s.id === variables.shelf_id)?.name
        showFeedback(
          shelfName
            ? `Removed ${count} ${noun} from ${shelfName}`
            : `Removed ${count} ${noun} from shelf`,
        )
      } else if (variables.action === 'set_status') {
        const label =
          STATUS_OPTIONS.find((s) => s.value === variables.status)?.label ?? variables.status
        showFeedback(`Marked ${count} ${noun} as ${label}`)
      } else if (variables.action === 'delete') {
        forgetBooks(qc, variables.book_ids)
        showFeedback(`Deleted ${count} ${noun}`)
      }

      setOpenBulkMenu(null)
      setOpenCardMenuId(null)
      setBulkDeleteOpen(false)
      if (selectMode) {
        setSelectedIds(new Set())
        if (variables.action === 'delete') {
          setSelectMode(false)
        }
      }

      invalidateBooks(qc)
      void qc.invalidateQueries({ queryKey: ['shelves'] })
    },
    onError: showActionError,
  })

  const markReadMutation = useMutation({
    mutationFn: (bookId: string) =>
      api.updateProgress(bookId, { percentage: 1, status: 'finished', force: true }),
    onSuccess: (_, bookId) => {
      invalidateBooks(qc, bookId)
      showFeedback('Marked as read')
    },
    onError: showActionError,
  })

  const deleteShelfMutation = useMutation({
    mutationFn: (id: string) => api.deleteShelf(id),
    onError: showActionError,
    onSuccess: () => {
      invalidateBooks(qc)
      void qc.invalidateQueries({ queryKey: ['shelves'] })
      navigate('/', { replace: true })
    },
  })

  const continueBooks = readingQuery.data?.books ?? []
  const books = booksQuery.data?.books ?? []
  const total = booksQuery.data?.total ?? books.length
  const totalPages = Math.max(1, Math.ceil(total / PAGE_SIZE))
  const rangeStart = total === 0 ? 0 : (page - 1) * PAGE_SIZE + 1
  const rangeEnd = Math.min(page * PAGE_SIZE, total)

  // If current page exceeds totalPages (e.g., after deleting books on last page), clamp back
  useEffect(() => {
    if (!booksQuery.isLoading && !booksQuery.isPlaceholderData && total > 0 && page > totalPages) {
      const next = new URLSearchParams(searchParams)
      if (totalPages <= 1) next.delete('page')
      else next.set('page', String(totalPages))
      setSearchParams(next, { replace: true })
    }
  }, [booksQuery.isLoading, booksQuery.isPlaceholderData, page, searchParams, setSearchParams, total, totalPages])

  const showContinueReading =
    page === 1 &&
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

  const toggleSelectMode = () => {
    setOpenCardMenuId(null)
    setOpenBulkMenu(null)
    if (selectMode) {
      setSelectMode(false)
      setSelectedIds(new Set())
    } else {
      setSelectMode(true)
    }
  }

  const toggleSelectBook = (bookId: string) => {
    setSelectedIds((prev) => {
      const next = new Set(prev)
      if (next.has(bookId)) next.delete(bookId)
      else next.add(bookId)
      return next
    })
  }

  const selectAllVisible = () => {
    setSelectedIds((prev) => {
      const next = new Set(prev)
      for (const item of books) {
        next.add(item.book.id)
      }
      return next
    })
  }

  const clearSelection = () => {
    setSelectedIds(new Set())
    setOpenBulkMenu(null)
  }

  const exitSelectMode = () => {
    setSelectMode(false)
    setSelectedIds(new Set())
    setOpenBulkMenu(null)
  }

  const enterSelectWithBook = (bookId: string) => {
    setOpenCardMenuId(null)
    setSelectMode(true)
    setSelectedIds(new Set([bookId]))
  }

  const runBulkAction = (payload: Omit<BulkBooksRequest, 'book_ids'>, bookIds?: string[]) => {
    const ids = bookIds ?? Array.from(selectedIds)
    if (ids.length === 0) return
    bulkMutation.mutate({ ...payload, book_ids: ids })
  }

  const allVisibleSelected =
    books.length > 0 && books.every((item) => selectedIds.has(item.book.id))

  return (
    <div className={`space-y-8 ${selectedIds.size > 0 ? 'pb-24' : ''}`}>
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
      <section className="space-y-5">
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

            <button
              type="button"
              onClick={toggleSelectMode}
              aria-pressed={selectMode}
              className={`inline-flex items-center gap-1.5 rounded-lg border px-2.5 py-1.5 text-xs font-medium transition-colors cursor-pointer ${
                selectMode
                  ? 'border-fg bg-primary text-primary-fg hover:bg-primary-hover'
                  : 'border-border bg-surface text-fg-muted hover:border-border-strong hover:text-fg'
              }`}
            >
              <CheckSquare className="h-3.5 w-3.5" />
              Select
            </button>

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

        {/* Select Mode Helper Bar */}
        {selectMode && (
          <div className="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-border bg-surface-sunken px-3.5 py-2 text-xs">
            <div className="flex flex-wrap items-center gap-3">
              <span className="font-mono font-medium text-fg tabular-nums">
                {selectedIds.size} selected
              </span>
              <span className="text-border-strong">|</span>
              <button
                type="button"
                disabled={books.length === 0 || allVisibleSelected}
                onClick={selectAllVisible}
                className="font-medium text-fg hover:underline disabled:opacity-40 disabled:no-underline cursor-pointer"
              >
                Select all on page
              </button>
              <button
                type="button"
                disabled={selectedIds.size === 0}
                onClick={clearSelection}
                className="font-medium text-fg-muted hover:text-fg hover:underline disabled:opacity-40 disabled:no-underline cursor-pointer"
              >
                Clear
              </button>
            </div>
            <button
              type="button"
              onClick={exitSelectMode}
              className="inline-flex items-center gap-1.5 text-fg-muted hover:text-fg cursor-pointer"
            >
              <span>Done</span>
              <kbd className="keycap">Esc</kbd>
            </button>
          </div>
        )}

        {/* Temporary Status Feedback */}
        {(feedbackMessage || feedbackError) && (
          <div className="flex items-center justify-between gap-3">
            {feedbackMessage && (
              <div className="inline-flex items-center gap-2 rounded-full border border-success-border bg-success-soft px-3.5 py-1.5 text-xs font-medium text-success-fg">
                <CheckCircle2 className="h-3.5 w-3.5 shrink-0" />
                <span>{feedbackMessage}</span>
                <button
                  type="button"
                  onClick={() => setFeedbackMessage(null)}
                  aria-label="Dismiss status message"
                  className="ml-1 rounded-full p-0.5 hover:bg-black/5 dark:hover:bg-white/10 cursor-pointer"
                >
                  <X className="h-3 w-3" />
                </button>
              </div>
            )}
            {feedbackError && (
              <div role="alert" className="inline-flex items-center gap-2 rounded-full border border-danger-border bg-danger-soft px-3.5 py-1.5 text-xs font-medium text-danger-fg">
                <span>{feedbackError}</span>
                <button
                  type="button"
                  onClick={() => setFeedbackError(null)}
                  aria-label="Dismiss error message"
                  className="ml-1 rounded-full p-0.5 hover:bg-black/5 dark:hover:bg-white/10 cursor-pointer"
                >
                  <X className="h-3 w-3" />
                </button>
              </div>
            )}
          </div>
        )}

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
          <div
            className={`grid grid-cols-2 sm:grid-cols-3 md:grid-cols-4 xl:grid-cols-5 gap-x-5 gap-y-8 transition-opacity ${
              booksQuery.isPlaceholderData ? 'opacity-65' : ''
            }`}
          >
            {books.map((item) => (
              <BookGridCard
                key={item.book.id}
                detail={item}
                seriesFilter={seriesFilter}
                shelves={shelves}
                selectMode={selectMode}
                selected={selectedIds.has(item.book.id)}
                menuOpen={openCardMenuId === item.book.id}
                onToggleSelect={() => toggleSelectBook(item.book.id)}
                onToggleMenu={() =>
                  setOpenCardMenuId((prev) => (prev === item.book.id ? null : item.book.id))
                }
                onEnterSelect={() => enterSelectWithBook(item.book.id)}
                onSetStatus={(status) =>
                  runBulkAction({ action: 'set_status', status }, [item.book.id])
                }
                onToggleShelf={(targetShelfId, inShelf) =>
                  runBulkAction(
                    {
                      action: inShelf ? 'remove_from_shelf' : 'add_to_shelf',
                      shelf_id: targetShelfId,
                    },
                    [item.book.id],
                  )
                }
                onMarkRead={() => markReadMutation.mutate(item.book.id)}
              />
            ))}
          </div>
        ) : (
          <div
            className={`divide-y divide-border rounded-xl border border-border bg-surface-raised transition-opacity ${
              booksQuery.isPlaceholderData ? 'opacity-65' : ''
            }`}
          >
            {books.map((item) => (
              <BookListRow
                key={item.book.id}
                detail={item}
                seriesFilter={seriesFilter}
                shelves={shelves}
                selectMode={selectMode}
                selected={selectedIds.has(item.book.id)}
                menuOpen={openCardMenuId === item.book.id}
                onToggleSelect={() => toggleSelectBook(item.book.id)}
                onToggleMenu={() =>
                  setOpenCardMenuId((prev) => (prev === item.book.id ? null : item.book.id))
                }
                onEnterSelect={() => enterSelectWithBook(item.book.id)}
                onSetStatus={(status) =>
                  runBulkAction({ action: 'set_status', status }, [item.book.id])
                }
                onToggleShelf={(targetShelfId, inShelf) =>
                  runBulkAction(
                    {
                      action: inShelf ? 'remove_from_shelf' : 'add_to_shelf',
                      shelf_id: targetShelfId,
                    },
                    [item.book.id],
                  )
                }
                onMarkRead={() => markReadMutation.mutate(item.book.id)}
              />
            ))}
          </div>
        )}

        {/* Pagination Bar */}
        {total > PAGE_SIZE && (
          <nav
            aria-label="Library pagination"
            className="flex flex-wrap items-center justify-between gap-3 border-t border-border pt-5"
          >
            <p className="font-mono text-xs text-fg-muted tabular-nums">
              Showing {rangeStart}–{rangeEnd} of {total}
            </p>
            <div className="flex items-center gap-2">
              <button
                type="button"
                disabled={page <= 1 || booksQuery.isFetching}
                onClick={() => goToPage(page - 1)}
                className="inline-flex items-center gap-1 rounded-lg border border-border bg-surface-raised px-3 py-1.5 text-xs font-medium text-fg hover:border-border-strong hover:bg-fill-hover disabled:opacity-40 disabled:cursor-not-allowed transition-colors cursor-pointer"
              >
                <ChevronLeft className="h-3.5 w-3.5" />
                Previous
              </button>
              <span className="px-2 font-mono text-xs text-fg-muted tabular-nums">
                Page {page} of {totalPages}
              </span>
              <button
                type="button"
                disabled={page >= totalPages || booksQuery.isFetching}
                onClick={() => goToPage(page + 1)}
                className="inline-flex items-center gap-1 rounded-lg border border-border bg-surface-raised px-3 py-1.5 text-xs font-medium text-fg hover:border-border-strong hover:bg-fill-hover disabled:opacity-40 disabled:cursor-not-allowed transition-colors cursor-pointer"
              >
                Next
                <ChevronRight className="h-3.5 w-3.5" />
              </button>
            </div>
          </nav>
        )}
      </section>

      {/* Floating Bottom-Center Bulk Action Bar */}
      {selectedIds.size > 0 && (
        <div
          data-bulk-menu
          role="toolbar"
          aria-label="Bulk actions for selected books"
          className="fixed bottom-5 left-1/2 z-40 -translate-x-1/2 max-w-[calc(100vw-1.5rem)]"
        >
          <div className="flex flex-wrap items-center gap-1.5 rounded-2xl border border-border-strong bg-surface-raised/95 px-2.5 py-2 shadow-2xl backdrop-blur-md">
            <span className="rounded-lg bg-primary px-2.5 py-1 font-mono text-xs font-medium text-primary-fg tabular-nums">
              {selectedIds.size} selected
            </span>

            {/* Add to shelf dropdown */}
            <div className="relative">
              <button
                type="button"
                disabled={bulkMutation.isPending}
                onClick={() => setOpenBulkMenu((prev) => (prev === 'add' ? null : 'add'))}
                className="inline-flex items-center gap-1.5 rounded-lg border border-border bg-surface px-2.5 py-1.5 text-xs font-medium text-fg hover:bg-fill-hover disabled:opacity-50 transition-colors cursor-pointer"
              >
                <FolderPlus className="h-3.5 w-3.5 text-fg-muted" />
                <span>Add to shelf</span>
                <ChevronDown className="h-3 w-3 text-fg-subtle" />
              </button>
              {openBulkMenu === 'add' && (
                <div className="absolute bottom-full left-0 mb-2 w-52 rounded-xl border border-border bg-surface-raised py-1 shadow-xl">
                  {shelves.length === 0 ? (
                    <p className="px-3 py-2 text-xs text-fg-muted">No shelves created yet.</p>
                  ) : (
                    shelves.map((shelf) => (
                      <button
                        key={shelf.id}
                        type="button"
                        onClick={() =>
                          runBulkAction({ action: 'add_to_shelf', shelf_id: shelf.id })
                        }
                        className="flex w-full items-center justify-between gap-2 px-3 py-1.5 text-left text-xs text-fg hover:bg-fill-hover cursor-pointer"
                      >
                        <span className="truncate">{shelf.name}</span>
                        {shelf.is_shared && (
                          <span className="text-[10px] text-fg-subtle shrink-0">Shared</span>
                        )}
                      </button>
                    ))
                  )}
                </div>
              )}
            </div>

            {/* Remove from shelf (direct when viewing a shelf, or dropdown) */}
            {activeShelf ? (
              <button
                type="button"
                disabled={bulkMutation.isPending}
                onClick={() =>
                  runBulkAction({ action: 'remove_from_shelf', shelf_id: activeShelf.id })
                }
                title={`Remove selected books from ${activeShelf.name}`}
                className="inline-flex items-center gap-1.5 rounded-lg border border-border bg-surface px-2.5 py-1.5 text-xs font-medium text-fg hover:bg-fill-hover disabled:opacity-50 transition-colors cursor-pointer"
              >
                <FolderMinus className="h-3.5 w-3.5 text-fg-muted" />
                <span>Remove from shelf</span>
              </button>
            ) : (
              <div className="relative">
                <button
                  type="button"
                  disabled={bulkMutation.isPending}
                  onClick={() => setOpenBulkMenu((prev) => (prev === 'remove' ? null : 'remove'))}
                  className="inline-flex items-center gap-1.5 rounded-lg border border-border bg-surface px-2.5 py-1.5 text-xs font-medium text-fg hover:bg-fill-hover disabled:opacity-50 transition-colors cursor-pointer"
                >
                  <FolderMinus className="h-3.5 w-3.5 text-fg-muted" />
                  <span>Remove from shelf</span>
                  <ChevronDown className="h-3 w-3 text-fg-subtle" />
                </button>
                {openBulkMenu === 'remove' && (
                  <div className="absolute bottom-full left-0 mb-2 w-52 rounded-xl border border-border bg-surface-raised py-1 shadow-xl">
                    {shelves.length === 0 ? (
                      <p className="px-3 py-2 text-xs text-fg-muted">No shelves created yet.</p>
                    ) : (
                      shelves.map((shelf) => (
                        <button
                          key={shelf.id}
                          type="button"
                          onClick={() =>
                            runBulkAction({ action: 'remove_from_shelf', shelf_id: shelf.id })
                          }
                          className="flex w-full items-center justify-between gap-2 px-3 py-1.5 text-left text-xs text-fg hover:bg-fill-hover cursor-pointer"
                        >
                          <span className="truncate">{shelf.name}</span>
                          {shelf.is_shared && (
                            <span className="text-[10px] text-fg-subtle shrink-0">Shared</span>
                          )}
                        </button>
                      ))
                    )}
                  </div>
                )}
              </div>
            )}

            {/* Set status dropdown */}
            <div className="relative">
              <button
                type="button"
                disabled={bulkMutation.isPending}
                onClick={() => setOpenBulkMenu((prev) => (prev === 'status' ? null : 'status'))}
                className="inline-flex items-center gap-1.5 rounded-lg border border-border bg-surface px-2.5 py-1.5 text-xs font-medium text-fg hover:bg-fill-hover disabled:opacity-50 transition-colors cursor-pointer"
              >
                <BookOpen className="h-3.5 w-3.5 text-fg-muted" />
                <span>Set status</span>
                <ChevronDown className="h-3 w-3 text-fg-subtle" />
              </button>
              {openBulkMenu === 'status' && (
                <div className="absolute bottom-full left-0 mb-2 w-40 rounded-xl border border-border bg-surface-raised py-1 shadow-xl">
                  {STATUS_OPTIONS.map((opt) => (
                    <button
                      key={opt.value}
                      type="button"
                      onClick={() => runBulkAction({ action: 'set_status', status: opt.value })}
                      className="flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs text-fg hover:bg-fill-hover cursor-pointer"
                    >
                      {opt.label}
                    </button>
                  ))}
                </div>
              )}
            </div>

            {/* Delete */}
            <button
              type="button"
              disabled={bulkMutation.isPending}
              onClick={() => {
                setOpenBulkMenu(null)
                setBulkDeleteOpen(true)
              }}
              className="inline-flex items-center gap-1.5 rounded-lg border border-border bg-surface px-2.5 py-1.5 text-xs font-medium text-fg-muted hover:border-danger-border hover:bg-danger-soft hover:text-danger-fg disabled:opacity-50 transition-colors cursor-pointer"
            >
              {bulkMutation.isPending ? (
                <Loader2 className="h-3.5 w-3.5 animate-spin" />
              ) : (
                <Trash2 className="h-3.5 w-3.5" />
              )}
              <span>Delete</span>
            </button>

            {/* Clear */}
            <button
              type="button"
              onClick={exitSelectMode}
              aria-label="Clear selection"
              title="Clear selection (Esc)"
              className="rounded-lg p-1.5 text-fg-muted hover:bg-fill-hover hover:text-fg transition-colors cursor-pointer"
            >
              <X className="h-3.5 w-3.5" />
            </button>
          </div>
        </div>
      )}

      {/* Bulk Delete Confirmation Modal */}
      <Modal
        open={bulkDeleteOpen}
        onClose={() => setBulkDeleteOpen(false)}
        title={`Delete ${selectedIds.size} ${selectedIds.size === 1 ? 'book' : 'books'}?`}
        subtitle="This action permanently removes the selected books, EPUB files, and reading progress."
        maxWidth="md"
        footer={
          <>
            <button
              type="button"
              disabled={bulkMutation.isPending}
              onClick={() => setBulkDeleteOpen(false)}
              className="rounded-lg border border-border bg-surface px-3.5 py-2 text-xs font-medium text-fg hover:bg-fill-hover disabled:opacity-50 cursor-pointer"
            >
              Cancel
            </button>
            <button
              type="button"
              disabled={bulkMutation.isPending}
              onClick={() => runBulkAction({ action: 'delete' })}
              className="inline-flex items-center gap-1.5 rounded-lg bg-danger-solid px-3.5 py-2 text-xs font-medium text-white hover:opacity-90 disabled:opacity-50 cursor-pointer"
            >
              {bulkMutation.isPending && <Loader2 className="h-3.5 w-3.5 animate-spin" />}
              Delete {selectedIds.size} {selectedIds.size === 1 ? 'book' : 'books'}
            </button>
          </>
        }
      >
        <p className="text-sm text-fg-muted leading-relaxed">
          You are about to permanently delete{' '}
          <span className="font-mono font-medium text-fg tabular-nums">{selectedIds.size}</span>{' '}
          {selectedIds.size === 1 ? 'volume' : 'volumes'} from Spine. This cannot be undone.
        </p>
        {bulkMutation.isError && bulkMutation.variables.action === 'delete' && (
          <p role="alert" className="mt-3 text-sm text-danger-fg">{bulkMutation.error.message}</p>
        )}
      </Modal>

      <UploadModal
        open={uploadOpen}
        onClose={() => setUploadOpen(false)}
        shelves={shelves}
        defaultShelfId={shelfId}
      />
    </div>
  )
}

interface BookQuickMenuProps {
  detail: BookDetail
  shelves: Shelf[]
  onSetStatus: (status: ProgressStatus) => void
  onToggleShelf: (shelfId: string, inShelf: boolean) => void
  onEnterSelect: () => void
  align?: 'right' | 'left'
}

function BookQuickMenu({
  detail,
  shelves,
  onSetStatus,
  onToggleShelf,
  onEnterSelect,
  align = 'right',
}: BookQuickMenuProps) {
  const currentStatus = detail.reading_progress?.status || 'unread'
  const bookShelfIds = new Set(detail.shelf_ids ?? [])

  return (
    <div
      className={`absolute top-full mt-1.5 z-30 w-48 rounded-xl border border-border bg-surface-raised py-1.5 shadow-xl ${
        align === 'right' ? 'right-0' : 'left-0'
      }`}
    >
      <div className="px-2.5 pb-1 text-[10px] font-medium uppercase tracking-wider text-fg-subtle">
        Set status
      </div>
      {STATUS_OPTIONS.map((opt) => {
        const active = currentStatus === opt.value
        return (
          <button
            key={opt.value}
            type="button"
            onClick={() => onSetStatus(opt.value)}
            className="flex w-full items-center justify-between px-2.5 py-1.5 text-left text-xs text-fg hover:bg-fill-hover cursor-pointer"
          >
            <span>{opt.label}</span>
            {active && <Check className="h-3.5 w-3.5 text-fg" />}
          </button>
        )
      })}

      <div className="my-1.5 border-t border-border" />
      <div className="px-2.5 pb-1 text-[10px] font-medium uppercase tracking-wider text-fg-subtle">
        Add to shelf
      </div>
      {shelves.length === 0 ? (
        <p className="px-2.5 py-1 text-xs text-fg-subtle">No shelves yet</p>
      ) : (
        <div className="max-h-36 overflow-y-auto">
          {shelves.map((shelf) => {
            const inShelf = bookShelfIds.has(shelf.id)
            return (
              <button
                key={shelf.id}
                type="button"
                onClick={() => onToggleShelf(shelf.id, inShelf)}
                className="flex w-full items-center justify-between gap-2 px-2.5 py-1.5 text-left text-xs text-fg hover:bg-fill-hover cursor-pointer"
              >
                <span className="inline-flex items-center gap-1.5 min-w-0">
                  <BookMarked className="h-3 w-3 text-fg-subtle shrink-0" />
                  <span className="truncate">{shelf.name}</span>
                </span>
                {inShelf && <Check className="h-3.5 w-3.5 text-fg shrink-0" />}
              </button>
            )
          })}
        </div>
      )}

      <div className="my-1.5 border-t border-border" />
      <button
        type="button"
        onClick={onEnterSelect}
        className="flex w-full items-center gap-2 px-2.5 py-1.5 text-left text-xs font-medium text-fg hover:bg-fill-hover cursor-pointer"
      >
        <CheckSquare className="h-3.5 w-3.5 text-fg-muted" />
        Select
      </button>
    </div>
  )
}

function SeriesLabel({ book, filter, selectMode, grid = false }: {
  book: BookDetail['book']
  filter: string
  selectMode: boolean
  grid?: boolean
}) {
  const series = displaySeries(book, filter)
  if (!series) return null
  const { name, position } = series
  const title = position == null ? name : `${name} ${formatSeriesIndex(position)}`
  const style = grid
    ? `absolute top-2 z-20 ${selectMode ? 'left-9 max-w-[68%]' : 'left-2 max-w-[74%]'} rounded-md border border-border bg-surface-raised/92 px-2 py-0.5 text-[11px] font-medium text-fg backdrop-blur-xs hover:border-border-strong`
    : 'max-w-full text-xs text-fg-muted hover:text-fg hover:underline'
  const label = (
    <span className="flex gap-1">
      <span className="truncate">{name}</span>
      {position != null && <span className="shrink-0">{formatSeriesIndex(position)}</span>}
    </span>
  )
  return selectMode ? (
    <span className={style} title={title}>{label}</span>
  ) : (
    <Link to={seriesUrl(name)} className={style} title={title}>{label}</Link>
  )
}

function BookGridCard({
  detail,
  seriesFilter,
  shelves,
  selectMode,
  selected,
  menuOpen,
  onToggleSelect,
  onToggleMenu,
  onEnterSelect,
  onSetStatus,
  onToggleShelf,
  onMarkRead,
}: {
  detail: BookDetail
  seriesFilter: string
  shelves: Shelf[]
  selectMode: boolean
  selected: boolean
  menuOpen: boolean
  onToggleSelect: () => void
  onToggleMenu: () => void
  onEnterSelect: () => void
  onSetStatus: (status: ProgressStatus) => void
  onToggleShelf: (shelfId: string, inShelf: boolean) => void
  onMarkRead: () => void
}) {
  const { book, reading_progress: progress } = detail
  const pct = normalizePercent(progress?.percentage)
  const isFinished = progress?.status === 'finished'
  const isReading = progress?.status === 'reading'

  return (
    <article
      className={`group flex flex-col rounded-lg transition-all ${
        selectMode ? 'cursor-pointer' : ''
      } ${selected ? 'ring-2 ring-fg ring-offset-4 ring-offset-canvas' : ''}`}
      onClick={selectMode ? onToggleSelect : undefined}
    >
      <div className="relative">
        {selectMode ? (
          <div className="block rounded-[6px]">
            <BookCover
              src={
                book.cover_path ? coverUrl(book.id, book.metadata_rev, book.updated_at) : null
              }
              title={book.title}
              author={formatAuthors(book)}
              size="md"
              className="transition-transform duration-200 group-hover:-translate-y-0.5"
            />
          </div>
        ) : (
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
        )}

        {/* Top-left monochrome selection badge in Select mode */}
        {selectMode && (
          <span
            aria-hidden="true"
            className={`absolute top-2 left-2 z-20 flex h-5 w-5 items-center justify-center rounded-md border transition-colors shadow-xs ${
              selected
                ? 'border-fg bg-primary text-primary-fg'
                : 'border-border-strong bg-surface-raised/90 text-transparent backdrop-blur-xs'
            }`}
          >
            <Check className="h-3.5 w-3.5" />
          </span>
        )}

        <SeriesLabel book={book} filter={seriesFilter} selectMode={selectMode} grid />

        {/* Finished indicator */}
        {isFinished && !menuOpen && (
          <span
            title="Finished"
            className={`absolute top-2 right-2 flex h-5 w-5 items-center justify-center rounded-full bg-success-solid text-white shadow-xs transition-opacity ${
              selectMode ? '' : 'group-hover:opacity-0 group-focus-within:opacity-0 [@media(hover:none)]:hidden'
            }`}
          >
            <Check className="h-3 w-3" />
          </span>
        )}

        {/* Top-right ... quick action menu when NOT in Select mode */}
        {!selectMode && (
          <div
            data-card-menu
            className={`absolute top-2 right-2 z-20 transition-opacity ${
              menuOpen
                ? 'opacity-100'
                : 'pointer-events-none opacity-0 group-hover:pointer-events-auto group-hover:opacity-100 group-focus-within:pointer-events-auto group-focus-within:opacity-100 [@media(hover:none)]:pointer-events-auto [@media(hover:none)]:opacity-100'
            }`}
          >
            <button
              type="button"
              aria-label={`Quick actions for ${book.title}`}
              aria-expanded={menuOpen}
              onClick={onToggleMenu}
              className="flex h-7 w-7 items-center justify-center rounded-md border border-border bg-surface-raised/95 text-fg shadow-xs backdrop-blur-xs hover:border-border-strong hover:bg-fill-hover cursor-pointer"
            >
              <MoreHorizontal className="h-4 w-4" />
            </button>
            {menuOpen && (
              <BookQuickMenu
                detail={detail}
                shelves={shelves}
                onSetStatus={onSetStatus}
                onToggleShelf={onToggleShelf}
                onEnterSelect={onEnterSelect}
              />
            )}
          </div>
        )}

        {/* Hover quick-actions (hidden in Select mode) */}
        {!selectMode && (
          <div className="pointer-events-none absolute inset-x-2 bottom-2.5 flex items-center justify-between gap-1.5 opacity-0 group-hover:opacity-100 focus-within:opacity-100 transition-opacity">
            <a
              href={downloadBookUrl(book.id, 'standard')}
              title="Download EPUB"
              className="group-hover:pointer-events-auto focus:pointer-events-auto inline-flex items-center gap-1 rounded-md border border-border bg-surface-raised/95 px-2 py-1 text-[11px] font-medium text-fg backdrop-blur-xs hover:bg-fill-hover"
            >
              <Download className="h-3 w-3" />
              EPUB
            </a>
            {!isFinished && (
              <button
                type="button"
                onClick={onMarkRead}
                title="Mark as read"
                className="group-hover:pointer-events-auto focus:pointer-events-auto inline-flex items-center gap-1 rounded-md bg-primary px-2 py-1 text-[11px] font-medium text-primary-fg hover:bg-primary-hover cursor-pointer"
              >
                <Check className="h-3 w-3" />
                Mark read
              </button>
            )}
          </div>
        )}

        {/* Discreet reading progress bar along bottom edge */}
        {(isReading || (pct > 0 && !isFinished)) && (
          <div className="absolute inset-x-0 bottom-0 h-1 bg-black/30 rounded-b-[6px] overflow-hidden">
            <div className="h-full bg-white" style={{ width: `${Math.max(pct, 3)}%` }} />
          </div>
        )}
      </div>

      <div className="mt-2.5 space-y-0.5">
        {selectMode ? (
          <p className="text-sm font-medium leading-snug text-fg line-clamp-2">{book.title}</p>
        ) : (
          <Link
            to={`/books/${book.id}`}
            className="text-sm font-medium leading-snug text-fg line-clamp-2 hover:underline"
          >
            {book.title}
          </Link>
        )}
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

function BookListRow({
  detail,
  seriesFilter,
  shelves,
  selectMode,
  selected,
  menuOpen,
  onToggleSelect,
  onToggleMenu,
  onEnterSelect,
  onSetStatus,
  onToggleShelf,
  onMarkRead,
}: {
  detail: BookDetail
  seriesFilter: string
  shelves: Shelf[]
  selectMode: boolean
  selected: boolean
  menuOpen: boolean
  onToggleSelect: () => void
  onToggleMenu: () => void
  onEnterSelect: () => void
  onSetStatus: (status: ProgressStatus) => void
  onToggleShelf: (shelfId: string, inShelf: boolean) => void
  onMarkRead: () => void
}) {
  const { book, reading_progress: progress } = detail
  const isFinished = progress?.status === 'finished'
  const pct = normalizePercent(progress?.percentage)

  return (
    <div
      onClick={selectMode ? onToggleSelect : undefined}
      className={`flex items-center gap-4 px-4 py-3 transition-colors first:rounded-t-xl last:rounded-b-xl ${
        selectMode ? 'cursor-pointer' : ''
      } ${
        selected
          ? 'bg-fill-selected ring-1 ring-inset ring-fg'
          : 'hover:bg-fill-row-hover'
      }`}
    >
      {selectMode && (
        <span
          aria-hidden="true"
          className={`flex h-5 w-5 shrink-0 items-center justify-center rounded-md border transition-colors ${
            selected
              ? 'border-fg bg-primary text-primary-fg'
              : 'border-border-strong bg-surface text-transparent'
          }`}
        >
          <Check className="h-3.5 w-3.5" />
        </span>
      )}

      {selectMode ? (
        <div className="shrink-0">
          <BookCover
            src={book.cover_path ? coverUrl(book.id, book.metadata_rev, book.updated_at) : null}
            title={book.title}
            author={formatAuthors(book)}
            size="xs"
          />
        </div>
      ) : (
        <Link to={`/books/${book.id}`} className="shrink-0">
          <BookCover
            src={book.cover_path ? coverUrl(book.id, book.metadata_rev, book.updated_at) : null}
            title={book.title}
            author={formatAuthors(book)}
            size="xs"
          />
        </Link>
      )}

      <div className="min-w-0 flex-1">
        <div className="flex items-baseline gap-2 flex-wrap">
          {selectMode ? (
            <span className="text-sm font-medium text-fg truncate">{book.title}</span>
          ) : (
            <Link
              to={`/books/${book.id}`}
              className="text-sm font-medium text-fg hover:underline truncate"
            >
              {book.title}
            </Link>
          )}
          <SeriesLabel book={book} filter={seriesFilter} selectMode={selectMode} />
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

      {!selectMode && (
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
          <div data-card-menu className="relative">
            <button
              type="button"
              aria-label={`Quick actions for ${book.title}`}
              aria-expanded={menuOpen}
              onClick={onToggleMenu}
              className="rounded-lg border border-border bg-surface p-1.5 text-fg-muted hover:border-border-strong hover:text-fg cursor-pointer"
            >
              <MoreHorizontal className="h-3.5 w-3.5" />
            </button>
            {menuOpen && (
              <BookQuickMenu
                detail={detail}
                shelves={shelves}
                onSetStatus={onSetStatus}
                onToggleShelf={onToggleShelf}
                onEnterSelect={onEnterSelect}
              />
            )}
          </div>
        </div>
      )}
    </div>
  )
}
