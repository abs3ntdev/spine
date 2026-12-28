import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import { Link, useNavigate, useSearchParams } from 'react-router'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  ArrowDownWideNarrow,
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
  STATUS_OPTIONS,
} from '../lib/format'
import { displaySeries, seriesUrl } from '../lib/series'
import type { BookDetail, BulkBooksRequest, ProgressStatus, Shelf, User } from '../lib/types'

interface LibraryPageProps {
  user: User
}

type SegmentTab = 'all' | ProgressStatus | 'unmatched'

const PAGE_SIZE = 48

function readingPercent(value: number | null | undefined) {
  return formatPercent(value).replace(/\.0%$/, '%')
}

const SEGMENT_TABS: { value: SegmentTab; label: string }[] = [
  { value: 'all', label: 'All' },
  { value: 'reading', label: 'Reading' },
  { value: 'on_hold', label: 'On hold' },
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
  const statusFilter = STATUS_OPTIONS.find((opt) => opt.value === searchParams.get('status'))?.value
  const unmatchedFilter = searchParams.get('unmatched') === 'true'
  const sort = searchParams.get('sort') ?? (seriesFilter ? 'series' : '')
  const urlQuery = searchParams.get('q') ?? ''
  const rawPage = Number.parseInt(searchParams.get('page') ?? '1', 10)
  const page = Number.isFinite(rawPage) && rawPage >= 1 ? rawPage : 1

  const activeSegment: SegmentTab = unmatchedFilter ? 'unmatched' : statusFilter ?? 'all'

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
        status: statusFilter,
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
    <div className={`@container space-y-5 sm:space-y-7 ${selectedIds.size > 0 ? 'pb-44 sm:pb-28' : ''}`}>
      <header className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex min-w-0 flex-wrap items-baseline gap-x-3 gap-y-1">
          <h1 className="font-display text-3xl font-semibold leading-tight tracking-tight text-fg [overflow-wrap:anywhere] sm:text-[34px]">
            {headingTitle}
          </h1>
          <span className="text-sm text-fg-muted tabular-nums sm:text-base">
            {total} {total === 1 ? 'book' : 'books'}
          </span>
          {activeShelf?.is_shared && (
            <span className="inline-flex items-center gap-1 text-sm text-fg-muted">
              <Users className="size-3.5" />
              Shared shelf
            </span>
          )}
          {seriesFilter && (
            <button
              type="button"
              onClick={() => updateParam('series', '')}
              className="inline-flex min-w-0 cursor-pointer items-center gap-1 text-sm text-primary hover:underline"
            >
              <span className="truncate">Clear series filter{activeShelf && `: ${seriesFilter}`}</span>
              <X className="size-3.5 shrink-0" />
            </button>
          )}
        </div>

        <div className="contents items-center gap-2 lg:flex">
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
            className="hidden cursor-pointer items-center gap-2 rounded-lg bg-primary px-4 py-2 text-sm font-semibold text-primary-fg transition-colors hover:bg-primary-hover lg:inline-flex"
          >
            <Upload className="h-4 w-4" />
            Upload EPUB
          </button>
        </div>
      </header>

      {/* Continue Reading Strip */}
      {showContinueReading && (
        <section aria-labelledby="continue-reading">
          <div className="mb-2 flex items-center justify-between gap-2">
            <h2 id="continue-reading" className="font-display text-lg font-semibold text-fg sm:text-xl">
              Continue reading
            </h2>
            <button
              type="button"
              onClick={() => selectSegment('reading')}
              aria-label="View all books in progress"
              className="inline-flex shrink-0 cursor-pointer items-center gap-1 py-1 text-sm font-semibold text-primary hover:underline"
            >
              View all
              <ChevronRight className="size-4" />
            </button>
          </div>

          <div className="shelf-scroll -mx-1.5 flex snap-x scroll-px-1.5 gap-5 overflow-x-auto overscroll-x-contain px-1.5 pt-1.5 pb-2 @min-[36rem]:gap-6">
            {continueBooks.map((item) => {
              const pct = normalizePercent(item.reading_progress?.percentage)
              return (
                <Link
                  key={item.book.id}
                  to={`/books/${item.book.id}`}
                  className="group flex w-[min(85%,20rem)] shrink-0 snap-start items-center gap-3.5 rounded-sm @min-[36rem]:w-[calc((100%-1.5rem)/2)] @min-[65rem]:w-[calc((100%-3rem)/3)]"
                >
                  <BookCover
                    src={
                      item.book.cover_path
                        ? coverUrl(item.book.id, item.book.metadata_rev, item.book.updated_at)
                        : null
                    }
                    title={item.book.title}
                    author={formatAuthors(item.book)}
                    className="max-w-16 sm:max-w-[4.5rem]"
                  />
                  <div className="min-w-0 flex-1">
                    <p className="line-clamp-2 text-base font-semibold leading-tight text-fg group-hover:text-primary sm:text-[17px]">
                      {item.book.title}
                    </p>
                    <p className="truncate text-sm text-fg-muted">{formatAuthors(item.book)}</p>
                    {item.reading_progress?.device && (
                      <p className="mt-1 flex items-center gap-1 text-xs text-fg-subtle">
                        <Tablet className="size-3.5 shrink-0" />
                        <span className="truncate">{item.reading_progress.device}</span>
                      </p>
                    )}
                    <div className="mt-1 flex items-center gap-2.5">
                      <div className="h-1.5 flex-1 overflow-hidden rounded-full bg-fill-muted">
                        <div className="h-full rounded-full bg-primary" style={{ width: `${pct}%` }} />
                      </div>
                      <span className="text-xs font-semibold text-primary tabular-nums">
                        {readingPercent(item.reading_progress?.percentage)}
                      </span>
                    </div>
                  </div>
                </Link>
              )
            })}
          </div>
        </section>
      )}

      <section className="space-y-4 sm:space-y-5">
        <div className="flex flex-col gap-3 @min-[58rem]:flex-row @min-[58rem]:items-center @min-[58rem]:justify-between @min-[58rem]:border-b @min-[58rem]:border-border">
          <div
            role="group"
            aria-label="Filter books by status"
            className="flex shrink-0 flex-wrap justify-between gap-x-1 border-b border-border text-xs @max-[19rem]:text-[12px] @min-[26rem]:justify-start @min-[26rem]:gap-x-5 @min-[26rem]:text-sm @min-[58rem]:border-0"
          >
            {SEGMENT_TABS.map((opt) => {
              const active = activeSegment === opt.value
              return (
                <button
                  key={opt.value}
                  type="button"
                  onClick={() => selectSegment(opt.value)}
                  aria-pressed={active}
                  title={opt.value === 'unmatched' ? 'Books without a Hardcover match' : undefined}
                  className={`-mb-px cursor-pointer whitespace-nowrap border-b-2 py-2 font-semibold transition-colors @min-[58rem]:py-3.5 ${
                    active
                      ? 'border-primary text-primary'
                      : 'border-transparent text-fg-muted hover:border-border-strong hover:text-fg'
                  }`}
                >
                  {opt.label}
                </button>
              )
            })}
          </div>

          <div className="flex min-w-0 items-center gap-1 @min-[32rem]:gap-2 @min-[58rem]:pb-1.5">
            <div className="relative min-w-0 flex-1 @min-[58rem]:w-52 @min-[58rem]:flex-auto">
              <Search className="pointer-events-none absolute left-2.5 top-1/2 size-4 -translate-y-1/2 text-fg-subtle" />
              <input
                type="text"
                value={searchInput}
                onChange={(e) => setSearchInput(e.target.value)}
                aria-label="Search titles, authors and series"
                placeholder="Search"
                className="h-9 w-full rounded-lg border border-border bg-surface pl-8 pr-2 text-base text-fg placeholder:text-fg-subtle not-placeholder-shown:pr-8 focus:border-primary sm:text-sm"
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

            <div className="relative shrink-0 rounded-md hover:bg-fill-hover @max-[32rem]:focus-within:outline-2 @max-[32rem]:focus-within:outline-primary">
              <ArrowDownWideNarrow className="pointer-events-none absolute left-2.5 top-2.5 size-4 text-fg-muted @min-[32rem]:hidden" />
              <select
                aria-label="Sort books"
                title={SORT_OPTIONS.find((opt) => opt.value === sort)?.label}
                value={sort}
                onChange={(e) => updateParam('sort', e.target.value)}
                className="block size-9 cursor-pointer appearance-none rounded-md bg-transparent text-sm font-medium text-fg *:bg-surface @max-[32rem]:opacity-0 @min-[32rem]:w-auto @min-[32rem]:pl-2 @min-[32rem]:pr-7"
              >
                {SORT_OPTIONS.map((opt) => (
                  <option key={opt.value} value={opt.value}>
                    {opt.label}
                  </option>
                ))}
              </select>
              <ChevronDown className="pointer-events-none absolute right-2 top-2.5 hidden size-4 text-fg-muted @min-[32rem]:block" />
            </div>

            <button
              type="button"
              onClick={toggleSelectMode}
              aria-pressed={selectMode}
              title="Select books"
              className={`inline-flex size-9 shrink-0 cursor-pointer items-center justify-center gap-1.5 rounded-md text-sm font-medium @min-[32rem]:w-auto @min-[32rem]:px-2 ${
                selectMode ? 'bg-fill-selected text-primary' : 'text-fg-muted hover:bg-fill-hover hover:text-fg'
              }`}
            >
              <CheckSquare className="size-4" />
              <span className="sr-only @min-[32rem]:not-sr-only">Select</span>
            </button>

            <div className="flex shrink-0 items-center before:mr-1 before:h-5 before:border-l before:border-border @min-[32rem]:before:mr-2">
              <button
                type="button"
                onClick={() => toggleView('grid')}
                aria-label="Grid view"
                aria-pressed={viewMode === 'grid'}
                className="grid size-9 cursor-pointer place-items-center rounded-md text-fg-muted hover:bg-fill-hover aria-pressed:bg-fill-selected aria-pressed:text-primary"
              >
                <LayoutGrid className="size-[17px]" />
              </button>
              <button
                type="button"
                onClick={() => toggleView('list')}
                aria-label="List view"
                aria-pressed={viewMode === 'list'}
                className="grid size-9 cursor-pointer place-items-center rounded-md text-fg-muted hover:bg-fill-hover aria-pressed:bg-fill-selected aria-pressed:text-primary"
              >
                <List className="size-5" />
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
            className={`grid grid-cols-2 gap-x-4 gap-y-6 transition-opacity @min-[30rem]:grid-cols-3 @min-[30rem]:gap-x-6 @min-[30rem]:gap-y-8 @min-[41rem]:grid-cols-4 @min-[53rem]:grid-cols-5 @min-[65rem]:grid-cols-6 ${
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
          className="fixed bottom-5 left-1/2 z-40 w-max max-w-[calc(100vw-1.5rem)] -translate-x-1/2"
        >
          <div className="relative flex flex-wrap items-center justify-center gap-1.5 rounded-2xl border border-border-strong bg-surface-raised/95 px-2.5 py-2 shadow-2xl backdrop-blur-md max-md:[&>div]:static">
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
                <div className="absolute bottom-full left-1/2 mb-2 max-h-[50dvh] w-52 -translate-x-1/2 overflow-y-auto rounded-xl border border-border bg-surface-raised py-1 shadow-xl">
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
                  <div className="absolute bottom-full left-1/2 mb-2 max-h-[50dvh] w-52 -translate-x-1/2 overflow-y-auto rounded-xl border border-border bg-surface-raised py-1 shadow-xl">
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
                <div className="absolute bottom-full left-1/2 mb-2 w-40 -translate-x-1/2 rounded-xl border border-border bg-surface-raised py-1 shadow-xl">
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
  onMarkRead?: () => void
}

function BookQuickMenu({
  detail,
  shelves,
  onSetStatus,
  onToggleShelf,
  onEnterSelect,
  onMarkRead,
}: BookQuickMenuProps) {
  const currentStatus = detail.reading_progress?.status || 'unread'
  const bookShelfIds = new Set(detail.shelf_ids ?? [])
  const menuRef = useRef<HTMLDivElement>(null)

  useLayoutEffect(() => {
    const menu = menuRef.current
    const trigger = menu?.previousElementSibling
    if (!menu || !(trigger instanceof HTMLButtonElement)) return

    const header = document.querySelector('header.sticky')
    const position = () => {
      const rect = trigger.getBoundingClientRect()
      const gap = 6
      const margin = 8
      const above = rect.top - (header?.getBoundingClientRect().bottom ?? 0) - gap - margin
      const below = window.innerHeight - rect.bottom - gap - margin
      const openAbove = below < menu.scrollHeight + 2 && above > below

      // The trigger and menu share an offset parent in both layouts.
      menu.style.top = `${trigger.offsetTop + (openAbove ? -gap : rect.height + gap)}px`
      menu.style.translate = openAbove ? '0 -100%' : ''
      menu.style.maxHeight = `${Math.floor(openAbove ? above : below)}px`
    }
    position()
    window.addEventListener('resize', position)
    window.addEventListener('scroll', position)
    return () => {
      window.removeEventListener('resize', position)
      window.removeEventListener('scroll', position)
    }
  }, [])

  return (
    <div
      ref={menuRef}
      className={`absolute z-20 overflow-y-auto overscroll-contain rounded-lg border border-border bg-surface-raised py-1.5 shadow-xl ${
        onMarkRead ? '-right-3 w-[calc(100%+1.5rem)] max-w-52' : 'right-0 w-48'
      }`}
    >
      {onMarkRead && (
        <>
          <a
            href={downloadBookUrl(detail.book.id, 'standard')}
            className="flex items-center gap-2 px-2.5 py-2 text-xs text-fg hover:bg-fill-hover"
          >
            <Download className="size-3.5" />
            Download EPUB
          </a>
          {currentStatus !== 'finished' && (
            <button
              type="button"
              onClick={onMarkRead}
              className="flex w-full cursor-pointer items-center gap-2 px-2.5 py-2 text-xs text-fg hover:bg-fill-hover"
            >
              <Check className="size-3.5" />
              Mark as read
            </button>
          )}
          <div className="my-1.5 border-t border-border" />
        </>
      )}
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

function SeriesLabel({ book, filter, selectMode }: {
  book: BookDetail['book']
  filter: string
  selectMode: boolean
}) {
  const series = displaySeries(book, filter)
  if (!series) return null
  const { name, position } = series
  const title = position == null ? name : `${name} ${formatSeriesIndex(position)}`
  const style = 'block max-w-full text-xs text-primary hover:underline'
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
  const isHeld = progress?.status === 'on_hold'

  const cover = (
    <BookCover
      src={book.cover_path ? coverUrl(book.id, book.metadata_rev, book.updated_at) : null}
      title={book.title}
      author={formatAuthors(book)}
      className={selected ? 'outline-2 outline-offset-2 outline-primary' : ''}
    />
  )

  return (
    <article
      className={`min-w-0 ${selectMode ? 'cursor-pointer' : ''}`}
      onClick={selectMode ? onToggleSelect : undefined}
    >
      {selectMode ? (
        cover
      ) : (
        <Link to={`/books/${book.id}`} className="block rounded-sm">
          {cover}
        </Link>
      )}

      <div className="relative mt-2.5">
        <p className="line-clamp-2 pr-6 text-base font-semibold leading-tight text-fg [overflow-wrap:anywhere]">
          {selectMode ? (
            book.title
          ) : (
            <Link to={`/books/${book.id}`} className="hover:underline">
              {book.title}
            </Link>
          )}
        </p>
        {selectMode ? (
          <button
            type="button"
            aria-label={`Select ${book.title}`}
            aria-pressed={selected}
            className="absolute -top-1.5 -right-1.5 grid size-8 cursor-pointer place-items-center"
          >
            <span className={`grid size-5 place-items-center rounded-md border ${
              selected ? 'border-primary bg-primary text-primary-fg' : 'border-border-strong text-transparent'
            }`}>
              <Check className="size-4" />
            </span>
          </button>
        ) : (
          <div data-card-menu>
            <button
              type="button"
              aria-label={`Quick actions for ${book.title}`}
              aria-expanded={menuOpen}
              onClick={onToggleMenu}
              className="absolute -top-1.5 -right-1.5 grid size-8 cursor-pointer place-items-center rounded-md text-fg-muted hover:bg-fill-hover hover:text-fg aria-expanded:bg-fill-selected"
            >
              <MoreHorizontal className="size-[18px]" />
            </button>
            {menuOpen && (
              <BookQuickMenu
                detail={detail}
                shelves={shelves}
                onSetStatus={onSetStatus}
                onToggleShelf={onToggleShelf}
                onEnterSelect={onEnterSelect}
                onMarkRead={() => {
                  onToggleMenu()
                  onMarkRead()
                }}
              />
            )}
          </div>
        )}
        <p className="truncate text-sm text-fg-muted">{formatAuthors(book)}</p>
        <SeriesLabel book={book} filter={seriesFilter} selectMode={selectMode} />
        {(isReading || isHeld || isFinished || pct > 0) && (
          <div className="mt-1 flex items-center gap-1.5 text-xs text-fg-muted tabular-nums">
            {isFinished ? (
              <span className="inline-flex shrink-0 items-center gap-1 text-primary">
                <CheckCircle2 className="size-3.5" /> Finished
              </span>
            ) : (
              <>
                {isHeld ? (
                  <span className="shrink-0">On hold</span>
                ) : (
                  <div className="h-1 min-w-6 max-w-14 flex-1 overflow-hidden rounded-full bg-fill-muted">
                    <div className="h-full rounded-full bg-primary" style={{ width: `${pct}%` }} />
                  </div>
                )}
                <span className="font-semibold text-primary">{readingPercent(progress?.percentage)}</span>
              </>
            )}
            {progress?.device && (
              <span className="truncate text-fg-subtle" title={progress.device}>{progress.device}</span>
            )}
          </div>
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
      className={`flex items-center gap-2 px-2 py-3 transition-colors first:rounded-t-xl last:rounded-b-xl sm:gap-4 sm:px-4 ${
        selectMode ? 'cursor-pointer' : ''
      } ${
        selected
          ? 'bg-fill-selected ring-1 ring-inset ring-fg'
          : 'hover:bg-fill-row-hover'
      }`}
    >
      {selectMode && (
        <button
          type="button"
          aria-label={`Select ${book.title}`}
          aria-pressed={selected}
          className={`flex size-5 shrink-0 cursor-pointer items-center justify-center rounded-md border transition-colors ${
            selected
              ? 'border-primary bg-primary text-primary-fg'
              : 'border-border-strong bg-surface text-transparent'
          }`}
        >
          <Check className="h-3.5 w-3.5" />
        </button>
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
          {progress?.status === 'on_hold' && <span className="text-xs text-fg-muted">On hold</span>}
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
            className={`h-full rounded-full ${isFinished ? 'bg-success-solid' : 'bg-primary'}`}
            style={{ width: `${isFinished ? 100 : pct}%` }}
          />
        </div>
        <span className="text-xs text-fg-muted w-11 text-right tabular-nums">
          {readingPercent(progress?.percentage)}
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
