import { useState } from 'react'
import { Link, useNavigate, useParams } from 'react-router'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  AlertTriangle,
  ArrowLeft,
  BookMarked,
  Check,
  CheckCircle2,
  Download,
  Loader2,
  Pencil,
  RotateCcw,
  ShieldAlert,
  Sparkles,
  Tablet,
  Trash2,
} from 'lucide-react'
import { BookCover } from '../components/BookCover'
import { EditBookModal } from '../components/EditBookModal'
import { api } from '../lib/api'
import {
  coverUrl,
  downloadBookUrl,
  findVariantFile,
  formatAuthors,
  formatBytes,
  formatDateTime,
  formatPercent,
  formatSeriesIndex,
  normalizePercent,
} from '../lib/format'
import type { ProgressStatus } from '../lib/types'

export function BookDetailPage() {
  const { id } = useParams<{ id: string }>()
  const navigate = useNavigate()
  const qc = useQueryClient()

  const [editOpen, setEditOpen] = useState(false)
  const [confirmDelete, setConfirmDelete] = useState(false)
  const [customPct, setCustomPct] = useState<string>('')

  const bookQuery = useQuery({
    queryKey: ['book', id],
    queryFn: () => api.getBook(id!),
    enabled: Boolean(id),
  })

  const eventsQuery = useQuery({
    queryKey: ['book', id, 'events'],
    queryFn: () => api.getProgressEvents(id!),
    enabled: Boolean(id),
  })

  const shelvesQuery = useQuery({
    queryKey: ['shelves'],
    queryFn: api.listShelves,
  })

  const progressMutation = useMutation({
    mutationFn: (payload: { percentage: number; status?: string; force?: boolean }) =>
      api.updateProgress(id!, payload),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['book', id] })
      void qc.invalidateQueries({ queryKey: ['book', id, 'events'] })
      void qc.invalidateQueries({ queryKey: ['books'] })
      void qc.invalidateQueries({ queryKey: ['series'] })
      setCustomPct('')
    },
  })

  const toggleShelfMutation = useMutation({
    mutationFn: async ({ shelfId, inShelf }: { shelfId: string; inShelf: boolean }) => {
      if (inShelf) {
        await api.removeBookFromShelf(shelfId, id!)
      } else {
        await api.addBookToShelf(shelfId, id!)
      }
    },
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['book', id] })
      void qc.invalidateQueries({ queryKey: ['shelves'] })
      void qc.invalidateQueries({ queryKey: ['books'] })
    },
  })

  const deleteMutation = useMutation({
    mutationFn: () => api.deleteBook(id!),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['books'] })
      void qc.invalidateQueries({ queryKey: ['shelves'] })
      void qc.invalidateQueries({ queryKey: ['series'] })
      navigate('/', { replace: true })
    },
  })

  if (bookQuery.isLoading) {
    return (
      <div className="flex items-center justify-center py-24 text-sm text-ink-muted gap-2">
        <Loader2 className="h-4 w-4 animate-spin" />
        Loading volume...
      </div>
    )
  }

  if (bookQuery.isError || !bookQuery.data) {
    return (
      <div className="space-y-4 py-12">
        <Link
          to="/"
          className="inline-flex items-center gap-1.5 text-sm text-ink-muted hover:text-ink"
        >
          <ArrowLeft className="h-4 w-4" />
          Back to library
        </Link>
        <div className="rounded-lg border border-wax/30 bg-wax-soft p-5 text-sm text-wax">
          {bookQuery.error?.message || 'Book not found.'}
        </div>
      </div>
    )
  }

  const detail = bookQuery.data
  const { book } = detail
  const files = detail.files ?? []
  const shelfIds = new Set(detail.shelf_ids ?? [])
  const progress = detail.reading_progress
  const pct = normalizePercent(progress?.percentage)
  const currentStatus = (progress?.status || 'unread') as ProgressStatus
  const standardFile = findVariantFile(files, 'standard')
  const piccoFile = findVariantFile(files, 'picco')
  const shelves = shelvesQuery.data ?? []
  const events = eventsQuery.data ?? []

  const handleStatusChange = (status: ProgressStatus) => {
    if (status === 'finished') {
      progressMutation.mutate({ percentage: 1, status: 'finished', force: true })
    } else if (status === 'unread') {
      progressMutation.mutate({ percentage: 0, status: 'unread', force: true })
    } else {
      progressMutation.mutate({
        percentage: pct > 0 && pct < 100 ? pct / 100 : 0.05,
        status: 'reading',
        force: true,
      })
    }
  }

  const handleCustomPctSubmit = () => {
    const num = Number.parseFloat(customPct)
    if (Number.isNaN(num) || num < 0 || num > 100) return
    const status: ProgressStatus = num >= 100 ? 'finished' : num === 0 ? 'unread' : 'reading'
    progressMutation.mutate({
      percentage: num / 100,
      status,
      force: true,
    })
  }

  return (
    <div className="space-y-10">
      {/* Top breadcrumb & actions */}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <Link
          to="/"
          className="inline-flex items-center gap-1.5 text-sm text-ink-muted hover:text-ink transition-colors"
        >
          <ArrowLeft className="h-4 w-4" />
          Back to library
        </Link>

        <div className="flex items-center gap-2">
          <button
            type="button"
            onClick={() => setEditOpen(true)}
            className="inline-flex items-center gap-1.5 rounded-md border border-rule bg-card px-3.5 py-2 text-xs font-medium text-ink hover:border-rule-strong hover:bg-surface transition-colors cursor-pointer"
          >
            <Pencil className="h-3.5 w-3.5" />
            Edit & match Hardcover
          </button>

          {confirmDelete ? (
            <div className="flex items-center gap-1.5 rounded-md border border-wax/40 bg-wax-soft px-2.5 py-1.5">
              <span className="text-xs font-medium text-wax">Delete volume?</span>
              <button
                type="button"
                onClick={() => deleteMutation.mutate()}
                disabled={deleteMutation.isPending}
                className="rounded bg-wax px-2 py-0.5 text-xs font-medium text-white cursor-pointer"
              >
                Confirm
              </button>
              <button
                type="button"
                onClick={() => setConfirmDelete(false)}
                className="rounded px-1.5 py-0.5 text-xs text-ink-muted hover:text-ink cursor-pointer"
              >
                Cancel
              </button>
            </div>
          ) : (
            <button
              type="button"
              onClick={() => setConfirmDelete(true)}
              className="inline-flex items-center gap-1.5 rounded-md border border-rule bg-card px-3 py-2 text-xs font-medium text-ink-muted hover:border-wax/40 hover:text-wax transition-colors cursor-pointer"
            >
              <Trash2 className="h-3.5 w-3.5" />
              Delete
            </button>
          )}
        </div>
      </div>

      {/* Main Two-Column Spread */}
      <div className="grid gap-8 lg:grid-cols-[260px_minmax(0,1fr)] items-start">
        {/* Left Column: Cover + Downloads */}
        <div className="space-y-5 flex flex-col items-center lg:items-stretch">
          <BookCover
            src={book.cover_path ? coverUrl(book.id, book.metadata_rev) : null}
            title={book.title}
            author={formatAuthors(book)}
            size="xl"
          />

          <div className="w-full max-w-[260px] space-y-2">
            <a
              href={downloadBookUrl(book.id, 'standard')}
              className="flex w-full items-center justify-between gap-2 rounded-md bg-cloth px-3.5 py-2.5 text-sm font-medium text-white hover:bg-cloth-hover transition-colors"
            >
              <span className="inline-flex items-center gap-2">
                <Download className="h-4 w-4 shrink-0" />
                Download EPUB
              </span>
              {standardFile && (
                <span className="font-mono text-[11px] opacity-85 tabular-nums">
                  {formatBytes(standardFile.size_bytes)}
                </span>
              )}
            </a>

            <a
              href={downloadBookUrl(book.id, 'picco')}
              className="flex w-full items-center justify-between gap-2 rounded-md border border-rule bg-card px-3.5 py-2.5 text-sm font-medium text-ink hover:border-cloth hover:bg-surface transition-colors"
            >
              <span className="inline-flex items-center gap-2">
                <Tablet className="h-4 w-4 text-cloth shrink-0" />
                Picco optimized
              </span>
              {piccoFile && (
                <span className="font-mono text-[11px] text-ink-muted tabular-nums">
                  {formatBytes(piccoFile.size_bytes)}
                </span>
              )}
            </a>
          </div>
        </div>

        {/* Right Column: Metadata + Progress + Shelves */}
        <div className="space-y-7 min-w-0">
          <div className="space-y-3">
            {book.series_name && (
              <Link
                to={`/?series=${encodeURIComponent(book.series_name)}`}
                className="inline-flex items-center gap-1.5 rounded-full bg-gilt-soft px-3 py-1 text-xs font-medium text-gilt hover:underline"
              >
                {book.series_index != null
                  ? `Book ${formatSeriesIndex(book.series_index)} of ${book.series_name}`
                  : book.series_name}
              </Link>
            )}

            <h1 className="font-serif text-3xl sm:text-4xl font-medium tracking-[-0.02em] text-ink leading-[1.15]">
              {book.title}
            </h1>

            <p className="text-base text-ink-muted">{formatAuthors(book)}</p>

            {/* Bibliographic Strip */}
            <dl className="flex flex-wrap gap-x-6 gap-y-2 pt-2 border-t border-rule text-xs">
              {book.published_year && (
                <div>
                  <dt className="text-ink-faint">Published</dt>
                  <dd className="font-mono text-ink tabular-nums">{book.published_year}</dd>
                </div>
              )}
              {book.page_count && (
                <div>
                  <dt className="text-ink-faint">Pages</dt>
                  <dd className="font-mono text-ink tabular-nums">{book.page_count}</dd>
                </div>
              )}
              {book.isbn13 && (
                <div>
                  <dt className="text-ink-faint">ISBN-13</dt>
                  <dd className="font-mono text-ink tabular-nums">{book.isbn13}</dd>
                </div>
              )}
              {book.hardcover_id && (
                <div>
                  <dt className="text-ink-faint">Hardcover</dt>
                  <dd className="inline-flex items-center gap-1 font-mono text-cloth">
                    <Sparkles className="h-3 w-3" />#{book.hardcover_id}
                    {book.hardcover_edition_id ? ` / ed.${book.hardcover_edition_id}` : ''}
                  </dd>
                </div>
              )}
            </dl>

            {(book.tags ?? []).length > 0 && (
              <div className="flex flex-wrap gap-1.5 pt-1">
                {(book.tags ?? []).map((tag) => (
                  <span
                    key={tag}
                    className="rounded-md border border-rule bg-surface/70 px-2.5 py-0.5 text-xs text-ink-muted"
                  >
                    {tag}
                  </span>
                ))}
              </div>
            )}
          </div>

          {/* Reading Progress Card */}
          <section className="rounded-lg border border-rule bg-card p-5 space-y-4">
            <div className="flex flex-wrap items-center justify-between gap-3">
              <div>
                <h2 className="font-serif text-lg font-medium text-ink">Reading progress</h2>
                {progress?.device && (
                  <p className="text-xs text-ink-muted mt-0.5">
                    Last synced from <span className="font-medium text-ink">{progress.device}</span>{' '}
                    on {formatDateTime(progress.updated_at)}
                  </p>
                )}
              </div>
              <span className="font-mono text-2xl font-medium text-cloth tabular-nums">
                {formatPercent(progress?.percentage)}
              </span>
            </div>

            <div className="h-2 w-full overflow-hidden rounded-full bg-surface">
              <div
                className={`h-full rounded-full transition-all ${
                  currentStatus === 'finished' ? 'bg-cloth' : 'bg-gilt'
                }`}
                style={{ width: `${currentStatus === 'finished' ? 100 : pct}%` }}
              />
            </div>

            {progressMutation.isError && (
              <p className="text-xs text-wax">{progressMutation.error.message}</p>
            )}

            <div className="flex flex-wrap items-center justify-between gap-3 pt-1">
              <div className="inline-flex rounded-md border border-rule bg-paper p-0.5">
                {(['unread', 'reading', 'finished'] as const).map((st) => (
                  <button
                    key={st}
                    type="button"
                    disabled={progressMutation.isPending}
                    onClick={() => handleStatusChange(st)}
                    className={`rounded px-3 py-1.5 text-xs font-medium capitalize transition-colors cursor-pointer ${
                      currentStatus === st
                        ? 'bg-cloth text-white'
                        : 'text-ink-muted hover:text-ink'
                    }`}
                  >
                    {st}
                  </button>
                ))}
              </div>

              <div className="flex flex-wrap items-center gap-2">
                <div className="flex items-center gap-1">
                  <input
                    type="number"
                    min={0}
                    max={100}
                    step={1}
                    value={customPct}
                    onChange={(e) => setCustomPct(e.target.value)}
                    placeholder={`${Math.round(pct)}%`}
                    aria-label="Set percentage"
                    className="w-16 rounded-md border border-rule bg-paper px-2 py-1.5 font-mono text-xs text-ink focus:border-cloth focus:outline-none"
                  />
                  <button
                    type="button"
                    disabled={!customPct || progressMutation.isPending}
                    onClick={handleCustomPctSubmit}
                    className="rounded-md border border-rule bg-paper px-2.5 py-1.5 text-xs font-medium text-ink hover:bg-surface disabled:opacity-40 cursor-pointer"
                  >
                    Set %
                  </button>
                </div>

                <button
                  type="button"
                  disabled={progressMutation.isPending}
                  onClick={() =>
                    progressMutation.mutate({ percentage: 1, status: 'finished', force: true })
                  }
                  className="inline-flex items-center gap-1.5 rounded-md bg-cloth px-3 py-1.5 text-xs font-medium text-white hover:bg-cloth-hover disabled:opacity-50 cursor-pointer"
                >
                  <Check className="h-3.5 w-3.5" />
                  Mark read
                </button>

                <button
                  type="button"
                  disabled={progressMutation.isPending}
                  onClick={() =>
                    progressMutation.mutate({ percentage: 0, status: 'unread', force: true })
                  }
                  className="inline-flex items-center gap-1.5 rounded-md border border-rule bg-paper px-3 py-1.5 text-xs font-medium text-ink-muted hover:text-ink hover:bg-surface disabled:opacity-50 cursor-pointer"
                >
                  <RotateCcw className="h-3.5 w-3.5" />
                  Reset to 0%
                </button>
              </div>
            </div>
          </section>

          {/* Shelf Toggle Pills */}
          <section className="space-y-2.5">
            <h2 className="font-serif text-lg font-medium text-ink">Shelves</h2>
            {shelves.length === 0 ? (
              <p className="text-sm text-ink-muted">
                Create a shelf in the sidebar to organize this book.
              </p>
            ) : (
              <div className="flex flex-wrap gap-2">
                {shelves.map((shelf) => {
                  const inShelf = shelfIds.has(shelf.id)
                  return (
                    <button
                      key={shelf.id}
                      type="button"
                      disabled={toggleShelfMutation.isPending}
                      onClick={() => toggleShelfMutation.mutate({ shelfId: shelf.id, inShelf })}
                      className={`inline-flex items-center gap-1.5 rounded-full border px-3.5 py-1.5 text-xs font-medium transition-colors cursor-pointer ${
                        inShelf
                          ? 'border-cloth bg-cloth-soft text-cloth'
                          : 'border-rule bg-card text-ink-muted hover:border-rule-strong hover:text-ink'
                      }`}
                    >
                      {inShelf ? (
                        <Check className="h-3.5 w-3.5" />
                      ) : (
                        <BookMarked className="h-3.5 w-3.5 opacity-60" />
                      )}
                      {shelf.name}
                      {shelf.is_shared && (
                        <span className="text-[10px] opacity-75">(Shared)</span>
                      )}
                    </button>
                  )
                })}
              </div>
            )}
          </section>

          {/* Description */}
          {book.description && (
            <section className="space-y-2">
              <h2 className="font-serif text-lg font-medium text-ink">Synopsis</h2>
              <div className="max-w-[70ch] whitespace-pre-line text-[15px] leading-relaxed text-ink-muted">
                {book.description}
              </div>
            </section>
          )}
        </div>
      </div>

      {/* Sync History Panel */}
      <section className="space-y-3 border-t border-rule pt-8">
        <div className="flex items-baseline justify-between gap-4">
          <div>
            <h2 className="font-serif text-xl font-medium text-ink">KOSync history</h2>
            <p className="text-xs text-ink-muted mt-0.5">
              Recent reading position updates received from KOReader and CrossPoint devices.
            </p>
          </div>
          <span className="font-mono text-xs text-ink-faint tabular-nums">
            {events.length} {events.length === 1 ? 'event' : 'events'}
          </span>
        </div>

        {eventsQuery.isLoading ? (
          <div className="py-8 text-sm text-ink-muted flex items-center gap-2">
            <Loader2 className="h-4 w-4 animate-spin" />
            Loading sync events...
          </div>
        ) : events.length === 0 ? (
          <div className="rounded-lg border border-rule bg-card px-5 py-8 text-center text-sm text-ink-muted">
            No sync events recorded for this volume yet.
          </div>
        ) : (
          <div className="overflow-x-auto rounded-lg border border-rule bg-card">
            <table className="w-full text-left text-sm">
              <thead>
                <tr className="border-b border-rule bg-surface/60 text-xs font-medium text-ink-muted">
                  <th className="px-4 py-2.5">Device</th>
                  <th className="px-4 py-2.5">Timestamp</th>
                  <th className="px-4 py-2.5">Progress</th>
                  <th className="px-4 py-2.5">XPointer / Locator</th>
                  <th className="px-4 py-2.5 text-right">Status</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-rule">
                {events.map((ev) => {
                  const isZeroGuard =
                    !ev.accepted &&
                    (ev.reject_reason?.toLowerCase().includes('0') ||
                      ev.reject_reason?.toLowerCase().includes('zero') ||
                      ev.reject_reason?.toLowerCase().includes('guard'))
                  return (
                    <tr key={ev.id} className="hover:bg-surface/40">
                      <td className="px-4 py-2.5 font-medium text-ink whitespace-nowrap">
                        {ev.device || ev.device_id || 'Manual / Web'}
                      </td>
                      <td className="px-4 py-2.5 font-mono text-xs text-ink-muted whitespace-nowrap tabular-nums">
                        {formatDateTime(ev.created_at)}
                      </td>
                      <td className="px-4 py-2.5 font-mono text-xs font-medium text-ink whitespace-nowrap tabular-nums">
                        {formatPercent(ev.percentage)}
                      </td>
                      <td className="px-4 py-2.5 max-w-xs">
                        <code
                          title={ev.progress_locator}
                          className="block truncate font-mono text-[11px] text-ink-muted"
                        >
                          {ev.progress_locator || '—'}
                        </code>
                      </td>
                      <td className="px-4 py-2.5 text-right whitespace-nowrap">
                        {ev.accepted ? (
                          <span className="inline-flex items-center gap-1 rounded-full bg-cloth-soft px-2.5 py-0.5 text-xs font-medium text-cloth">
                            <CheckCircle2 className="h-3 w-3" />
                            Accepted
                          </span>
                        ) : (
                          <span
                            title={ev.reject_reason}
                            className="inline-flex items-center gap-1 rounded-full bg-wax-soft px-2.5 py-0.5 text-xs font-medium text-wax"
                          >
                            {isZeroGuard ? (
                              <ShieldAlert className="h-3 w-3" />
                            ) : (
                              <AlertTriangle className="h-3 w-3" />
                            )}
                            {isZeroGuard
                              ? 'Rejected (0% guard)'
                              : ev.reject_reason
                                ? `Rejected (${ev.reject_reason})`
                                : 'Rejected'}
                          </span>
                        )}
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
      </section>

      <EditBookModal open={editOpen} onClose={() => setEditOpen(false)} book={book} />
    </div>
  )
}
