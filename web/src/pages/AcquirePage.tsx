import { useEffect, useState, type FormEvent } from 'react'
import { Link, useSearchParams } from 'react-router'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  AlertCircle,
  BookCheck,
  Check,
  Download as DownloadIcon,
  ExternalLink,
  FolderSearch,
  Loader2,
  Search,
  Trash2,
  X,
} from 'lucide-react'
import { BookCover } from '../components/BookCover'
import { ReviewImportModal } from '../components/ReviewImportModal'
import { api } from '../lib/api'
import { formatBytes, formatDateTime, formatPercent, normalizePercent } from '../lib/format'
import type { Download, HardcoverBook, ProwlarrRelease } from '../lib/types'

type AcquireTab = 'search' | 'wtr' | 'downloads'

const tabs = [
  { value: 'search', label: 'Search' },
  { value: 'wtr', label: 'Want to read' },
  { value: 'downloads', label: 'Downloads' },
] as const

export function AcquirePage() {
  const qc = useQueryClient()
  const [searchParams, setSearchParams] = useSearchParams()

  const initialTab = (searchParams.get('tab') as AcquireTab) || 'search'
  const urlQuery = searchParams.get('q') || ''
  const rawHardcoverId = searchParams.get('hardcover_id')
  const parsedHardcoverId = rawHardcoverId ? Number.parseInt(rawHardcoverId, 10) : NaN
  const urlHardcoverId =
    Number.isInteger(parsedHardcoverId) && parsedHardcoverId > 0 ? parsedHardcoverId : null

  const [tab, setTab] = useState<AcquireTab>(
    initialTab === 'wtr' || initialTab === 'downloads' ? initialTab : 'search',
  )

  // Step 1: Hardcover anchor search
  const [hcInput, setHcInput] = useState('')
  const [hcQuery, setHcQuery] = useState('')
  const [anchoredBook, setAnchoredBook] = useState<HardcoverBook | null>(null)
  const [anchoredEditionId, setAnchoredEditionId] = useState<number | undefined>(undefined)

  // Step 2: MAM / Prowlarr search
  const [mamInput, setMamInput] = useState(urlQuery)
  const [mamQuery, setMamQuery] = useState(urlQuery)
  const [targetShelfId, setTargetShelfId] = useState('')
  const [queuedGuids, setQueuedGuids] = useState<Record<string, boolean>>({})

  // Review & Import modal
  const [reviewDownload, setReviewDownload] = useState<Download | null>(null)

  useEffect(() => {
    if (urlQuery) {
      setMamInput(urlQuery)
      setMamQuery(urlQuery)
      setTab('search')
    }
  }, [urlQuery])

  const urlHardcoverBookQuery = useQuery({
    queryKey: ['hardcover', 'book', urlHardcoverId],
    queryFn: () => api.getHardcoverBook(urlHardcoverId!),
    enabled: Boolean(urlHardcoverId),
    retry: false,
  })

  useEffect(() => {
    const book = urlHardcoverBookQuery.data
    if (!book || book.id !== urlHardcoverId) return
    setAnchoredBook(book)
    setAnchoredEditionId(book.default_edition_id ?? undefined)
    setTab('search')
    if (!urlQuery && !mamQuery) {
      const firstAuthor = book.authors?.[0]?.name ?? ''
      const fallbackQuery = [book.title, firstAuthor].filter(Boolean).join(' ')
      if (fallbackQuery) {
        setMamInput(fallbackQuery)
        setMamQuery(fallbackQuery)
      }
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [urlHardcoverBookQuery.data, urlHardcoverId])

  const statusQuery = useQuery({
    queryKey: ['acquire', 'status'],
    queryFn: api.acquireStatus,
  })

  const shelvesQuery = useQuery({
    queryKey: ['shelves'],
    queryFn: api.listShelves,
  })
  const shelves = shelvesQuery.data ?? []

  const hcSearchQuery = useQuery({
    queryKey: ['hardcover', 'search', hcQuery],
    queryFn: () => api.searchHardcover(hcQuery),
    enabled: hcQuery.length > 0,
  })

  const effectiveHardcoverId = anchoredBook?.id ?? urlHardcoverId ?? undefined

  const mamSearchQuery = useQuery({
    queryKey: ['acquire', 'search', mamQuery, effectiveHardcoverId],
    queryFn: () =>
      api.acquireSearch({
        q: mamQuery,
        hardcover_id: effectiveHardcoverId,
      }),
    enabled: mamQuery.length > 0,
  })

  const wtrQuery = useQuery({
    queryKey: ['hardcover', 'wtr'],
    queryFn: api.getHardcoverWTR,
    enabled: tab === 'wtr',
  })

  const downloadsQuery = useQuery({
    queryKey: ['downloads'],
    queryFn: api.listDownloads,
    refetchInterval: (query) => {
      const list = query.state.data ?? []
      const hasActive = list.some(
        (d) => d.status === 'queued' || d.status === 'downloading' || d.status === 'importing',
      )
      return hasActive ? 3500 : tab === 'downloads' ? 12000 : false
    },
  })

  const startDownloadMutation = useMutation({
    mutationFn: (release: ProwlarrRelease) =>
      api.startDownload({
        release_title: release.title,
        indexer_name: release.indexer_name,
        prowlarr_guid: release.guid,
        download_url: release.download_url,
        hardcover_id: effectiveHardcoverId,
        hardcover_edition_id: anchoredEditionId ?? anchoredBook?.default_edition_id ?? undefined,
        hardcover_title: anchoredBook?.title,
        target_shelf_id: targetShelfId || undefined,
      }),
    onSuccess: (_res, release) => {
      setQueuedGuids((prev) => ({ ...prev, [release.guid]: true }))
      void qc.invalidateQueries({ queryKey: ['downloads'] })
    },
  })

  const deleteDownloadMutation = useMutation({
    mutationFn: (id: string) => api.deleteDownload(id),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['downloads'] })
    },
  })

  const switchTab = (next: AcquireTab) => {
    setTab(next)
    const sp = new URLSearchParams(searchParams)
    if (next === 'search') sp.delete('tab')
    else sp.set('tab', next)
    setSearchParams(sp, { replace: true })
  }

  const handleHcSubmit = (e: FormEvent) => {
    e.preventDefault()
    if (!hcInput.trim()) return
    setHcQuery(hcInput.trim())
  }

  const handleMamSubmit = (e: FormEvent) => {
    e.preventDefault()
    if (!mamInput.trim()) return
    setMamQuery(mamInput.trim())
  }

  const searchMamForHardcoverBook = (book: HardcoverBook, editionId?: number | null) => {
    const firstAuthor = book.authors?.[0]?.name ?? ''
    const query = [book.title, firstAuthor].filter(Boolean).join(' ')
    setAnchoredBook(book)
    setAnchoredEditionId(editionId ?? book.default_edition_id ?? undefined)
    setMamInput(query)
    setMamQuery(query)
    switchTab('search')
  }

  const downloads = downloadsQuery.data ?? []
  const needsReviewCount = downloads.filter((d) => d.status === 'needs_review').length
  const activeDownloadCount = downloads.filter(
    (d) => d.status === 'queued' || d.status === 'downloading' || d.status === 'importing',
  ).length

  return (
    <div className="max-w-[960px] space-y-8">
      {/* Header */}
      <header className="space-y-4">
        <h1 className="font-display font-semibold text-3xl sm:text-[34px] leading-tight tracking-tight">
          Acquire
        </h1>

        {/* Config warning */}
        {statusQuery.data &&
          (!statusQuery.data.prowlarr_configured || !statusQuery.data.qbit_configured) && (
            <div className="flex items-start gap-2.5 rounded-xl border border-warning-border bg-warning-soft px-4 py-3 text-sm text-warning-fg">
              <AlertCircle className="h-4 w-4 mt-0.5 shrink-0" />
              <div>
                <p className="font-semibold">Set up search and downloads</p>
                <p className="mt-0.5">
                  {!statusQuery.data.prowlarr_configured &&
                    'Prowlarr is not configured in server settings. '}
                  {!statusQuery.data.qbit_configured &&
                    'qBittorrent is not configured in server settings. '}
                  Update the environment variables or config.yaml on the Spine server.
                </p>
              </div>
            </div>
          )}

        {/* Tabs */}
        <div role="group" aria-label="Acquire" className="flex flex-wrap gap-x-3 border-b border-border text-xs sm:gap-x-6 sm:text-sm">
          {tabs.map(({ value, label }) => (
            <button
              key={value}
              type="button"
              onClick={() => switchTab(value)}
              aria-pressed={tab === value}
              className={`-mb-px cursor-pointer border-b-2 py-2.5 font-semibold transition-colors ${
                tab === value
                  ? 'border-primary text-primary'
                  : 'border-transparent text-fg-muted hover:border-border-strong hover:text-fg'
              }`}
            >
              {label}
              {value === 'downloads' && (activeDownloadCount > 0 || needsReviewCount > 0) && (
                <span className={`ml-1.5 font-normal tabular-nums ${needsReviewCount > 0 ? 'text-warning-fg' : 'text-fg-muted'}`}>
                  {needsReviewCount > 0 ? `${needsReviewCount} to review` : activeDownloadCount}
                </span>
              )}
            </button>
          ))}
        </div>
      </header>

      {/* TAB 1: FIND & DOWNLOAD */}
      {tab === 'search' && (
        <div className="space-y-9">
          {/* Optional Hardcover anchor */}
          <section className="space-y-4">
            <div className="flex flex-wrap items-baseline justify-between gap-2">
              <div className="space-y-1">
                <h2 className="text-lg font-semibold text-fg">
                  Match a book on Hardcover <span className="text-sm font-normal text-fg-muted">(optional)</span>
                </h2>
                <p className="text-sm text-fg-muted">
                  Choose a book to use its cover, description and series details when you import the EPUB.
                </p>
              </div>
              {(anchoredBook || urlHardcoverId) && (
                <button
                  type="button"
                  onClick={() => {
                    setAnchoredBook(null)
                    setAnchoredEditionId(undefined)
                    if (searchParams.has('hardcover_id')) {
                      const next = new URLSearchParams(searchParams)
                      next.delete('hardcover_id')
                      setSearchParams(next, { replace: true })
                    }
                  }}
                  className="inline-flex items-center gap-1 text-sm font-medium text-primary hover:underline cursor-pointer"
                >
                  <X className="h-3.5 w-3.5" />
                  Clear match
                </button>
              )}
            </div>

            {urlHardcoverId && !anchoredBook && urlHardcoverBookQuery.isLoading && (
              <div role="status" className="flex items-center gap-2 text-sm text-fg-muted">
                <Loader2 className="h-3.5 w-3.5 animate-spin shrink-0" />
                Loading Hardcover book #{urlHardcoverId}…
              </div>
            )}

            {urlHardcoverId && !anchoredBook && urlHardcoverBookQuery.isError && (
              <div className="flex items-center justify-between gap-2 rounded-lg border border-warning-border bg-warning-soft px-3.5 py-2 text-xs text-warning-fg">
                <span>
                  Matched to Hardcover #{urlHardcoverId}, but the book details couldn’t load:{' '}
                  {urlHardcoverBookQuery.error.message}
                </span>
              </div>
            )}

            {anchoredBook && (
              <div className="flex flex-wrap items-center justify-between gap-3 wrap-anywhere">
                <div className="flex items-center gap-3.5 min-w-0">
                  <BookCover src={anchoredBook.cover_url} title={anchoredBook.title} size="xs" />
                  <div className="min-w-0">
                    <div className="flex items-center gap-2 flex-wrap">
                      <p className="font-semibold text-fg">{anchoredBook.title}</p>
                      {anchoredBook.in_library && (
                        <Link
                          to={
                            anchoredBook.library_book_id
                              ? `/books/${anchoredBook.library_book_id}`
                              : '/'
                          }
                          className="inline-flex items-center gap-1 text-xs font-medium text-primary hover:underline"
                        >
                          <BookCheck className="h-3 w-3" />
                          In library
                        </Link>
                      )}
                    </div>
                    <p className="text-xs text-fg-muted">
                      {(anchoredBook.authors ?? []).map((a) => a.name).join(', ')}
                      {anchoredBook.series_name
                        ? ` · ${anchoredBook.series_name}${anchoredBook.series_index != null ? ` #${anchoredBook.series_index}` : ''}`
                        : ''}
                    </p>
                  </div>
                </div>
                <span className="text-xs text-fg-muted">
                  Hardcover #{anchoredBook.id}
                </span>
              </div>
            )}

            <form onSubmit={handleHcSubmit} className="grid gap-2.5 sm:grid-cols-[1fr_8rem]">
              <div className="relative min-w-0">
                <Search className="pointer-events-none absolute left-3 top-1/2 h-4 w-4 -translate-y-1/2 text-fg-subtle" />
                <input
                  type="text"
                  value={hcInput}
                  onChange={(e) => setHcInput(e.target.value)}
                  aria-label="Search Hardcover by title, author or series"
                  placeholder="Title, author or series"
                  className="w-full rounded-lg border border-border bg-surface py-2.5 pl-9 pr-3 text-sm text-fg placeholder:text-fg-subtle focus:border-primary"
                />
              </div>
              <button
                type="submit"
                disabled={!hcInput.trim() || hcSearchQuery.isFetching}
                className="inline-flex items-center justify-center gap-1.5 rounded-lg border border-border-strong px-3 py-2.5 text-sm font-semibold text-primary hover:bg-fill-hover disabled:opacity-50 transition-colors cursor-pointer"
              >
                {hcSearchQuery.isFetching && <Loader2 className="h-4 w-4 animate-spin" />}
                Find book
              </button>
            </form>

            {hcQuery && (
              <div>
                {hcSearchQuery.isLoading ? (
                  <div className="py-4 text-xs text-fg-muted flex items-center gap-2">
                    <Loader2 className="h-3.5 w-3.5 animate-spin" />
                    Searching Hardcover...
                  </div>
                ) : hcSearchQuery.isError ? (
                  <p className="text-xs text-danger-fg">{hcSearchQuery.error.message}</p>
                ) : (hcSearchQuery.data ?? []).length === 0 ? (
                  <p className="text-xs text-fg-muted">No Hardcover matches for “{hcQuery}”.</p>
                ) : (
                  <div className="grid gap-x-8 gap-y-5 md:grid-cols-2 max-h-80 overflow-y-auto p-1">
                    {(hcSearchQuery.data ?? []).map((book) => (
                      <div
                        key={book.id}
                        className="flex min-w-0 items-center justify-between gap-3"
                      >
                        <div className="flex items-center gap-3 min-w-0">
                          <BookCover src={book.cover_url} title={book.title} size="xs" />
                          <div className="min-w-0">
                            <div className="flex flex-wrap items-center gap-x-2">
                              <p className="text-sm font-semibold text-fg line-clamp-2 wrap-anywhere">{book.title}</p>
                              {book.in_library && (
                                <Link
                                  to={book.library_book_id ? `/books/${book.library_book_id}` : '/'}
                                  className="inline-flex items-center gap-1 text-xs font-medium text-primary hover:underline"
                                >
                                  <BookCheck className="h-3 w-3" />
                                  In library
                                </Link>
                              )}
                            </div>
                            <p className="text-xs text-fg-muted truncate">
                              {(book.authors ?? []).map((a) => a.name).join(', ')}
                              {book.published_year ? ` (${book.published_year})` : ''}
                            </p>
                          </div>
                        </div>
                        <button
                          type="button"
                          onClick={() => searchMamForHardcoverBook(book)}
                          className="shrink-0 cursor-pointer py-2 text-sm font-semibold text-primary hover:underline"
                        >
                          Search MAM
                        </button>
                      </div>
                    ))}
                  </div>
                )}
              </div>
            )}
          </section>

          {/* Step 2: Direct Prowlarr / MAM Search & Ranked Releases */}
          <section className="space-y-4 border-t border-border pt-8">
            <div className="flex flex-wrap items-end justify-between gap-3">
              <div className="space-y-1">
                <h2 className="text-lg font-semibold text-fg">Find a release</h2>
                <p className="text-sm text-fg-muted">
                  Search MyAnonamouse (MAM) through Prowlarr. Downloads go to qBittorrent.
                </p>
              </div>

              <div className="flex max-w-full items-center gap-2">
                <label className="shrink-0 text-sm text-fg-muted" htmlFor="acquire-target-shelf">
                  Add to shelf
                </label>
                <select
                  id="acquire-target-shelf"
                  value={targetShelfId}
                  onChange={(e) => setTargetShelfId(e.target.value)}
                  className="min-w-0 max-w-48 rounded-lg border border-border bg-surface px-2.5 py-1.5 text-sm text-fg focus:border-primary"
                >
                  <option value="">No shelf</option>
                  {shelves.map((s) => (
                    <option key={s.id} value={s.id}>
                      {s.name}
                      {s.is_shared ? ' (Shared)' : ''}
                    </option>
                  ))}
                </select>
              </div>
            </div>

            <form onSubmit={handleMamSubmit} className="grid gap-2.5 sm:grid-cols-[1fr_8rem]">
              <div className="relative min-w-0">
                <Search className="pointer-events-none absolute left-3 top-1/2 h-4 w-4 -translate-y-1/2 text-fg-subtle" />
                <input
                  type="text"
                  value={mamInput}
                  onChange={(e) => setMamInput(e.target.value)}
                  aria-label="Search MyAnonamouse for releases"
                  placeholder="Title or author, e.g. Dune"
                  className="w-full rounded-lg border border-border bg-surface py-2.5 pl-9 pr-3 text-sm text-fg placeholder:text-fg-subtle focus:border-primary"
                />
              </div>
              <button
                type="submit"
                disabled={!mamInput.trim() || mamSearchQuery.isFetching}
                className="inline-flex items-center justify-center gap-1.5 rounded-lg bg-primary px-3 py-2.5 text-sm font-semibold text-primary-fg hover:bg-primary-hover disabled:opacity-50 transition-colors cursor-pointer"
              >
                {mamSearchQuery.isFetching && <Loader2 className="h-4 w-4 animate-spin" />}
                Search MAM
              </button>
            </form>

            {startDownloadMutation.isError && (
              <p className="rounded-lg border border-danger-border bg-danger-soft px-3.5 py-2.5 text-sm text-danger-fg">
                Download failed: {startDownloadMutation.error.message}
              </p>
            )}

            {mamQuery && (
              <div className="overflow-x-auto">
                {mamSearchQuery.isLoading ? (
                  <div className="flex items-center justify-center py-14 text-sm text-fg-muted gap-2">
                    <Loader2 className="h-4 w-4 animate-spin" />
                    Searching for “{mamQuery}”…
                  </div>
                ) : mamSearchQuery.isError ? (
                  <div className="p-5 text-sm text-danger-fg">{mamSearchQuery.error.message}</div>
                ) : (mamSearchQuery.data ?? []).length === 0 ? (
                  <div className="p-10 text-center text-sm text-fg-muted">
                    No releases found for “{mamQuery}”. Try fewer words or leave out the subtitle.
                  </div>
                ) : (
                  <table className="w-full text-left text-sm max-md:block">
                    <thead className="max-md:sr-only">
                      <tr className="border-b border-border text-xs text-fg-muted">
                        <th className="py-2.5 pr-4">Release</th>
                        <th className="px-3 py-2.5">Details</th>
                        <th className="px-3 py-2.5 text-right">Size</th>
                        <th className="px-3 py-2.5 text-right">Seeders</th>
                        <th className="py-2.5 pl-3 text-right">Action</th>
                      </tr>
                    </thead>
                    <tbody className="divide-y divide-border max-md:block">
                      {(mamSearchQuery.data ?? []).map((rel) => {
                        const isEpub =
                          rel.format?.toLowerCase() === 'epub' ||
                          rel.title.toLowerCase().includes('epub')
                        const isQueued = Boolean(queuedGuids[rel.guid])
                        return (
                          <tr key={rel.guid} className="hover:bg-fill-row-hover max-md:flex max-md:flex-wrap max-md:items-center max-md:gap-x-3 max-md:gap-y-2 max-md:py-4">
                            <td className="w-full wrap-anywhere md:w-auto md:max-w-md md:py-3 md:pr-4">
                              <div className="min-w-0">
                                <p className="font-semibold text-fg leading-snug">
                                  {rel.title}
                                </p>
                                <p className="mt-0.5 text-xs text-fg-subtle">
                                  {rel.indexer_name}
                                  {rel.info_url && (
                                    <>
                                      {' · '}
                                      <a
                                        href={rel.info_url}
                                        target="_blank"
                                        rel="noreferrer"
                                        className="inline-flex items-center gap-0.5 text-fg-muted hover:text-fg hover:underline"
                                      >
                                        Info
                                        <ExternalLink className="h-3 w-3" />
                                      </a>
                                    </>
                                  )}
                                </p>
                              </div>
                            </td>
                            <td className="text-xs md:px-3 md:py-3">
                              <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
                                {isEpub && (
                                  <span className="font-semibold text-primary">
                                    EPUB
                                  </span>
                                )}
                                {!isEpub && rel.format && (
                                  <span className="text-fg-muted uppercase">
                                    {rel.format}
                                  </span>
                                )}
                                {rel.freeleech && (
                                  <span className="font-semibold text-success-fg">
                                    Freeleech
                                  </span>
                                )}
                                {rel.vip && (
                                  <span className="font-semibold text-warning-fg">
                                    VIP
                                  </span>
                                )}
                                {rel.in_library && (
                                  <span className="whitespace-nowrap text-fg-muted">
                                    In library
                                  </span>
                                )}
                              </div>
                            </td>
                            <td className="text-right text-xs text-fg-muted whitespace-nowrap tabular-nums md:px-3 md:py-3">
                              {formatBytes(rel.size_bytes)}
                            </td>
                            <td className="text-right text-xs whitespace-nowrap tabular-nums md:px-3 md:py-3">
                              <span
                                className={
                                  rel.seeders > 0 ? 'font-medium text-success-fg' : 'text-fg-subtle'
                                }
                              >
                                {rel.seeders}<span className="md:hidden"> {rel.seeders === 1 ? 'seeder' : 'seeders'}</span>
                              </span>
                            </td>
                            <td className="ml-auto text-right whitespace-nowrap md:py-3 md:pl-3">
                              {isQueued ? (
                                <button
                                  type="button"
                                  onClick={() => switchTab('downloads')}
                                  className="inline-flex items-center gap-1 py-1.5 text-sm font-medium text-primary hover:underline cursor-pointer"
                                >
                                  <Check className="h-3.5 w-3.5" />
                                  Queued
                                </button>
                              ) : (
                                <button
                                  type="button"
                                  disabled={startDownloadMutation.isPending}
                                  onClick={() => startDownloadMutation.mutate(rel)}
                                  className="inline-flex items-center gap-1.5 rounded-lg bg-primary px-3 py-1.5 text-xs font-medium text-primary-fg hover:bg-primary-hover disabled:opacity-50 transition-colors cursor-pointer"
                                >
                                  <DownloadIcon className="h-3.5 w-3.5" />
                                  Download
                                </button>
                              )}
                            </td>
                          </tr>
                        )
                      })}
                    </tbody>
                  </table>
                )}
              </div>
            )}
          </section>
        </div>
      )}

      {/* TAB 2: HARDCOVER WANT TO READ */}
      {tab === 'wtr' && (
        <section className="space-y-4">
          {wtrQuery.isLoading ? (
            <div className="flex items-center justify-center py-16 text-sm text-fg-muted gap-2">
              <Loader2 className="h-4 w-4 animate-spin" />
              Loading your Hardcover shelf…
            </div>
          ) : wtrQuery.isError ? (
            <div className="rounded-xl border border-danger-border bg-danger-soft p-5 space-y-2 text-sm text-danger-fg">
              <p className="font-medium">Could not load your Want to Read shelf from Hardcover</p>
              <p className="text-xs opacity-90">{wtrQuery.error.message}</p>
              <Link
                to="/settings"
                className="inline-block pt-1 text-xs font-medium underline hover:opacity-80"
              >
                Check your Hardcover API token in Settings
              </Link>
            </div>
          ) : (wtrQuery.data ?? []).length === 0 ? (
            <div className="space-y-1">
              <h2 className="text-lg font-semibold text-fg">Your shelf is empty</h2>
              <p className="text-sm text-fg-muted">
                Mark a book as “Want to Read” on Hardcover to find it here.
              </p>
            </div>
          ) : (
            <div className="grid gap-x-6 gap-y-8 sm:grid-cols-2 xl:grid-cols-3">
              <h2 className="col-span-full text-lg font-semibold text-fg">Want to read on Hardcover</h2>
              {(wtrQuery.data ?? []).map((item) => {
                const { book } = item
                return (
                  <article
                    key={`${book.id}-${item.edition_id ?? 'default'}`}
                    className="flex min-w-0 gap-3.5"
                  >
                    <BookCover src={book.cover_url} title={book.title} size="sm" />
                    <div className="min-w-0 flex-1 flex flex-col justify-between gap-2">
                      <div>
                        <h3 className="text-sm font-semibold text-fg leading-snug line-clamp-2">
                          {book.title}
                        </h3>
                        <p className="text-xs text-fg-muted truncate mt-0.5">
                          {(book.authors ?? []).map((a) => a.name).join(', ') || 'Unknown author'}
                        </p>
                        {book.series_name && (
                          <p className="text-xs text-fg-subtle truncate mt-0.5">
                            {book.series_name}
                            {book.series_index != null ? ` #${book.series_index}` : ''}
                          </p>
                        )}
                      </div>

                      <div className="flex flex-wrap items-center justify-between gap-2 pt-1">
                        {book.in_library ? (
                          <Link
                            to={book.library_book_id ? `/books/${book.library_book_id}` : '/'}
                            className="inline-flex items-center gap-1 py-1.5 text-sm font-medium text-primary hover:underline"
                          >
                            <BookCheck className="h-3.5 w-3.5" />
                            In library
                          </Link>
                        ) : (
                          <button
                            type="button"
                            onClick={() => searchMamForHardcoverBook(book, item.edition_id)}
                            className="inline-flex items-center gap-1.5 py-1.5 text-sm font-medium text-primary hover:underline cursor-pointer"
                          >
                            <Search className="h-3.5 w-3.5" />
                            Search MAM
                          </button>
                        )}
                        {book.published_year && (
                          <span className="text-xs text-fg-subtle tabular-nums">
                            {book.published_year}
                          </span>
                        )}
                      </div>
                    </div>
                  </article>
                )
              })}
            </div>
          )}
        </section>
      )}

      {/* TAB 3: DOWNLOADS */}
      {tab === 'downloads' && (
        <section className="space-y-4">
          {deleteDownloadMutation.isError && (
            <p role="alert" className="text-sm text-danger-fg">{deleteDownloadMutation.error.message}</p>
          )}
          {downloadsQuery.isLoading ? (
            <div className="flex items-center justify-center py-16 text-sm text-fg-muted gap-2">
              <Loader2 className="h-4 w-4 animate-spin" />
              Loading downloads...
            </div>
          ) : downloadsQuery.isError ? (
            <div className="rounded-xl border border-danger-border bg-danger-soft p-5 text-sm text-danger-fg">
              {downloadsQuery.error.message}
            </div>
          ) : downloads.length === 0 ? (
            <div className="space-y-1">
              <h2 className="text-lg font-semibold text-fg">No downloads yet</h2>
              <p className="text-sm text-fg-muted">
                Choose a release in Search to send it to qBittorrent and follow its progress here.
              </p>
            </div>
          ) : (
            <div className="divide-y divide-border">
              {downloads.map((dl) => {
                const pct = normalizePercent(dl.progress)
                const isActive =
                  dl.status === 'queued' ||
                  dl.status === 'downloading' ||
                  dl.status === 'importing'
                return (
                  <div key={dl.id} className="space-y-3 py-5 first:pt-0 wrap-anywhere">
                    <div className="flex flex-wrap items-start justify-between gap-3">
                      <div className="min-w-0 grow basis-64">
                        <p className="font-semibold text-fg">{dl.hardcover_title || dl.release_title}</p>
                        {dl.hardcover_title && dl.hardcover_title !== dl.release_title && (
                          <p className="mt-0.5 text-xs text-fg-muted truncate">
                            {dl.release_title}
                          </p>
                        )}
                        <p className="mt-1 flex flex-wrap items-baseline gap-x-3 text-xs text-fg-muted">
                          <DownloadStatus status={dl.status} />
                          <span>{dl.indexer_name || 'Prowlarr'} · Started {formatDateTime(dl.created_at)}</span>
                        </p>
                      </div>

                      <div className="flex flex-wrap items-center gap-2">
                        {dl.status === 'needs_review' && (
                          <button
                            type="button"
                            onClick={() => setReviewDownload(dl)}
                            className="inline-flex items-center gap-1.5 rounded-lg bg-primary px-3 py-2 text-sm font-medium text-primary-fg hover:bg-primary-hover transition-colors cursor-pointer"
                          >
                            <FolderSearch className="h-3.5 w-3.5" />
                            Review & import ({(dl.candidate_files ?? []).length})
                          </button>
                        )}

                        {dl.status === 'completed' && dl.book_id && (
                          <Link
                            to={`/books/${dl.book_id}`}
                            className="inline-flex items-center gap-1 py-2 text-sm font-medium text-primary hover:underline"
                          >
                            Open book
                          </Link>
                        )}

                        <button
                          type="button"
                          title="Remove download record"
                          aria-label={`Remove download record for ${dl.hardcover_title || dl.release_title}`}
                          disabled={deleteDownloadMutation.isPending}
                          onClick={() => deleteDownloadMutation.mutate(dl.id)}
                          className="rounded-lg p-2.5 text-fg-subtle hover:bg-danger-soft hover:text-danger-fg transition-colors cursor-pointer"
                        >
                          <Trash2 className="h-3.5 w-3.5" />
                        </button>
                      </div>
                    </div>

                    {isActive && (
                      <div className="flex items-center gap-3">
                        <div className="flex-1 h-1.5 overflow-hidden rounded-full bg-fill-muted">
                          <div
                            className="h-full rounded-full bg-primary transition-all"
                            style={{ width: `${Math.max(pct, 4)}%` }}
                          />
                        </div>
                        <span className="text-xs text-fg-muted tabular-nums w-12 text-right">
                          {formatPercent(dl.progress)}
                        </span>
                      </div>
                    )}

                    {dl.error_message && (
                      <p className="rounded-lg border border-danger-border bg-danger-soft px-3 py-2 text-xs text-danger-fg">
                        {dl.error_message}
                      </p>
                    )}
                  </div>
                )
              })}
            </div>
          )}
        </section>
      )}

      <ReviewImportModal
        key={reviewDownload?.id}
        download={reviewDownload}
        onClose={() => setReviewDownload(null)}
        shelves={shelves}
      />
    </div>
  )
}

function DownloadStatus({ status }: { status: string }) {
  switch (status) {
    case 'completed':
      return (
        <span className="font-semibold text-success-fg">
          Completed
        </span>
      )
    case 'needs_review':
      return (
        <span className="font-semibold text-warning-fg">
          Needs review
        </span>
      )
    case 'failed':
      return (
        <span className="font-semibold text-danger-fg">
          Failed
        </span>
      )
    case 'importing':
      return (
        <span className="font-semibold text-primary">
          Importing
        </span>
      )
    case 'downloading':
      return (
        <span className="font-semibold text-primary">
          Downloading
        </span>
      )
    default:
      return (
        <span className="font-semibold text-fg-muted capitalize">
          {status}
        </span>
      )
  }
}
