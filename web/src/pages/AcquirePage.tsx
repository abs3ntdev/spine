import { useEffect, useState, type FormEvent } from 'react'
import { Link, useSearchParams } from 'react-router'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  AlertCircle,
  BookCheck,
  Bookmark,
  Check,
  Download as DownloadIcon,
  ExternalLink,
  FolderSearch,
  Loader2,
  Search,
  Sparkles,
  Trash2,
  X,
} from 'lucide-react'
import { BookCover } from '../components/BookCover'
import { ReviewImportModal } from '../components/ReviewImportModal'
import { api } from '../lib/api'
import { formatBytes, formatDateTime, formatPercent, normalizePercent } from '../lib/format'
import type { Download, HardcoverBook, ProwlarrRelease } from '../lib/types'

type AcquireTab = 'search' | 'wtr' | 'downloads'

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
    <div className="space-y-7">
      {/* Header */}
      <header className="space-y-4 border-b border-border pb-5">
        <div className="space-y-1">
          <h1 className="font-display text-3xl sm:text-[34px] tracking-[-0.02em] text-fg leading-tight">
            Acquire
          </h1>
          <p className="text-sm text-fg-muted">
            Anchor metadata from Hardcover, search MyAnonamouse via Prowlarr, and track imports from
            qBittorrent.
          </p>
        </div>

        {/* Config warning */}
        {statusQuery.data &&
          (!statusQuery.data.prowlarr_configured || !statusQuery.data.qbit_configured) && (
            <div className="flex items-start gap-2.5 rounded-xl border border-warning-border bg-warning-soft px-4 py-3 text-sm text-warning-fg">
              <AlertCircle className="h-4 w-4 mt-0.5 shrink-0" />
              <div>
                <p className="font-medium">Integration setup incomplete</p>
                <p className="text-xs opacity-90 mt-0.5">
                  {!statusQuery.data.prowlarr_configured &&
                    'Prowlarr is not configured in server settings. '}
                  {!statusQuery.data.qbit_configured &&
                    'qBittorrent is not configured in server settings. '}
                  Configure environment variables or config.yaml on the Spine server to enable
                  searching and downloading.
                </p>
              </div>
            </div>
          )}

        {/* Tabs */}
        <div className="flex flex-wrap gap-6 pt-1 -mb-5">
          <button
            type="button"
            onClick={() => switchTab('search')}
            className={`pb-3 text-sm font-medium border-b-2 transition-colors cursor-pointer ${
              tab === 'search'
                ? 'border-fg text-fg'
                : 'border-transparent text-fg-muted hover:text-fg'
            }`}
          >
            Find & download
          </button>

          <button
            type="button"
            onClick={() => switchTab('wtr')}
            className={`inline-flex items-center gap-1.5 pb-3 text-sm font-medium border-b-2 transition-colors cursor-pointer ${
              tab === 'wtr'
                ? 'border-fg text-fg'
                : 'border-transparent text-fg-muted hover:text-fg'
            }`}
          >
            <Bookmark className="h-3.5 w-3.5" />
            Hardcover Want to Read
          </button>

          <button
            type="button"
            onClick={() => switchTab('downloads')}
            className={`inline-flex items-center gap-2 pb-3 text-sm font-medium border-b-2 transition-colors cursor-pointer ${
              tab === 'downloads'
                ? 'border-fg text-fg'
                : 'border-transparent text-fg-muted hover:text-fg'
            }`}
          >
            Downloads
            {(activeDownloadCount > 0 || needsReviewCount > 0) && (
              <span
                className={`rounded-full px-2 py-0.5 font-mono text-[11px] tabular-nums ${
                  needsReviewCount > 0
                    ? 'border border-warning-border bg-warning-soft text-warning-fg'
                    : 'bg-fill-muted text-fg'
                }`}
              >
                {needsReviewCount > 0 ? `${needsReviewCount} review` : activeDownloadCount}
              </span>
            )}
          </button>
        </div>
      </header>

      {/* TAB 1: FIND & DOWNLOAD */}
      {tab === 'search' && (
        <div className="space-y-8">
          {/* Optional Hardcover anchor */}
          <section className="rounded-xl border border-border bg-surface-raised p-5 space-y-4">
            <div className="flex flex-wrap items-baseline justify-between gap-2">
              <div>
                <h2 className="font-display text-lg text-fg">
                  1. Anchor Hardcover metadata (optional)
                </h2>
                <p className="text-xs text-fg-muted">
                  Attach a Hardcover book before downloading so the imported EPUB automatically gets
                  clean series info, cover art, and description.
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
                  className="inline-flex items-center gap-1 text-xs font-medium text-fg-muted hover:text-danger-fg cursor-pointer"
                >
                  <X className="h-3.5 w-3.5" />
                  Clear anchor
                </button>
              )}
            </div>

            {urlHardcoverId && !anchoredBook && urlHardcoverBookQuery.isLoading && (
              <div className="flex items-center gap-2 rounded-lg border border-border bg-surface-sunken px-3.5 py-2.5 text-xs text-fg-muted">
                <Loader2 className="h-3.5 w-3.5 animate-spin shrink-0" />
                Loading Hardcover metadata #{urlHardcoverId}...
              </div>
            )}

            {urlHardcoverId && !anchoredBook && urlHardcoverBookQuery.isError && (
              <div className="flex items-center justify-between gap-2 rounded-lg border border-warning-border bg-warning-soft px-3.5 py-2 text-xs text-warning-fg">
                <span>
                  Anchored to Hardcover #{urlHardcoverId} (could not load full metadata:{' '}
                  {urlHardcoverBookQuery.error.message})
                </span>
              </div>
            )}

            {anchoredBook && (
              <div className="flex flex-wrap items-center justify-between gap-4 rounded-lg border border-border-strong bg-surface-sunken p-3.5">
                <div className="flex items-center gap-3.5 min-w-0">
                  <BookCover src={anchoredBook.cover_url} title={anchoredBook.title} size="xs" />
                  <div className="min-w-0">
                    <div className="flex items-center gap-2 flex-wrap">
                      <p className="text-sm font-medium text-fg">{anchoredBook.title}</p>
                      {anchoredBook.in_library && (
                        <Link
                          to={
                            anchoredBook.library_book_id
                              ? `/books/${anchoredBook.library_book_id}`
                              : '/'
                          }
                          className="inline-flex items-center gap-1 rounded-full border border-success-border bg-success-soft px-2 py-0.5 text-[11px] font-medium text-success-fg"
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
                <span className="inline-flex items-center gap-1 font-mono text-xs text-fg-muted">
                  <Sparkles className="h-3.5 w-3.5" />
                  Hardcover #{anchoredBook.id}
                </span>
              </div>
            )}

            <form onSubmit={handleHcSubmit} className="flex gap-2">
              <div className="relative flex-1">
                <Search className="pointer-events-none absolute left-3 top-1/2 h-4 w-4 -translate-y-1/2 text-fg-subtle" />
                <input
                  type="text"
                  value={hcInput}
                  onChange={(e) => setHcInput(e.target.value)}
                  placeholder="Search Hardcover by title, author, or series..."
                  className="w-full rounded-lg border border-border bg-surface py-2 pl-9 pr-3 text-sm text-fg placeholder:text-fg-subtle focus:border-border-strong focus:outline-none"
                />
              </div>
              <button
                type="submit"
                disabled={!hcInput.trim() || hcSearchQuery.isFetching}
                className="inline-flex items-center gap-1.5 rounded-lg border border-border bg-surface-raised px-4 py-2 text-sm font-medium text-fg hover:bg-fill-hover disabled:opacity-50 transition-colors cursor-pointer"
              >
                {hcSearchQuery.isFetching ? (
                  <Loader2 className="h-4 w-4 animate-spin" />
                ) : (
                  'Find book'
                )}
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
                  <div className="grid gap-2.5 sm:grid-cols-2 max-h-80 overflow-y-auto pt-1">
                    {(hcSearchQuery.data ?? []).map((book) => (
                      <div
                        key={book.id}
                        className="flex items-center justify-between gap-3 rounded-lg border border-border bg-surface p-2.5"
                      >
                        <div className="flex items-center gap-3 min-w-0">
                          <BookCover src={book.cover_url} title={book.title} size="xs" />
                          <div className="min-w-0">
                            <div className="flex items-center gap-1.5">
                              <p className="text-sm font-medium text-fg truncate">{book.title}</p>
                              {book.in_library && (
                                <Link
                                  to={book.library_book_id ? `/books/${book.library_book_id}` : '/'}
                                  className="inline-flex items-center gap-0.5 rounded-full border border-success-border bg-success-soft px-2 py-0.5 text-[10px] font-medium text-success-fg shrink-0"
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
                          className="rounded-lg bg-primary px-2.5 py-1.5 text-xs font-medium text-primary-fg hover:bg-primary-hover shrink-0 transition-colors cursor-pointer"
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
          <section className="space-y-4">
            <div className="flex flex-wrap items-end justify-between gap-3">
              <div>
                <h2 className="font-display text-xl text-fg">
                  2. Search releases on MAM / Prowlarr
                </h2>
                <p className="text-xs text-fg-muted">
                  EPUB and Freeleech releases are highlighted for one-click sending to qBittorrent.
                </p>
              </div>

              <div className="flex items-center gap-2">
                <label className="text-xs text-fg-muted" htmlFor="acquire-target-shelf">
                  Target shelf:
                </label>
                <select
                  id="acquire-target-shelf"
                  value={targetShelfId}
                  onChange={(e) => setTargetShelfId(e.target.value)}
                  className="rounded-lg border border-border bg-surface px-2.5 py-1.5 text-xs text-fg focus:border-border-strong focus:outline-none"
                >
                  <option value="">None</option>
                  {shelves.map((s) => (
                    <option key={s.id} value={s.id}>
                      {s.name}
                      {s.is_shared ? ' (Shared)' : ''}
                    </option>
                  ))}
                </select>
              </div>
            </div>

            <form onSubmit={handleMamSubmit} className="flex gap-2">
              <div className="relative flex-1">
                <Search className="pointer-events-none absolute left-3 top-1/2 h-4 w-4 -translate-y-1/2 text-fg-subtle" />
                <input
                  type="text"
                  value={mamInput}
                  onChange={(e) => setMamInput(e.target.value)}
                  placeholder="Query MyAnonamouse / Prowlarr directly (e.g. Dune Frank Herbert)..."
                  className="w-full rounded-lg border border-border bg-surface py-2.5 pl-9 pr-3 text-sm text-fg placeholder:text-fg-subtle focus:border-border-strong focus:outline-none"
                />
              </div>
              <button
                type="submit"
                disabled={!mamInput.trim() || mamSearchQuery.isFetching}
                className="inline-flex items-center gap-2 rounded-lg bg-primary px-4 py-2.5 text-sm font-medium text-primary-fg hover:bg-primary-hover disabled:opacity-50 transition-colors cursor-pointer"
              >
                {mamSearchQuery.isFetching ? (
                  <Loader2 className="h-4 w-4 animate-spin" />
                ) : (
                  <Search className="h-4 w-4" />
                )}
                Search MAM
              </button>
            </form>

            {startDownloadMutation.isError && (
              <p className="rounded-lg border border-danger-border bg-danger-soft px-3.5 py-2.5 text-sm text-danger-fg">
                Download failed: {startDownloadMutation.error.message}
              </p>
            )}

            {mamQuery && (
              <div className="overflow-x-auto rounded-xl border border-border bg-surface-raised">
                {mamSearchQuery.isLoading ? (
                  <div className="flex items-center justify-center py-14 text-sm text-fg-muted gap-2">
                    <Loader2 className="h-4 w-4 animate-spin" />
                    Searching indexers for “{mamQuery}”...
                  </div>
                ) : mamSearchQuery.isError ? (
                  <div className="p-5 text-sm text-danger-fg">{mamSearchQuery.error.message}</div>
                ) : (mamSearchQuery.data ?? []).length === 0 ? (
                  <div className="p-10 text-center text-sm text-fg-muted">
                    No releases found for “{mamQuery}”. Try shortening the query or removing the
                    subtitle.
                  </div>
                ) : (
                  <table className="w-full text-left text-sm">
                    <thead>
                      <tr className="border-b border-border bg-surface-sunken text-xs font-medium text-fg-muted">
                        <th className="px-4 py-2.5">Release</th>
                        <th className="px-4 py-2.5">Badges</th>
                        <th className="px-4 py-2.5 text-right">Size</th>
                        <th className="px-4 py-2.5 text-right">Seeders</th>
                        <th className="px-4 py-2.5 text-right">Action</th>
                      </tr>
                    </thead>
                    <tbody className="divide-y divide-border">
                      {(mamSearchQuery.data ?? []).map((rel) => {
                        const isEpub =
                          rel.format?.toLowerCase() === 'epub' ||
                          rel.title.toLowerCase().includes('epub')
                        const isQueued = Boolean(queuedGuids[rel.guid])
                        return (
                          <tr key={rel.guid} className="hover:bg-fill-row-hover">
                            <td className="px-4 py-3 max-w-md">
                              <div className="min-w-0">
                                <p className="font-medium text-fg leading-snug break-words">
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
                            <td className="px-4 py-3 whitespace-nowrap">
                              <div className="flex flex-wrap items-center gap-1.5">
                                {isEpub && (
                                  <span className="rounded-md bg-fill-selected px-2 py-0.5 font-mono text-[11px] font-medium text-fg">
                                    EPUB
                                  </span>
                                )}
                                {!isEpub && rel.format && (
                                  <span className="rounded-md bg-fill-muted px-2 py-0.5 font-mono text-[11px] text-fg-muted uppercase">
                                    {rel.format}
                                  </span>
                                )}
                                {rel.freeleech && (
                                  <span className="rounded-md border border-success-border bg-success-soft px-2 py-0.5 font-mono text-[11px] font-medium text-success-fg">
                                    FL
                                  </span>
                                )}
                                {rel.vip && (
                                  <span className="rounded-md border border-warning-border bg-warning-soft px-2 py-0.5 font-mono text-[11px] font-medium text-warning-fg">
                                    VIP
                                  </span>
                                )}
                                {rel.in_library && (
                                  <span className="rounded-md border border-border bg-surface-sunken px-2 py-0.5 text-[11px] font-medium text-fg-muted">
                                    Owned
                                  </span>
                                )}
                              </div>
                            </td>
                            <td className="px-4 py-3 text-right font-mono text-xs text-fg-muted whitespace-nowrap tabular-nums">
                              {formatBytes(rel.size_bytes)}
                            </td>
                            <td className="px-4 py-3 text-right font-mono text-xs whitespace-nowrap tabular-nums">
                              <span
                                className={
                                  rel.seeders > 0 ? 'font-medium text-success-fg' : 'text-fg-subtle'
                                }
                              >
                                {rel.seeders}
                              </span>
                            </td>
                            <td className="px-4 py-3 text-right whitespace-nowrap">
                              {isQueued ? (
                                <button
                                  type="button"
                                  onClick={() => switchTab('downloads')}
                                  className="inline-flex items-center gap-1 rounded-lg border border-success-border bg-success-soft px-3 py-1.5 text-xs font-medium text-success-fg cursor-pointer"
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
              Fetching your Hardcover Want to Read shelf...
            </div>
          ) : wtrQuery.isError ? (
            <div className="rounded-xl border border-danger-border bg-danger-soft p-5 space-y-2 text-sm text-danger-fg">
              <p className="font-medium">Could not load Hardcover Want to Read</p>
              <p className="text-xs opacity-90">{wtrQuery.error.message}</p>
              <Link
                to="/settings"
                className="inline-block pt-1 text-xs font-medium underline hover:opacity-80"
              >
                Check your Hardcover API token in Settings
              </Link>
            </div>
          ) : (wtrQuery.data ?? []).length === 0 ? (
            <div className="rounded-xl border border-dashed border-border bg-surface-sunken/50 px-6 py-14 text-center space-y-2">
              <h2 className="font-display text-xl text-fg">Want to Read is empty</h2>
              <p className="text-sm text-fg-muted">
                Books marked “Want to Read” on your Hardcover profile will appear here for one-click
                acquisition.
              </p>
            </div>
          ) : (
            <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
              {(wtrQuery.data ?? []).map((item) => {
                const { book } = item
                return (
                  <article
                    key={`${book.id}-${item.edition_id ?? 'default'}`}
                    className="flex gap-3.5 rounded-xl border border-border bg-surface-raised p-3.5 hover:border-border-strong transition-colors"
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
                          <p className="text-[11px] text-fg-subtle truncate mt-0.5">
                            {book.series_name}
                            {book.series_index != null ? ` #${book.series_index}` : ''}
                          </p>
                        )}
                      </div>

                      <div className="flex items-center justify-between gap-2 pt-1">
                        {book.in_library ? (
                          <Link
                            to={book.library_book_id ? `/books/${book.library_book_id}` : '/'}
                            className="inline-flex items-center gap-1 rounded-full border border-success-border bg-success-soft px-2.5 py-1 text-xs font-medium text-success-fg hover:underline"
                          >
                            <BookCheck className="h-3.5 w-3.5" />
                            In library
                          </Link>
                        ) : (
                          <button
                            type="button"
                            onClick={() => searchMamForHardcoverBook(book, item.edition_id)}
                            className="inline-flex items-center gap-1.5 rounded-lg bg-primary px-3 py-1.5 text-xs font-medium text-primary-fg hover:bg-primary-hover transition-colors cursor-pointer"
                          >
                            <Search className="h-3.5 w-3.5" />
                            Search MAM
                          </button>
                        )}
                        {book.published_year && (
                          <span className="font-mono text-[11px] text-fg-subtle tabular-nums">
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
            <div className="rounded-xl border border-dashed border-border bg-surface-sunken/50 px-6 py-14 text-center space-y-2">
              <h2 className="font-display text-xl text-fg">No downloads yet</h2>
              <p className="text-sm text-fg-muted">
                Releases sent to qBittorrent from Find & Download appear here with live progress.
              </p>
            </div>
          ) : (
            <div className="divide-y divide-border rounded-xl border border-border bg-surface-raised overflow-hidden">
              {downloads.map((dl) => {
                const pct = normalizePercent(dl.progress)
                const isActive =
                  dl.status === 'queued' ||
                  dl.status === 'downloading' ||
                  dl.status === 'importing'
                return (
                  <div key={dl.id} className="p-4 space-y-3">
                    <div className="flex flex-wrap items-start justify-between gap-3">
                      <div className="min-w-0 flex-1">
                        <div className="flex items-center gap-2 flex-wrap">
                          <DownloadStatusBadge status={dl.status} />
                          <p className="font-medium text-sm text-fg break-words">
                            {dl.hardcover_title || dl.release_title}
                          </p>
                        </div>
                        {dl.hardcover_title && dl.hardcover_title !== dl.release_title && (
                          <p className="mt-0.5 text-xs text-fg-muted truncate">
                            {dl.release_title}
                          </p>
                        )}
                        <p className="mt-1 text-xs text-fg-subtle">
                          {dl.indexer_name || 'Prowlarr'} · Started {formatDateTime(dl.created_at)}
                        </p>
                      </div>

                      <div className="flex items-center gap-2 shrink-0">
                        {dl.status === 'needs_review' && (
                          <button
                            type="button"
                            onClick={() => setReviewDownload(dl)}
                            className="inline-flex items-center gap-1.5 rounded-lg bg-warning-solid px-3 py-1.5 text-xs font-medium text-white hover:opacity-90 transition-opacity cursor-pointer"
                          >
                            <FolderSearch className="h-3.5 w-3.5" />
                            Review & import ({(dl.candidate_files ?? []).length})
                          </button>
                        )}

                        {dl.status === 'completed' && dl.book_id && (
                          <Link
                            to={`/books/${dl.book_id}`}
                            className="inline-flex items-center gap-1 rounded-lg border border-border bg-surface px-3 py-1.5 text-xs font-medium text-fg hover:bg-fill-hover"
                          >
                            Open book
                          </Link>
                        )}

                        <button
                          type="button"
                          title="Remove download record"
                          disabled={deleteDownloadMutation.isPending}
                          onClick={() => deleteDownloadMutation.mutate(dl.id)}
                          className="rounded-lg border border-border bg-surface p-1.5 text-fg-subtle hover:border-danger-border hover:bg-danger-soft hover:text-danger-fg transition-colors cursor-pointer"
                        >
                          <Trash2 className="h-3.5 w-3.5" />
                        </button>
                      </div>
                    </div>

                    {isActive && (
                      <div className="flex items-center gap-3">
                        <div className="flex-1 h-1.5 overflow-hidden rounded-full bg-fill-muted">
                          <div
                            className="h-full rounded-full bg-fg transition-all"
                            style={{ width: `${Math.max(pct, 4)}%` }}
                          />
                        </div>
                        <span className="font-mono text-xs text-fg-muted tabular-nums w-12 text-right">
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

function DownloadStatusBadge({ status }: { status: string }) {
  switch (status) {
    case 'completed':
      return (
        <span className="rounded-full border border-success-border bg-success-soft px-2.5 py-0.5 text-[11px] font-medium text-success-fg">
          Completed
        </span>
      )
    case 'needs_review':
      return (
        <span className="rounded-full border border-warning-border bg-warning-soft px-2.5 py-0.5 text-[11px] font-medium text-warning-fg">
          Needs review
        </span>
      )
    case 'failed':
      return (
        <span className="rounded-full border border-danger-border bg-danger-soft px-2.5 py-0.5 text-[11px] font-medium text-danger-fg">
          Failed
        </span>
      )
    case 'importing':
      return (
        <span className="rounded-full border border-border-strong bg-fill-selected px-2.5 py-0.5 text-[11px] font-medium text-fg">
          Importing
        </span>
      )
    case 'downloading':
      return (
        <span className="rounded-full border border-border bg-fill-muted px-2.5 py-0.5 text-[11px] font-medium text-fg">
          Downloading
        </span>
      )
    default:
      return (
        <span className="rounded-full border border-border bg-surface-sunken px-2.5 py-0.5 text-[11px] font-medium text-fg-muted capitalize">
          {status}
        </span>
      )
  }
}
