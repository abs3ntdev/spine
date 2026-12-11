import { useEffect, useRef, useState, type ChangeEvent, type FormEvent } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  AlertCircle,
  Check,
  Image as ImageIcon,
  ImageUp,
  Link as LinkIcon,
  Loader2,
  Search,
} from 'lucide-react'
import { api } from '../lib/api'
import { formatAuthors } from '../lib/format'
import type { Book, BookDetail, CoverCandidate } from '../lib/types'
import { Modal } from './Modal'

interface CoverPickerModalProps {
  open: boolean
  onClose: () => void
  book: Book
  onApplied?: (updated: BookDetail) => void
}

type CoverSourceFilter = '' | 'hardcover' | 'openlibrary'

const SOURCE_TABS: { value: CoverSourceFilter; label: string }[] = [
  { value: '', label: 'All' },
  { value: 'hardcover', label: 'Hardcover' },
  { value: 'openlibrary', label: 'Open Library' },
]

function buildInitialQuery(book: Book): string {
  const author = formatAuthors(book)
  if (author && author !== 'Unknown author') {
    return `${book.title} ${author}`.trim()
  }
  return book.title.trim()
}

function formatSourceLabel(source: string): string {
  const s = source.toLowerCase()
  if (s === 'hardcover') return 'Hardcover'
  if (s === 'openlibrary') return 'Open Library'
  return source
}

export function CoverPickerModal({ open, onClose, book, onApplied }: CoverPickerModalProps) {
  const qc = useQueryClient()
  const fileInputRef = useRef<HTMLInputElement>(null)

  const [queryInput, setQueryInput] = useState(() => buildInitialQuery(book))
  const [submittedQuery, setSubmittedQuery] = useState(() => buildInitialQuery(book))
  const [source, setSource] = useState<CoverSourceFilter>('')
  const [customUrl, setCustomUrl] = useState('')
  const [applyingUrl, setApplyingUrl] = useState<string | null>(null)
  const [appliedUrl, setAppliedUrl] = useState<string | null>(null)
  const [localError, setLocalError] = useState<string | null>(null)
  const [dimensions, setDimensions] = useState<Record<string, { w: number; h: number }>>({})
  const [brokenUrls, setBrokenUrls] = useState<Record<string, boolean>>({})

  useEffect(() => {
    if (!open) return
    const q = buildInitialQuery(book)
    setQueryInput(q)
    setSubmittedQuery(q)
    setSource('')
    setCustomUrl('')
    setApplyingUrl(null)
    setAppliedUrl(null)
    setLocalError(null)
    setDimensions({})
    setBrokenUrls({})
    // Reset only when modal opens or targets a new book
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, book.id])

  const searchQuery = useQuery({
    queryKey: ['book', book.id, 'covers', submittedQuery, source],
    queryFn: () =>
      api.searchBookCovers(book.id, {
        q: submittedQuery || undefined,
        source: source || undefined,
      }),
    enabled: open && submittedQuery.length > 0,
    staleTime: 60_000,
  })

  const finishCoverUpdate = (updated: BookDetail, sourceUrl?: string) => {
    if (updated?.book) {
      qc.setQueryData(['book', book.id], updated)
    }
    void qc.invalidateQueries({ queryKey: ['book', book.id] })
    void qc.invalidateQueries({ queryKey: ['books'] })
    void qc.invalidateQueries({ queryKey: ['series'] })
    void qc.invalidateQueries({ queryKey: ['reading-log'] })
    onApplied?.(updated)
    if (sourceUrl) {
      setAppliedUrl(sourceUrl)
      window.setTimeout(() => {
        setApplyingUrl(null)
        setAppliedUrl(null)
        onClose()
      }, 360)
    } else {
      setApplyingUrl(null)
      onClose()
    }
  }

  const applyUrlMutation = useMutation({
    mutationFn: (url: string) => api.setBookCoverFromUrl(book.id, url),
    onMutate: (url) => {
      setLocalError(null)
      setApplyingUrl(url)
    },
    onSuccess: (updated, url) => {
      finishCoverUpdate(updated, url)
    },
    onError: (err) => {
      setApplyingUrl(null)
      setLocalError(err instanceof Error ? err.message : 'Failed to apply cover image.')
    },
  })

  const uploadFileMutation = useMutation({
    mutationFn: (file: File) => api.uploadBookCover(book.id, file),
    onMutate: () => {
      setLocalError(null)
    },
    onSuccess: (updated) => {
      finishCoverUpdate(updated)
    },
    onError: (err) => {
      setLocalError(err instanceof Error ? err.message : 'Failed to upload cover image.')
    },
  })

  const handleSearch = (e: FormEvent) => {
    e.preventDefault()
    const trimmed = queryInput.trim()
    if (!trimmed) return
    setBrokenUrls({})
    setSubmittedQuery(trimmed)
  }

  const handleApplyCustomUrl = (e: FormEvent) => {
    e.preventDefault()
    const trimmed = customUrl.trim()
    if (!trimmed) return
    applyUrlMutation.mutate(trimmed)
  }

  const handleFileChange = (e: ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0]
    e.target.value = ''
    if (!file) return
    if (!/\.(jpe?g|png|webp)$/i.test(file.name)) {
      setLocalError('Choose a .jpg, .jpeg, .png, or .webp image file.')
      return
    }
    uploadFileMutation.mutate(file)
  }

  const isBusy = applyUrlMutation.isPending || uploadFileMutation.isPending
  const rawCandidates = searchQuery.data?.candidates ?? []
  const visibleCandidates = rawCandidates.filter((c) => !brokenUrls[c.url])
  const searchErrors = searchQuery.data?.errors ?? []

  return (
    <Modal
      open={open}
      onClose={() => {
        if (!isBusy) onClose()
      }}
      title="Find cover"
      subtitle={`Search editions on Hardcover and Open Library for ${book.title}`}
      maxWidth="xl"
    >
      <div className="space-y-5">
        {/* Search Form & Source Filter */}
        <div className="space-y-3">
          <form onSubmit={handleSearch} className="flex gap-2">
            <div className="relative flex-1">
              <Search className="pointer-events-none absolute left-3 top-1/2 h-4 w-4 -translate-y-1/2 text-fg-subtle" />
              <input
                type="text"
                value={queryInput}
                onChange={(e) => setQueryInput(e.target.value)}
                placeholder="Search by title, author, or ISBN..."
                className="w-full rounded-lg border border-border bg-surface py-2 pl-9 pr-3 text-sm text-fg placeholder:text-fg-subtle focus:border-border-strong focus:outline-none"
              />
            </div>
            <button
              type="submit"
              disabled={!queryInput.trim() || searchQuery.isFetching}
              className="inline-flex items-center gap-1.5 rounded-lg bg-primary px-4 py-2 text-sm font-medium text-primary-fg hover:bg-primary-hover disabled:opacity-50 transition-colors cursor-pointer"
            >
              {searchQuery.isFetching ? (
                <Loader2 className="h-4 w-4 animate-spin" />
              ) : (
                'Search'
              )}
            </button>
          </form>

          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="inline-flex rounded-lg border border-border bg-surface-sunken p-0.5">
              {SOURCE_TABS.map((tab) => {
                const active = source === tab.value
                return (
                  <button
                    key={tab.label}
                    type="button"
                    onClick={() => setSource(tab.value)}
                    className={`rounded-md px-3 py-1 text-xs font-medium transition-colors cursor-pointer ${
                      active
                        ? 'bg-surface-raised text-fg shadow-xs ring-1 ring-border'
                        : 'text-fg-muted hover:text-fg'
                    }`}
                  >
                    {tab.label}
                  </button>
                )
              })}
            </div>

            {!searchQuery.isLoading && !searchQuery.isError && (
              <span className="font-mono text-xs text-fg-subtle tabular-nums">
                {visibleCandidates.length}{' '}
                {visibleCandidates.length === 1 ? 'cover' : 'covers'}
              </span>
            )}
          </div>
        </div>

        {/* Errors */}
        {localError && (
          <div className="flex items-start gap-2 rounded-lg border border-danger-border bg-danger-soft px-3.5 py-2.5 text-xs text-danger-fg">
            <AlertCircle className="mt-0.5 h-3.5 w-3.5 shrink-0" />
            <span>{localError}</span>
          </div>
        )}

        {searchErrors.length > 0 && (
          <div className="flex items-start gap-2 rounded-lg border border-warning-border bg-warning-soft px-3.5 py-2.5 text-xs text-warning-fg">
            <AlertCircle className="mt-0.5 h-3.5 w-3.5 shrink-0" />
            <div className="space-y-0.5">
              {searchErrors.map((err, idx) => (
                <p key={idx}>{err}</p>
              ))}
            </div>
          </div>
        )}

        {/* Candidates Grid */}
        {searchQuery.isLoading ? (
          <div className="grid grid-cols-3 sm:grid-cols-4 gap-3.5">
            {Array.from({ length: 8 }).map((_, idx) => (
              <div key={idx} className="space-y-2">
                <div className="aspect-[2/3] w-full animate-pulse rounded-lg border border-border bg-fill-muted" />
                <div className="h-3 w-3/4 animate-pulse rounded bg-fill-muted" />
                <div className="h-2.5 w-1/2 animate-pulse rounded bg-fill-muted" />
              </div>
            ))}
          </div>
        ) : searchQuery.isError ? (
          <div className="rounded-lg border border-danger-border bg-danger-soft px-4 py-3 text-sm text-danger-fg">
            {searchQuery.error.message}
          </div>
        ) : visibleCandidates.length === 0 ? (
          <div className="flex flex-col items-center justify-center rounded-xl border border-dashed border-border bg-surface-sunken/50 px-6 py-12 text-center space-y-2">
            <ImageIcon className="h-6 w-6 text-fg-subtle" />
            <p className="text-sm font-medium text-fg">No covers found</p>
            <p className="text-xs text-fg-muted max-w-sm">
              Try a shorter title, switch sources above, paste a direct image URL, or upload a local
              image below.
            </p>
          </div>
        ) : (
          <div className="grid grid-cols-3 sm:grid-cols-4 gap-3.5">
            {visibleCandidates.map((candidate: CoverCandidate, idx) => {
              const dim = dimensions[candidate.url]
              const isApplying = applyingUrl === candidate.url
              const isApplied = appliedUrl === candidate.url
              const editionLine =
                candidate.label ||
                [candidate.title, candidate.author].filter(Boolean).join(' · ')

              return (
                <button
                  key={`${candidate.url}-${idx}`}
                  type="button"
                  disabled={isBusy}
                  onClick={() => applyUrlMutation.mutate(candidate.url)}
                  className="group flex flex-col text-left rounded-lg border border-border bg-surface p-2 hover:border-border-strong hover:bg-fill-row-hover disabled:opacity-60 transition-colors cursor-pointer focus:outline-none focus:ring-2 focus:ring-primary/30"
                >
                  <div className="relative aspect-[2/3] w-full overflow-hidden rounded-[5px] border border-border bg-fill-muted">
                    <img
                      src={candidate.url}
                      alt={candidate.title || book.title}
                      loading="lazy"
                      onLoad={(e) => {
                        const img = e.currentTarget
                        if (img.naturalWidth <= 1 || img.naturalHeight <= 1) {
                          setBrokenUrls((prev) => ({ ...prev, [candidate.url]: true }))
                          return
                        }
                        setDimensions((prev) => ({
                          ...prev,
                          [candidate.url]: { w: img.naturalWidth, h: img.naturalHeight },
                        }))
                      }}
                      onError={() =>
                        setBrokenUrls((prev) => ({ ...prev, [candidate.url]: true }))
                      }
                      className="h-full w-full object-cover transition-transform duration-200 group-hover:scale-[1.02]"
                    />

                    {/* Source badge */}
                    <span className="absolute top-1.5 left-1.5 rounded bg-black/75 px-1.5 py-0.5 text-[10px] font-medium text-white backdrop-blur-[2px]">
                      {formatSourceLabel(candidate.source)}
                    </span>

                    {/* Auto-measured dimensions */}
                    {dim && (
                      <span className="absolute bottom-1.5 right-1.5 rounded bg-black/75 px-1.5 py-0.5 font-mono text-[10px] text-white tabular-nums backdrop-blur-[2px]">
                        {dim.w}×{dim.h}
                      </span>
                    )}

                    {/* Applying / Applied Overlay */}
                    {(isApplying || isApplied) && (
                      <div className="absolute inset-0 flex flex-col items-center justify-center gap-1.5 bg-black/65 text-white backdrop-blur-[1px]">
                        {isApplied ? (
                          <>
                            <span className="flex h-8 w-8 items-center justify-center rounded-full bg-success-solid text-white">
                              <Check className="h-4 w-4" />
                            </span>
                            <span className="text-[11px] font-medium">Updated</span>
                          </>
                        ) : (
                          <>
                            <Loader2 className="h-5 w-5 animate-spin" />
                            <span className="text-[11px] font-medium">Applying...</span>
                          </>
                        )}
                      </div>
                    )}
                  </div>

                  <div className="mt-2 min-w-0 space-y-0.5 px-0.5">
                    <p
                      title={candidate.title || book.title}
                      className="truncate text-xs font-medium text-fg"
                    >
                      {candidate.title || book.title}
                    </p>
                    <p title={editionLine} className="truncate text-[11px] text-fg-muted">
                      {editionLine || formatSourceLabel(candidate.source)}
                    </p>
                  </div>
                </button>
              )
            })}
          </div>
        )}

        {/* Footer Fallbacks: Paste URL + Upload Local File */}
        <div className="border-t border-border pt-4 space-y-3">
          <div className="flex flex-col sm:flex-row gap-2">
            <form onSubmit={handleApplyCustomUrl} className="flex flex-1 gap-2">
              <div className="relative flex-1">
                <LinkIcon className="pointer-events-none absolute left-3 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-fg-subtle" />
                <input
                  type="url"
                  value={customUrl}
                  onChange={(e) => setCustomUrl(e.target.value)}
                  placeholder="Paste direct image URL..."
                  className="w-full rounded-lg border border-border bg-surface py-1.5 pl-8 pr-3 text-xs text-fg placeholder:text-fg-subtle focus:border-border-strong focus:outline-none"
                />
              </div>
              <button
                type="submit"
                disabled={!customUrl.trim() || isBusy}
                className="inline-flex items-center gap-1.5 rounded-lg border border-border bg-surface-raised px-3 py-1.5 text-xs font-medium text-fg hover:bg-fill-hover disabled:opacity-50 transition-colors cursor-pointer shrink-0"
              >
                {applyUrlMutation.isPending && applyingUrl === customUrl.trim() ? (
                  <Loader2 className="h-3.5 w-3.5 animate-spin" />
                ) : null}
                Apply URL
              </button>
            </form>

            <div className="flex items-center sm:border-l sm:border-border sm:pl-2">
              <input
                ref={fileInputRef}
                type="file"
                accept=".jpg,.jpeg,.png,.webp,image/jpeg,image/png,image/webp"
                className="hidden"
                onChange={handleFileChange}
              />
              <button
                type="button"
                disabled={isBusy}
                onClick={() => fileInputRef.current?.click()}
                className="inline-flex w-full sm:w-auto items-center justify-center gap-1.5 rounded-lg border border-border bg-surface-raised px-3 py-1.5 text-xs font-medium text-fg hover:bg-fill-hover disabled:opacity-50 transition-colors cursor-pointer shrink-0"
              >
                {uploadFileMutation.isPending ? (
                  <>
                    <Loader2 className="h-3.5 w-3.5 animate-spin" />
                    Uploading...
                  </>
                ) : (
                  <>
                    <ImageUp className="h-3.5 w-3.5" />
                    Upload image
                  </>
                )}
              </button>
            </div>
          </div>
        </div>
      </div>
    </Modal>
  )
}
