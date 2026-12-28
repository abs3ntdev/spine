import { useRef, useState, type ChangeEvent } from 'react'
import { Link, useNavigate, useParams } from 'react-router'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  AlertTriangle,
  ArrowLeft,
  Bookmark as BookmarkIcon,
  BookOpen,
  Check,
  CheckCircle2,
  ChevronDown,
  Clock,
  Download,
  FileDown,
  FileUp,
  History,
  Highlighter,
  Image as ImageIcon,
  ImageUp,
  Loader2,
  Lock,
  Pencil,
  RotateCcw,
  ShieldAlert,
  Tablet,
  Trash2,
  X,
} from 'lucide-react'
import { BookCover } from '../components/BookCover'
import { BookPageStats } from '../components/BookPageStats'
import { CoverPickerModal } from '../components/CoverPickerModal'
import { EditBookModal } from '../components/EditBookModal'
import { api, ApiError } from '../lib/api'
import { forgetBooks, invalidateBooks } from '../lib/bookCache'
import {
  coverUrl,
  downloadBookUrl,
  findVariantFile,
  formatAuthors,
  formatBytes,
  formatDateTime,
  formatDuration,
  formatPercent,
  formatRelativeTime,
  formatSeriesIndex,
  normalizePercent,
  STATUS_OPTIONS,
} from '../lib/format'
import { memberships, seriesUrl } from '../lib/series'
import type { Annotation, AnnotationEdit, Bookmark, ProgressStatus, ReplaceEPUBResponse } from '../lib/types'

type SyncTab = 'highlights' | 'bookmarks' | 'sessions' | 'history'
const SESSION_BATCH_SIZE = 25

const HIGHLIGHT_COLORS = [
  { key: 'yellow', label: 'Yellow', dot: 'bg-amber-400', border: 'border-amber-400/70' },
  { key: 'green', label: 'Green', dot: 'bg-emerald-500', border: 'border-emerald-500/70' },
  { key: 'blue', label: 'Blue', dot: 'bg-sky-500', border: 'border-sky-500/70' },
  { key: 'pink', label: 'Pink', dot: 'bg-rose-400', border: 'border-rose-400/70' },
  { key: 'orange', label: 'Orange', dot: 'bg-orange-400', border: 'border-orange-400/70' },
  { key: 'purple', label: 'Purple', dot: 'bg-violet-400', border: 'border-violet-400/70' },
  { key: 'gray', label: 'Gray', dot: 'bg-neutral-400', border: 'border-neutral-400/70' },
] as const

function colorMeta(rawColor: string | undefined) {
  const key = (rawColor || 'yellow').toLowerCase().trim()
  if (key === 'red') return HIGHLIGHT_COLORS[3]
  if (key === 'olive') return HIGHLIGHT_COLORS[1]
  if (key === 'cyan') return HIGHLIGHT_COLORS[2]
  return HIGHLIGHT_COLORS.find((c) => c.key === key) ?? HIGHLIGHT_COLORS[0]
}

function formatReplaceSummary(res: ReplaceEPUBResponse): string {
  const parts: string[] = []
  if (res.reanchored_progress > 0) {
    parts.push('progress')
  }
  if (res.reanchored_annotations > 0) {
    parts.push(
      `${res.reanchored_annotations} ${res.reanchored_annotations === 1 ? 'highlight' : 'highlights'}`,
    )
  }

  let msg =
    parts.length > 0
      ? `Replaced EPUB: re-anchored ${parts.join(' and ')}`
      : 'Replaced EPUB file successfully'

  if (res.unanchored_annotations > 0) {
    msg += ` · ${res.unanchored_annotations} ${res.unanchored_annotations === 1 ? 'highlight' : 'highlights'} marked unanchored`
  }

  return msg
}

function buildNotesMarkdown(
  title: string,
  authors: string,
  annotations: Annotation[],
  bookmarks: Bookmark[],
): string {
  const lines: string[] = [`# ${title}`, `*${authors}*`, '']

  if (annotations.length > 0) {
    lines.push('## Highlights', '')
    for (const ann of annotations) {
      const meta: string[] = []
      if (ann.chapter) meta.push(ann.chapter)
      if (ann.color) meta.push(ann.color)
      if (ann.unanchored) meta.push('unanchored')
      if (meta.length > 0) {
        lines.push(`### ${meta.join(' · ')}`)
      }
      const quoted = (ann.text || '')
        .split('\n')
        .map((line) => `> ${line}`)
        .join('\n')
      lines.push(quoted)
      if (ann.note && ann.note.trim()) {
        lines.push('', `**Note:** ${ann.note.trim()}`)
      }
      lines.push('')
    }
  }

  if (bookmarks.length > 0) {
    lines.push('## Bookmarks', '')
    for (const bm of bookmarks) {
      const heading = bm.title || bm.name || 'Bookmark'
      const pct = formatPercent(bm.percentage)
      lines.push(`- **${heading}** (${pct})${bm.summary ? `: ${bm.summary}` : ''}`)
    }
    lines.push('')
  }

  return lines.join('\n')
}

function slugifyFilename(title: string): string {
  const slug = title
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/^-+|-+$/g, '')
  return slug || 'book'
}

export function BookDetailPage() {
  const { id } = useParams<{ id: string }>()
  return id ? <BookDetailView key={id} id={id} /> : null
}

function BookDetailView({ id }: { id: string }) {
  const navigate = useNavigate()
  const qc = useQueryClient()
  const replaceInputRef = useRef<HTMLInputElement>(null)
  const coverUploadInputRef = useRef<HTMLInputElement>(null)

  const [editOpen, setEditOpen] = useState(false)
  const [coverPickerOpen, setCoverPickerOpen] = useState(false)
  const [confirmDelete, setConfirmDelete] = useState(false)
  const [customPct, setCustomPct] = useState<string>('')
  const [activeTab, setActiveTab] = useState<SyncTab>('highlights')
  const [sessionLimit, setSessionLimit] = useState(SESSION_BATCH_SIZE)
  const [syncHistoryOpen, setSyncHistoryOpen] = useState(false)
  const [statusBanner, setStatusBanner] = useState<string | null>(null)
  const [actionError, setActionError] = useState<string | null>(null)

  // Keep the original revision and values independent of background refetches.
  const [editingAnn, setEditingAnn] = useState<Annotation | null>(null)
  const [editAnnNote, setEditAnnNote] = useState('')
  const [editAnnColor, setEditAnnColor] = useState('yellow')

  const bookQuery = useQuery({
    queryKey: ['book', id],
    queryFn: () => api.getBook(id),
  })

  const eventsQuery = useQuery({
    queryKey: ['book', id, 'events'],
    queryFn: () => api.getProgressEvents(id),
  })

  const syncHistoryQuery = useQuery({
    queryKey: ['sync', 'events', 'book', id],
    queryFn: () => api.listSyncEvents({ book_id: id, limit: 10 }),
    enabled: syncHistoryOpen,
  })

  const annotationsQuery = useQuery({
    queryKey: ['book', id, 'annotations'],
    queryFn: () => api.listBookAnnotations(id),
  })

  const bookmarksQuery = useQuery({
    queryKey: ['book', id, 'bookmarks'],
    queryFn: () => api.listBookBookmarks(id),
  })

  const sessionsQuery = useQuery({
    queryKey: ['book', id, 'sessions'],
    queryFn: () => api.listBookSessions(id),
  })

  const shelvesQuery = useQuery({
    queryKey: ['shelves'],
    queryFn: api.listShelves,
  })

  const progressMutation = useMutation({
    mutationFn: (payload: { percentage: number; status?: ProgressStatus; force?: boolean }) =>
      api.updateProgress(id, payload),
    onSuccess: () => {
      invalidateBooks(qc, id)
      setCustomPct('')
    },
  })

  const toggleShelfMutation = useMutation({
    mutationFn: async ({ shelfId, inShelf }: { shelfId: string; inShelf: boolean }) => {
      if (inShelf) {
        await api.removeBookFromShelf(shelfId, id)
      } else {
        await api.addBookToShelf(shelfId, id)
      }
    },
    onSuccess: () => {
      invalidateBooks(qc, id)
      void qc.invalidateQueries({ queryKey: ['shelves'] })
    },
  })

  const deleteMutation = useMutation({
    mutationFn: () => api.deleteBook(id),
    onSuccess: () => {
      forgetBooks(qc, [id])
      invalidateBooks(qc, id)
      void qc.invalidateQueries({ queryKey: ['shelves'] })
    },
  })

  const uploadCoverMutation = useMutation({
    mutationFn: (file: File) => api.uploadBookCover(id, file),
    onSuccess: (updated) => {
      setActionError(null)
      setStatusBanner('Cover image updated.')
      if (updated?.book) {
        qc.setQueryData(['book', id], updated)
      }
      invalidateBooks(qc, id)
    },
    onError: (err) => {
      setStatusBanner(null)
      setActionError(err instanceof Error ? err.message : 'Failed to upload cover image.')
    },
  })

  const replaceFileMutation = useMutation({
    mutationFn: (file: File) => api.replaceBookFile(id, file),
    onSuccess: (res) => {
      setActionError(null)
      setStatusBanner(formatReplaceSummary(res))
      if (res.book) {
        qc.setQueryData(['book', id], res.book)
      }
      invalidateBooks(qc, id)
    },
    onError: (err) => {
      setStatusBanner(null)
      setActionError(err instanceof Error ? err.message : 'Failed to replace EPUB file.')
    },
  })

  const updateAnnotationMutation = useMutation({
    mutationFn: ({ annId, ...patch }: AnnotationEdit & { annId: string }) =>
      api.updateBookAnnotation(id, annId, patch),
    onSuccess: () => {
      setEditingAnn(null)
      void qc.invalidateQueries({ queryKey: ['book', id, 'annotations'] })
    },
    onError: (error) => {
      if (error instanceof ApiError && error.status === 409) void annotationsQuery.refetch()
    },
  })
  const saveError = updateAnnotationMutation.error
  const conflict = saveError instanceof ApiError && saveError.status === 409

  const deleteAnnotationMutation = useMutation({
    mutationFn: (annId: string) => api.deleteBookAnnotation(id, annId),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['book', id, 'annotations'] })
    },
  })

  const deleteBookmarkMutation = useMutation({
    mutationFn: (bmId: string) => api.deleteBookBookmark(id, bmId),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['book', id, 'bookmarks'] })
    },
  })

  if (bookQuery.isLoading) {
    return (
      <div className="flex items-center justify-center py-24 text-sm text-fg-muted gap-2">
        <Loader2 className="h-4 w-4 animate-spin" />
        Loading volume...
      </div>
    )
  }

  if (bookQuery.isError || !bookQuery.data) {
    return (
      <div className="max-w-[1120px] space-y-4 py-12">
        <Link
          to="/"
          className="inline-flex items-center gap-1.5 text-sm text-fg-muted hover:text-fg"
        >
          <ArrowLeft className="h-4 w-4" />
          Back to library
        </Link>
        <div className="rounded-xl border border-danger-border bg-danger-soft p-5 text-sm text-danger-fg">
          {bookQuery.error?.message || 'Book not found.'}
        </div>
      </div>
    )
  }

  const detail = bookQuery.data
  const { book } = detail
  const series = memberships(book)
  const files = detail.files ?? []
  const shelfIds = new Set(detail.shelf_ids ?? [])
  const lockedFields = book.locked_fields ?? []
  const lockedSet = new Set(lockedFields)
  const progress = detail.reading_progress
  const pct = normalizePercent(progress?.percentage)
  const currentStatus = progress?.status || 'unread'
  const standardFile = findVariantFile(files, 'standard')
  const piccoFile = findVariantFile(files, 'picco')
  const shelves = shelvesQuery.data ?? []
  const events = eventsQuery.data ?? []
  const recentSyncEvents = syncHistoryQuery.data ?? []
  const annotations = annotationsQuery.data ?? []
  // Keep even a remotely deleted highlight available to copy the draft from.
  const missingEdit = editingAnn && !annotations.some((ann) => ann.id === editingAnn.id)
  const visibleAnnotations = missingEdit ? [editingAnn, ...annotations] : annotations
  const noteChanged = editAnnNote !== (editingAnn?.note ?? '')
  const colorChanged = editAnnColor !== (editingAnn?.color || 'yellow')
  const canSave =
    !updateAnnotationMutation.isPending && !conflict && !missingEdit && (noteChanged || colorChanged)
  const bookmarks = bookmarksQuery.data ?? []
  const sessions = sessionsQuery.data?.sessions ?? []
  const sessionsSummary = sessionsQuery.data?.summary ?? { total_seconds: 0, session_count: 0 }

  const handleStatusChange = (status: ProgressStatus) => {
    if (status === 'finished') {
      progressMutation.mutate({ percentage: 1, status: 'finished', force: true })
    } else if (status === 'unread') {
      progressMutation.mutate({ percentage: 0, status: 'unread', force: true })
    } else if (status === 'on_hold' || currentStatus === 'on_hold') {
      // Holding and resuming preserve the reader's position, even at 0% or 100%.
      progressMutation.mutate({ percentage: pct / 100, status, force: true })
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

  const handleCoverUploadChange = (e: ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0]
    e.target.value = ''
    if (!file) return
    if (!/\.(jpe?g|png|webp)$/i.test(file.name)) {
      setStatusBanner(null)
      setActionError('Choose a .jpg, .jpeg, .png, or .webp image file.')
      return
    }
    setStatusBanner(null)
    setActionError(null)
    uploadCoverMutation.mutate(file)
  }

  const handleReplaceFileChange = (e: ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0]
    e.target.value = ''
    if (!file) return
    if (!/\.epub$/i.test(file.name)) {
      setStatusBanner(null)
      setActionError('Choose an .epub file to replace the volume.')
      return
    }
    setStatusBanner(null)
    setActionError(null)
    replaceFileMutation.mutate(file)
  }

  const handleExportMarkdown = () => {
    const md = buildNotesMarkdown(book.title, formatAuthors(book), annotations, bookmarks)
    const blob = new Blob([md], { type: 'text/markdown;charset=utf-8' })
    const url = URL.createObjectURL(blob)
    const link = document.createElement('a')
    link.href = url
    link.download = `${slugifyFilename(book.title)}-notes.md`
    document.body.appendChild(link)
    link.click()
    link.remove()
    window.setTimeout(() => URL.revokeObjectURL(url), 1000)
  }

  const startEditAnnotation = (ann: Annotation, keepChanges = false) => {
    updateAnnotationMutation.reset()
    setEditingAnn(ann)
    if (!keepChanges || !noteChanged) setEditAnnNote(ann.note ?? '')
    if (!keepChanges || !colorChanged) setEditAnnColor(ann.color || 'yellow')
  }

  return (
    <div className="max-w-[1120px] space-y-8">
      {/* Breadcrumb & Top Actions */}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <nav aria-label="Breadcrumb" className="flex items-center gap-1.5 text-sm min-w-0">
          <Link to="/" className="inline-flex items-center gap-1.5 text-fg-muted hover:text-fg">
            <ArrowLeft className="size-4" /> Library
          </Link>
          <span aria-current="page" className="sr-only">{book.title}</span>
        </nav>

        <div className="flex flex-wrap items-center gap-2">
          <button
            type="button"
            onClick={() => setEditOpen(true)}
            className="inline-flex items-center gap-1.5 rounded-lg border border-border bg-surface px-3 py-1.5 text-sm font-medium text-fg hover:bg-fill-hover cursor-pointer"
          >
            <Pencil className="h-3.5 w-3.5" />
            Edit metadata
          </button>

          {confirmDelete ? (
            <div className="flex items-center gap-1.5 rounded-lg border border-danger-border bg-danger-soft px-2.5 py-1">
              <span className="text-xs font-medium text-danger-fg">Delete?</span>
              <button
                type="button"
                onClick={() => deleteMutation.mutate(undefined, {
                  onSuccess: () => navigate('/', { replace: true }),
                })}
                disabled={deleteMutation.isPending}
                className="rounded-md bg-danger-fg px-2 py-1 text-sm font-medium text-canvas cursor-pointer"
              >
                Confirm
              </button>
              <button
                type="button"
                onClick={() => setConfirmDelete(false)}
                className="rounded px-1.5 py-1 text-sm text-fg-muted hover:text-fg cursor-pointer"
              >
                Cancel
              </button>
            </div>
          ) : (
            <button
              type="button"
              onClick={() => setConfirmDelete(true)}
              className="inline-flex items-center gap-1.5 rounded-lg px-2 py-1.5 text-sm font-medium text-fg-muted hover:bg-danger-soft hover:text-danger-fg cursor-pointer"
            >
              <Trash2 className="h-3.5 w-3.5" />
              Delete
            </button>
          )}
        </div>
      </div>

      {/* Feedback Banners */}
      {statusBanner && (
        <div className="flex items-center justify-between gap-3 rounded-xl border border-success-border bg-success-soft px-4 py-3 text-sm text-success-fg">
          <span className="inline-flex items-center gap-2">
            <CheckCircle2 className="h-4 w-4 shrink-0" />
            {statusBanner}
          </span>
          <button
            type="button"
            onClick={() => setStatusBanner(null)}
            aria-label="Dismiss banner"
            className="rounded p-1 hover:bg-black/5 dark:hover:bg-white/5 cursor-pointer"
          >
            <X className="h-3.5 w-3.5" />
          </button>
        </div>
      )}

      {deleteMutation.isError && (
        <p role="alert" className="text-sm text-danger-fg">{deleteMutation.error.message}</p>
      )}
      {actionError && (
        <div className="flex items-center justify-between gap-3 rounded-xl border border-danger-border bg-danger-soft px-4 py-3 text-sm text-danger-fg">
          <span>{actionError}</span>
          <button
            type="button"
            onClick={() => setActionError(null)}
            aria-label="Dismiss error"
            className="rounded p-1 hover:bg-black/5 dark:hover:bg-white/5 cursor-pointer"
          >
            <X className="h-3.5 w-3.5" />
          </button>
        </div>
      )}

      {/* Main Two-Column Layout */}
      <div className="grid grid-cols-1 gap-6 md:grid-cols-[14rem_minmax(0,1fr)] md:gap-8 xl:grid-cols-[16rem_minmax(0,1fr)] xl:gap-10 items-start">
        {/* Left Column: Cover + Cover Actions + Downloads + Replace EPUB */}
        <div className="mx-auto w-full max-w-64 space-y-2">
          <div className="relative mx-auto max-w-44 md:max-w-none">
            <BookCover
              src={book.cover_path ? coverUrl(book.id, book.metadata_rev, book.updated_at) : null}
              title={book.title}
              author={formatAuthors(book)}
            />
            {lockedSet.has('cover') && (
              <span
                title="Cover locked against Hardcover refreshes"
                className="absolute top-2.5 right-2.5 inline-flex items-center gap-1 rounded-md bg-warning-soft px-2 py-0.5 text-xs font-medium text-warning-fg"
              >
                <Lock className="h-2.5 w-2.5" />
                Locked
              </span>
            )}
          </div>

          <div className="space-y-2">
            {/* Cover Actions Row */}
            <div className="grid grid-cols-2 gap-2">
              <button
                type="button"
                onClick={() => setCoverPickerOpen(true)}
                className="inline-flex items-center justify-center gap-1.5 py-2 text-sm text-fg-muted hover:text-fg hover:underline cursor-pointer"
              >
                <ImageIcon className="h-3.5 w-3.5" />
                Find cover
              </button>

              <input
                ref={coverUploadInputRef}
                type="file"
                accept=".jpg,.jpeg,.png,.webp,image/jpeg,image/png,image/webp"
                className="hidden"
                onChange={handleCoverUploadChange}
              />
              <button
                type="button"
                disabled={uploadCoverMutation.isPending}
                onClick={() => coverUploadInputRef.current?.click()}
                aria-label="Upload cover"
                className="inline-flex items-center justify-center gap-1.5 py-2 text-sm text-fg-muted hover:text-fg hover:underline disabled:opacity-50 cursor-pointer"
              >
                {uploadCoverMutation.isPending ? (
                  <Loader2 className="h-3.5 w-3.5 animate-spin" />
                ) : (
                  <ImageUp className="h-3.5 w-3.5" />
                )}
                Upload
              </button>
            </div>

            <div className="space-y-2">
              <a
                href={downloadBookUrl(book.id, 'standard')}
                className="flex w-full items-center justify-between gap-2 rounded-lg bg-primary px-3.5 py-2.5 text-sm font-medium text-primary-fg hover:bg-primary-hover transition-colors"
              >
                <span className="inline-flex items-center gap-2">
                  <Download className="h-4 w-4 shrink-0" />
                  Download EPUB
                </span>
                {standardFile && (
                  <span className="text-xs tabular-nums">
                    {formatBytes(standardFile.size_bytes)}
                  </span>
                )}
              </a>

              <a
                href={downloadBookUrl(book.id, 'picco')}
                className="flex w-full items-center justify-between gap-2 rounded-lg border border-border bg-surface-raised px-3.5 py-2 text-sm font-medium text-fg hover:bg-fill-hover transition-colors"
              >
                <span className="inline-flex items-center gap-2">
                  <Tablet className="h-4 w-4 text-fg-muted shrink-0" />
                  Picco optimized
                </span>
                {piccoFile && (
                  <span className="text-xs text-fg-muted tabular-nums">
                    {formatBytes(piccoFile.size_bytes)}
                  </span>
                )}
              </a>

              <input
                ref={replaceInputRef}
                type="file"
                accept=".epub,application/epub+zip"
                className="hidden"
                onChange={handleReplaceFileChange}
              />
              <button
                type="button"
                disabled={replaceFileMutation.isPending}
                onClick={() => replaceInputRef.current?.click()}
                className="flex w-full items-center justify-center gap-2 py-2 text-sm text-fg-muted hover:underline hover:text-fg disabled:opacity-50 cursor-pointer"
              >
                {replaceFileMutation.isPending ? (
                  <>
                    <Loader2 className="h-3.5 w-3.5 animate-spin" />
                    Replacing & re-anchoring...
                  </>
                ) : (
                  <>
                    <FileUp className="h-3.5 w-3.5" />
                    Replace EPUB
                  </>
                )}
              </button>
            </div>
          </div>
        </div>

        {/* Right Column: Metadata + Progress + Shelves + Synopsis */}
        <div className="contents md:block md:space-y-7 min-w-0">
          <header className="order-first space-y-2 wrap-anywhere">
            <div className="flex items-center gap-2.5 flex-wrap">
              <h1 className="font-display font-semibold text-3xl sm:text-[34px] leading-tight tracking-tight">
                {book.title}
              </h1>
              {lockedSet.has('title') && <LockedFieldBadge field="title" />}
            </div>
            <div className="flex items-center gap-2 flex-wrap">
              <p className="text-lg text-fg-muted">{formatAuthors(book)}</p>
              {lockedSet.has('authors') && <LockedFieldBadge field="authors" />}
            </div>
            {series.length > 0 && (
              <div className="flex items-center gap-x-4 gap-y-1 flex-wrap">
                {series.map(({ name, position }) => (
                  <Link
                    key={name}
                    to={seriesUrl(name)}
                    className="text-sm font-medium text-primary hover:underline"
                  >
                    {position != null ? `Book ${formatSeriesIndex(position)} of ${name}` : name}
                  </Link>
                ))}
                {lockedSet.has('series') && <LockedFieldBadge field="series" />}
              </div>
            )}

            <dl className="flex flex-wrap gap-x-5 gap-y-1 pt-1 text-sm text-fg-muted tabular-nums empty:hidden [&>div]:flex [&>div]:gap-1 [&_dd]:text-fg">
              {book.published_year && (
                <div>
                  <dt>Published</dt>
                  <dd>{book.published_year}</dd>
                </div>
              )}
              {book.page_count && (
                <div>
                  <dt>Pages</dt>
                  <dd>{book.page_count.toLocaleString()}</dd>
                </div>
              )}
              {book.isbn13 && (
                <div>
                  <dt>ISBN-13</dt>
                  <dd>{book.isbn13}</dd>
                </div>
              )}
              {book.hardcover_id && (
                <div>
                  <dt>Hardcover</dt>
                  <dd>
                    #{book.hardcover_id}
                    {book.hardcover_edition_id ? ` / ed.${book.hardcover_edition_id}` : ''}
                  </dd>
                </div>
              )}
              {lockedFields.length > 0 && (
                <div>
                  <dt className="text-fg-subtle">Protected fields</dt>
                  <dd>
                    <button
                      type="button"
                      onClick={() => setEditOpen(true)}
                      className="inline-flex items-center gap-1 font-medium text-warning-fg hover:underline cursor-pointer"
                    >
                      <Lock className="h-3 w-3" />
                      {lockedFields.join(', ')}
                    </button>
                  </dd>
                </div>
              )}
            </dl>

            {(book.tags ?? []).length > 0 && (
              <div className="flex flex-wrap items-center gap-1.5 text-sm text-fg-muted">
                <span><span className="sr-only">Tags: </span>{book.tags?.join(', ')}</span>
                {lockedSet.has('tags') && <LockedFieldBadge field="tags" />}
              </div>
            )}
          </header>

          {/* Reading progress and device sync */}
          <section className="space-y-3 min-w-0">
            <div className="grid grid-cols-[minmax(0,1fr)_auto] items-start gap-3">
              <div className="space-y-1.5 min-w-0">
                <div className="flex flex-wrap items-center gap-2">
                  <h2 className="text-lg font-semibold">Reading progress</h2>
                  {progress?.chapter_title && (
                    <span className="inline-flex items-center gap-1.5 text-sm text-fg-muted min-w-0">
                      <BookOpen className="h-3 w-3 shrink-0" />
                      <span className="truncate">{progress.chapter_title}</span>
                    </span>
                  )}
                </div>
                {progress?.device && (
                  <p className="text-xs text-fg-muted wrap-anywhere">
                    Last synced from <span className="font-medium text-fg">{progress.device}</span>{' '}
                    on {formatDateTime(progress.updated_at)}
                  </p>
                )}
                {progress?.progress_locator && (
                  <code
                    title={progress.progress_locator}
                    className="block max-w-md truncate text-xs text-fg-muted"
                  >
                    {progress.progress_locator}
                  </code>
                )}
              </div>
              <div className="text-right shrink-0">
                <span className="block text-lg font-semibold text-primary tabular-nums">
                  {formatPercent(progress?.percentage)}
                </span>
                {progress?.true_percentage != null && (
                  <span className="block text-xs text-fg-muted tabular-nums">
                    Canonical {formatPercent(progress.true_percentage)}
                  </span>
                )}
              </div>
            </div>

            {progress?.context_snippet && (
              <blockquote className="border-l-2 border-border-strong pl-3.5 text-sm italic text-fg-muted leading-relaxed wrap-anywhere">
                “{progress.context_snippet.trim()}”
              </blockquote>
            )}

            <div className="h-1.5 w-full overflow-hidden rounded-full bg-fill-muted">
              <div
                className="h-full rounded-full bg-primary transition-all"
                style={{ width: `${currentStatus === 'finished' ? 100 : pct}%` }}
              />
            </div>

            {progressMutation.isError && (
              <p role="alert" className="text-sm text-danger-fg">{progressMutation.error.message}</p>
            )}

            <div className="flex flex-wrap items-center justify-between gap-3 pt-1">
              <div role="group" aria-label="Reading status" className="inline-flex flex-wrap gap-0.5">
                {STATUS_OPTIONS.map(({ value: st, label }) => (
                  <button
                    key={st}
                    type="button"
                    aria-pressed={currentStatus === st}
                    disabled={progressMutation.isPending}
                    onClick={() => handleStatusChange(st)}
                    className={`rounded-md px-2 py-1.5 text-sm transition-colors cursor-pointer ${
                      currentStatus === st
                        ? 'bg-fill-selected text-fg font-semibold'
                        : 'font-medium text-fg-muted hover:bg-fill-hover hover:text-fg'
                    }`}
                  >
                    {label}
                  </button>
                ))}
              </div>

              <div className="flex flex-wrap items-center gap-2">
                {currentStatus === 'on_hold' ? (
                  <span className="text-sm text-fg-muted">Select Reading to resume at your saved position.</span>
                ) : (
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
                      className="w-18 rounded-lg border border-border bg-surface px-2 py-1.5 text-sm text-fg placeholder:text-fg-muted focus:border-border-strong"
                    />
                    <button
                      type="button"
                      disabled={!customPct || progressMutation.isPending}
                      onClick={handleCustomPctSubmit}
                      className="rounded-lg px-2 py-1.5 text-sm font-medium text-primary hover:bg-fill-hover disabled:text-fg-muted disabled:cursor-default cursor-pointer"
                    >
                      Set %
                    </button>
                  </div>
                )}

                <button
                  type="button"
                  disabled={progressMutation.isPending}
                  onClick={() =>
                    progressMutation.mutate({ percentage: 1, status: 'finished', force: true })
                  }
                  className="inline-flex items-center gap-1.5 rounded-lg bg-primary px-3 py-1.5 text-sm font-medium text-primary-fg hover:bg-primary-hover disabled:opacity-50 cursor-pointer"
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
                  className="inline-flex items-center gap-1.5 rounded-lg px-2 py-1.5 text-sm font-medium text-fg-muted hover:text-fg hover:bg-fill-hover disabled:opacity-50 cursor-pointer"
                >
                  <RotateCcw className="h-3.5 w-3.5" />
                  Reset
                </button>
              </div>
            </div>

            {/* Collapsible lazy-loaded Sync history */}
            <div>
              <button
                type="button"
                aria-expanded={syncHistoryOpen}
                onClick={() => setSyncHistoryOpen((prev) => !prev)}
                className="flex items-center gap-2 py-1 text-sm font-medium text-fg-muted hover:text-fg cursor-pointer"
              >
                <span className="inline-flex items-center gap-1.5">
                  <History className="h-3.5 w-3.5 text-fg-subtle" />
                  <span>Sync history</span>
                  {syncHistoryQuery.isSuccess && (
                    <span className="tabular-nums">
                      {recentSyncEvents.length}
                    </span>
                  )}
                </span>
                <ChevronDown
                  className={`h-3.5 w-3.5 text-fg-subtle transition-transform ${
                    syncHistoryOpen ? 'rotate-180' : ''
                  }`}
                />
              </button>

              {syncHistoryOpen && (
                <div className="mt-2.5">
                  {syncHistoryQuery.isLoading ? (
                    <div className="flex items-center gap-2 py-3 text-xs text-fg-muted">
                      <Loader2 className="h-3.5 w-3.5 animate-spin" />
                      Loading sync history...
                    </div>
                  ) : syncHistoryQuery.isError ? (
                    <p className="rounded-lg border border-danger-border bg-danger-soft px-3 py-2 text-xs text-danger-fg">
                      Could not load sync history: {syncHistoryQuery.error.message}
                    </p>
                  ) : recentSyncEvents.length === 0 ? (
                    <p className="text-sm text-fg-muted">
                      No recent sync events recorded for this book yet.
                    </p>
                  ) : (
                    <ul className="divide-y divide-border">
                      {recentSyncEvents.map((ev) => {
                        const isWarningReject =
                          !ev.accepted &&
                          (ev.reject_reason?.toLowerCase().includes('0') ||
                            ev.reject_reason?.toLowerCase().includes('zero') ||
                            ev.reject_reason?.toLowerCase().includes('guard') ||
                            ev.reject_reason?.toLowerCase().includes('stale') ||
                            ev.reject_reason?.toLowerCase().includes('back'))
                        return (
                          <li
                            key={ev.id}
                            className="flex flex-wrap items-center justify-between gap-2 py-2 text-sm"
                          >
                            <div className="flex flex-wrap items-center gap-2 min-w-0 wrap-anywhere">
                              {ev.accepted ? (
                                <span
                                  title="Accepted"
                                  className="h-2 w-2 rounded-full bg-success-solid shrink-0"
                                />
                              ) : (
                                <span
                                  title={ev.reject_reason || 'Blocked'}
                                  className={isWarningReject ? 'text-warning-fg' : 'text-danger-fg'}
                                >
                                  {ev.reject_reason || 'Blocked'}
                                </span>
                              )}
                              <span className="font-medium">
                                {ev.device || ev.device_id || 'Web'}
                              </span>
                              {ev.progress_locator && (
                                <code
                                  title={ev.progress_locator}
                                  className="hidden sm:block max-w-[180px] truncate text-xs text-fg-muted"
                                >
                                  {ev.progress_locator}
                                </code>
                              )}
                            </div>

                            <div className="flex items-center gap-3 shrink-0">
                              <span
                                title={ev.progress_locator || undefined}
                                className="font-medium text-fg tabular-nums"
                              >
                                {formatPercent(ev.percentage)}
                              </span>
                              <span
                                title={formatDateTime(ev.created_at)}
                                className="text-xs text-fg-muted tabular-nums"
                              >
                                {formatRelativeTime(ev.created_at) || '—'}
                              </span>
                            </div>
                          </li>
                        )
                      })}
                    </ul>
                  )}
                </div>
              )}
            </div>
          </section>

          {/* Shelves Section */}
          <section className="space-y-1.5">
            <h2 className="text-lg font-semibold">Shelves</h2>
            {toggleShelfMutation.isError && (
              <p role="alert" className="text-sm text-danger-fg">{toggleShelfMutation.error.message}</p>
            )}
            {shelves.length === 0 ? (
              <p className="text-sm text-fg-muted">
                Create a shelf in the sidebar to organize this book.
              </p>
            ) : (
              <div className="flex flex-wrap gap-x-5 gap-y-1">
                {shelves.map((shelf) => {
                  const inShelf = shelfIds.has(shelf.id)
                  return (
                    <label
                      key={shelf.id}
                      className="inline-flex items-center gap-2 py-1.5 text-sm wrap-anywhere cursor-pointer hover:text-primary"
                    >
                      <input
                        type="checkbox"
                        checked={inShelf}
                        disabled={toggleShelfMutation.isPending}
                        onChange={() => toggleShelfMutation.mutate({ shelfId: shelf.id, inShelf })}
                        className="size-4 shrink-0 accent-primary cursor-pointer"
                      />
                      {shelf.name}
                      {shelf.is_shared && (
                        <span className="text-xs text-fg-muted">(Shared)</span>
                      )}
                    </label>
                  )
                })}
              </div>
            )}
          </section>

          {/* Description */}
          {book.description && (
            <section className="space-y-2">
              <div className="flex items-center gap-2">
                <h2 className="text-lg font-semibold">Synopsis</h2>
                {lockedSet.has('description') && <LockedFieldBadge field="description" />}
              </div>
              <div className="max-w-[70ch] whitespace-pre-line text-base leading-relaxed wrap-anywhere">
                {book.description}
              </div>
            </section>
          )}
        </div>
      </div>

      {/* Tabbed Sync Panel: Highlights, Bookmarks, Sessions, Sync History */}
      <section className="space-y-4 pt-2">
        <div className="flex flex-wrap items-center justify-between gap-3 border-b border-border">
          <div className="flex items-center gap-1 sm:gap-5 overflow-x-auto -mb-px">
            <SyncTabButton
              active={activeTab === 'highlights'}
              onClick={() => setActiveTab('highlights')}
              icon={<Highlighter className="h-3.5 w-3.5" />}
              label={`Highlights (${annotations.length})`}
            />
            <SyncTabButton
              active={activeTab === 'bookmarks'}
              onClick={() => setActiveTab('bookmarks')}
              icon={<BookmarkIcon className="h-3.5 w-3.5" />}
              label={`Bookmarks (${bookmarks.length})`}
            />
            <SyncTabButton
              active={activeTab === 'sessions'}
              onClick={() => setActiveTab('sessions')}
              icon={<Clock className="h-3.5 w-3.5" />}
              label={`Sessions (${formatDuration(sessionsSummary.total_seconds)})`}
            />
            <SyncTabButton
              active={activeTab === 'history'}
              onClick={() => setActiveTab('history')}
              icon={<History className="h-3.5 w-3.5" />}
              label={`Sync history (${events.length})`}
            />
          </div>

          {activeTab === 'highlights' && (
            <button
              type="button"
              disabled={annotations.length === 0 && bookmarks.length === 0}
              onClick={handleExportMarkdown}
              className="mb-2 inline-flex items-center gap-1.5 py-1.5 text-sm font-medium text-primary hover:underline disabled:opacity-40 disabled:cursor-not-allowed transition-colors cursor-pointer"
            >
              <FileDown className="h-3.5 w-3.5" />
              Export Markdown
            </button>
          )}
        </div>

        {/* HIGHLIGHTS TAB */}
        {activeTab === 'highlights' && (
          <div className="space-y-3">
            {deleteAnnotationMutation.isError && (
              <p className="rounded-lg border border-danger-border bg-danger-soft px-3.5 py-2 text-xs text-danger-fg">
                {deleteAnnotationMutation.error.message}
              </p>
            )}

            {annotationsQuery.isLoading ? (
              <div className="py-8 text-sm text-fg-muted flex items-center gap-2">
                <Loader2 className="h-4 w-4 animate-spin" />
                Loading highlights...
              </div>
            ) : annotationsQuery.isError && !editingAnn ? (
              <div className="rounded-xl border border-danger-border bg-danger-soft px-4 py-3 text-sm text-danger-fg">
                Could not load highlights: {annotationsQuery.error.message}
              </div>
            ) : visibleAnnotations.length === 0 ? (
              <div className="py-5 text-sm text-fg-muted">
                No highlights or notes synced for this volume yet.
              </div>
            ) : (
              <div className="divide-y divide-border">
                {visibleAnnotations.map((ann) => {
                  const cm = colorMeta(ann.color)
                  const isEditing = editingAnn?.id === ann.id
                  const deleting =
                    deleteAnnotationMutation.isPending &&
                    deleteAnnotationMutation.variables === ann.id
                  return (
                    <article
                      key={ann.id}
                      className="py-4 first:pt-0 space-y-2 wrap-anywhere"
                    >
                      <div className="flex flex-wrap items-center justify-between gap-2">
                        <div className="flex flex-wrap items-center gap-2 min-w-0">
                          <span
                            title={`Color: ${cm.label}`}
                            className={`h-2.5 w-2.5 rounded-full shrink-0 ${cm.dot}`}
                          />
                          {ann.chapter && (
                            <span className="text-sm font-medium text-fg">
                              {ann.chapter}
                            </span>
                          )}
                          {ann.unanchored && (
                            <span
                              title="Could not be automatically re-anchored after replacing the EPUB"
                              className="inline-flex items-center gap-1 text-xs font-medium text-warning-fg"
                            >
                              <AlertTriangle className="h-3 w-3" />
                              Unanchored
                            </span>
                          )}
                          <span className="text-xs text-fg-muted tabular-nums">
                            {formatDateTime(ann.created_at)}
                          </span>
                        </div>

                        <div className="flex items-center gap-1">
                          {!editingAnn && !deleting && (
                            <button
                              type="button"
                              onClick={() => startEditAnnotation(ann)}
                              aria-label="Edit highlight note or color"
                              className="rounded-md p-1.5 text-fg-subtle hover:bg-fill-hover hover:text-fg transition-colors cursor-pointer"
                            >
                              <Pencil className="h-3.5 w-3.5" />
                            </button>
                          )}
                          <button
                            type="button"
                            disabled={deleting || isEditing}
                            onClick={() => deleteAnnotationMutation.mutate(ann.id)}
                            aria-label="Delete highlight"
                            className="rounded-md p-1.5 text-fg-subtle hover:bg-danger-soft hover:text-danger-fg disabled:opacity-40 transition-colors cursor-pointer"
                          >
                            {deleting ? (
                              <Loader2 className="h-3.5 w-3.5 animate-spin" />
                            ) : (
                              <Trash2 className="h-3.5 w-3.5" />
                            )}
                          </button>
                        </div>
                      </div>

                      <blockquote
                        className={`border-l-2 ${cm.border} pl-3.5 max-w-[70ch] text-base leading-relaxed text-fg whitespace-pre-line`}
                      >
                        {ann.text}
                      </blockquote>

                      {isEditing ? (
                        <form
                          onSubmit={(e) => {
                            e.preventDefault()
                            if (!canSave) return
                            updateAnnotationMutation.mutate({
                              annId: editingAnn.id,
                              revision: editingAnn.revision,
                              note: noteChanged ? editAnnNote : undefined,
                              color: colorChanged ? editAnnColor : undefined,
                            })
                          }}
                          className="rounded-lg border border-border bg-surface-sunken p-3 space-y-3"
                        >
                          {missingEdit ? (
                            <p role="alert" className="text-xs text-warning-fg">
                              This highlight is no longer available. Copy your draft before closing.
                            </p>
                          ) : conflict ? (
                            <div role="alert" className="space-y-2 rounded-lg border border-warning-border bg-warning-soft p-3 text-xs text-warning-fg">
                              <p>This highlight changed elsewhere. Your draft below hasn’t been saved.</p>
                              {ann.revision !== editingAnn.revision ? (
                                <>
                                  <p>Compare your draft with the saved note and color ({cm.label}):</p>
                                  <p className="max-h-40 overflow-auto whitespace-pre-wrap break-words">
                                    {ann.note || 'No note'}
                                  </p>
                                  <button
                                    type="button"
                                    className="cursor-pointer font-medium underline"
                                    onClick={() => startEditAnnotation(ann, true)}
                                  >
                                    Keep my changes and edit the latest version
                                  </button>
                                </>
                              ) : (
                                <button
                                  type="button"
                                  className="cursor-pointer underline"
                                  disabled={annotationsQuery.isFetching}
                                  onClick={() => void annotationsQuery.refetch()}
                                >
                                  {annotationsQuery.isFetching ? 'Loading latest version…' : 'Reload latest version to compare'}
                                </button>
                              )}
                            </div>
                          ) : saveError && (
                            <p role="alert" className="text-xs text-danger-fg">{saveError.message}</p>
                          )}
                          <div className="flex flex-wrap items-center gap-2">
                            <span className="text-xs font-medium text-fg-muted">Color</span>
                            <div className="flex items-center gap-1.5">
                              {HIGHLIGHT_COLORS.map((c) => {
                                const selected = editAnnColor.toLowerCase() === c.key
                                return (
                                  <button
                                    key={c.key}
                                    type="button"
                                    disabled={updateAnnotationMutation.isPending}
                                    onClick={() => setEditAnnColor(c.key)}
                                    title={c.label}
                                    aria-label={`Color ${c.label}`}
                                    aria-pressed={selected}
                                    className={`h-5 w-5 rounded-full ${c.dot} transition-transform cursor-pointer ${
                                      selected
                                        ? 'ring-2 ring-offset-2 ring-fg ring-offset-surface-raised scale-105'
                                        : 'opacity-75 hover:opacity-100'
                                    }`}
                                  />
                                )
                              })}
                            </div>
                          </div>

                          <div>
                            <label
                              htmlFor={`ann-note-${ann.id}`}
                              className="block text-xs font-medium text-fg-muted mb-1"
                            >
                              Note
                            </label>
                            <textarea
                              id={`ann-note-${ann.id}`}
                              rows={2}
                              value={editAnnNote}
                              readOnly={updateAnnotationMutation.isPending}
                              onChange={(e) => setEditAnnNote(e.target.value)}
                              placeholder="Add a personal margin note..."
                              className="w-full rounded-lg border border-border bg-surface px-3 py-2 text-sm text-fg placeholder:text-fg-subtle focus:border-border-strong"
                            />
                          </div>

                          <div className="flex items-center justify-end gap-2">
                            <button
                              type="button"
                              disabled={updateAnnotationMutation.isPending}
                              onClick={() => setEditingAnn(null)}
                              className="rounded-md px-2.5 py-1 text-sm text-fg-muted hover:text-fg cursor-pointer"
                            >
                              {conflict || missingEdit ? 'Discard draft' : 'Cancel'}
                            </button>
                            <button
                              type="submit"
                              disabled={!canSave}
                              className="inline-flex items-center gap-1 rounded-md bg-primary px-3 py-1 text-sm font-medium text-primary-fg hover:bg-primary-hover disabled:opacity-50 cursor-pointer"
                            >
                              {updateAnnotationMutation.isPending ? (
                                <Loader2 className="h-3 w-3 animate-spin" />
                              ) : (
                                <Check className="h-3 w-3" />
                              )}
                              Save
                            </button>
                          </div>
                        </form>
                      ) : (
                        ann.note &&
                        ann.note.trim() && (
                          <p className="pl-4 text-sm text-fg-muted leading-relaxed whitespace-pre-line break-words">
                            {ann.note}
                          </p>
                        )
                      )}
                    </article>
                  )
                })}
              </div>
            )}
          </div>
        )}

        {/* BOOKMARKS TAB */}
        {activeTab === 'bookmarks' && (
          <div className="space-y-3">
            {deleteBookmarkMutation.isError && (
              <p className="rounded-lg border border-danger-border bg-danger-soft px-3.5 py-2 text-xs text-danger-fg">
                {deleteBookmarkMutation.error.message}
              </p>
            )}

            {bookmarksQuery.isLoading ? (
              <div className="py-8 text-sm text-fg-muted flex items-center gap-2">
                <Loader2 className="h-4 w-4 animate-spin" />
                Loading bookmarks...
              </div>
            ) : bookmarksQuery.isError ? (
              <div className="rounded-xl border border-danger-border bg-danger-soft px-4 py-3 text-sm text-danger-fg">
                Could not load bookmarks: {bookmarksQuery.error.message}
              </div>
            ) : bookmarks.length === 0 ? (
              <div className="py-5 text-sm text-fg-muted">
                No bookmarks synced for this volume yet.
              </div>
            ) : (
              <div className="divide-y divide-border wrap-anywhere">
                {bookmarks.map((bm) => {
                  const deleting =
                    deleteBookmarkMutation.isPending && deleteBookmarkMutation.variables === bm.id
                  return (
                    <div
                      key={bm.id}
                      className="flex items-start justify-between gap-4 py-3.5"
                    >
                      <div className="min-w-0 flex-1 space-y-1">
                        <div className="flex flex-wrap items-center gap-2">
                          <span className="text-sm font-medium text-fg">
                            {bm.title || bm.name || 'Bookmark'}
                          </span>
                          <span className="text-sm font-medium text-primary tabular-nums">
                            {formatPercent(bm.percentage)}
                          </span>
                          <span className="text-xs text-fg-muted tabular-nums">
                            {formatDateTime(bm.created_at)}
                          </span>
                        </div>
                        {bm.summary && (
                          <p className="text-sm text-fg-muted leading-relaxed">{bm.summary}</p>
                        )}
                        {bm.xpath && (
                          <code
                            title={bm.xpath}
                            className="block truncate text-xs text-fg-muted max-w-xl"
                          >
                            {bm.xpath}
                          </code>
                        )}
                      </div>

                      <button
                        type="button"
                        disabled={deleting}
                        onClick={() => deleteBookmarkMutation.mutate(bm.id)}
                        aria-label="Delete bookmark"
                        className="rounded-md p-1.5 text-fg-subtle hover:bg-danger-soft hover:text-danger-fg disabled:opacity-40 transition-colors cursor-pointer shrink-0"
                      >
                        {deleting ? (
                          <Loader2 className="h-3.5 w-3.5 animate-spin" />
                        ) : (
                          <Trash2 className="h-3.5 w-3.5" />
                        )}
                      </button>
                    </div>
                  )
                })}
              </div>
            )}
          </div>
        )}

        {/* SESSIONS TAB */}
        {activeTab === 'sessions' && (
          <div className="space-y-4">
            {sessionsQuery.isSuccess && (
              <>
                <p className="text-sm">
                  {formatDuration(sessionsSummary.total_seconds)} across {sessionsSummary.session_count}{' '}
                  {sessionsSummary.session_count === 1 ? 'session' : 'sessions'}.
                  {sessionsSummary.last_session_at && (
                    <span className="text-fg-muted"> Last read {formatDateTime(sessionsSummary.last_session_at)}.</span>
                  )}
                </p>
                <BookPageStats summary={sessionsSummary} />
              </>
            )}

            {sessionsQuery.isLoading ? (
              <div className="py-8 text-sm text-fg-muted flex items-center gap-2">
                <Loader2 className="h-4 w-4 animate-spin" />
                Loading reading sessions...
              </div>
            ) : sessionsQuery.isError ? (
              <div className="rounded-xl border border-danger-border bg-danger-soft px-4 py-3 text-sm text-danger-fg">
                Could not load sessions: {sessionsQuery.error.message}
              </div>
            ) : sessions.length === 0 ? (
              <div className="py-5 text-sm text-fg-muted">
                No reading sessions recorded for this volume yet.
              </div>
            ) : (
              <div className="overflow-x-auto">
                <table className="w-full text-left text-sm">
                  <thead>
                    <tr className="border-b border-border text-sm text-fg-muted">
                      <th className="px-4 py-2.5">Started</th>
                      <th className="px-4 py-2.5">Ended</th>
                      <th className="px-4 py-2.5">Duration</th>
                      <th className="px-4 py-2.5 text-right">Device</th>
                    </tr>
                  </thead>
                  <tbody className="divide-y divide-border">
                    {sessions.slice(0, sessionLimit).map((s) => (
                      <tr key={s.id} className="hover:bg-fill-row-hover">
                        <td className="px-4 py-2.5 text-fg whitespace-nowrap tabular-nums">
                          {formatDateTime(s.started_at)}
                        </td>
                        <td className="px-4 py-2.5 text-fg-muted whitespace-nowrap tabular-nums">
                          {formatDateTime(s.ended_at)}
                        </td>
                        <td className="px-4 py-2.5 font-medium text-fg whitespace-nowrap tabular-nums">
                          {formatDuration(s.seconds)}
                        </td>
                        <td className="px-4 py-2.5 text-right text-fg-muted whitespace-nowrap">
                          {s.device_id || '—'}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
            {sessionsQuery.isSuccess && sessions.length > sessionLimit && (
              <button
                type="button"
                onClick={() => setSessionLimit(limit => limit + SESSION_BATCH_SIZE)}
                className="cursor-pointer rounded-lg border border-border bg-surface-raised px-3 py-2 text-sm font-medium text-fg hover:bg-fill-hover"
              >
                Show more sessions ({sessionLimit} of {sessions.length} shown)
              </button>
            )}
          </div>
        )}

        {/* SYNC HISTORY TAB */}
        {activeTab === 'history' && (
          <div className="space-y-3">
            {eventsQuery.isLoading ? (
              <div className="py-8 text-sm text-fg-muted flex items-center gap-2">
                <Loader2 className="h-4 w-4 animate-spin" />
                Loading sync events...
              </div>
            ) : events.length === 0 ? (
              <div className="py-5 text-sm text-fg-muted">
                No sync events recorded for this volume yet.
              </div>
            ) : (
              <div className="overflow-x-auto">
                <table className="w-full text-left text-sm">
                  <thead>
                    <tr className="border-b border-border text-sm text-fg-muted">
                      <th className="px-4 py-2.5">Device</th>
                      <th className="px-4 py-2.5">Timestamp</th>
                      <th className="px-4 py-2.5">Progress</th>
                      <th className="px-4 py-2.5">XPointer / Locator</th>
                      <th className="px-4 py-2.5 text-right">Status</th>
                    </tr>
                  </thead>
                  <tbody className="divide-y divide-border">
                    {events.map((ev) => {
                      const isZeroGuard =
                        !ev.accepted &&
                        (ev.reject_reason?.toLowerCase().includes('0') ||
                          ev.reject_reason?.toLowerCase().includes('zero') ||
                          ev.reject_reason?.toLowerCase().includes('guard'))
                      return (
                        <tr key={ev.id} className="hover:bg-fill-row-hover">
                          <td className="px-4 py-2.5 font-medium text-fg whitespace-nowrap">
                            {ev.device || ev.device_id || 'Manual / Web'}
                          </td>
                          <td className="px-4 py-2.5 text-fg-muted whitespace-nowrap tabular-nums">
                            {formatDateTime(ev.created_at)}
                          </td>
                          <td className="px-4 py-2.5 font-medium text-fg whitespace-nowrap tabular-nums">
                            {formatPercent(ev.percentage)}
                          </td>
                          <td className="px-4 py-2.5 max-w-xs">
                            <code
                              title={ev.progress_locator}
                              className="block truncate text-xs text-fg-muted"
                            >
                              {ev.progress_locator || '—'}
                            </code>
                          </td>
                          <td className="px-4 py-2.5 text-right whitespace-nowrap">
                            {ev.accepted ? (
                              <span className="inline-flex items-center gap-1 font-medium text-success-fg">
                                <CheckCircle2 className="h-3 w-3" />
                                Accepted
                              </span>
                            ) : (
                              <span
                                title={ev.reject_reason}
                                className="inline-flex items-center gap-1 font-medium text-danger-fg"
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
          </div>
        )}
      </section>

      <EditBookModal open={editOpen} onClose={() => setEditOpen(false)} book={book} />

      <CoverPickerModal
        open={coverPickerOpen}
        onClose={() => setCoverPickerOpen(false)}
        book={book}
        onApplied={() => {
          setActionError(null)
          setStatusBanner('Cover image updated.')
        }}
      />
    </div>
  )
}

function LockedFieldBadge({ field }: { field: string }) {
  return (
    <span
      title={`${field} is locked against Hardcover refreshes`}
      className="inline-flex items-center gap-1 text-xs font-medium text-warning-fg shrink-0"
    >
      <Lock className="h-2.5 w-2.5" />
      Locked
    </span>
  )
}

function SyncTabButton({
  active,
  onClick,
  icon,
  label,
}: {
  active: boolean
  onClick: () => void
  icon: React.ReactNode
  label: string
}) {
  return (
    <button
      type="button"
      onClick={onClick}
      aria-pressed={active}
      className={`inline-flex items-center gap-1.5 whitespace-nowrap border-b-2 px-2 py-2.5 text-sm font-medium transition-colors cursor-pointer focus-visible:-outline-offset-2 ${
        active ? 'border-primary text-primary' : 'border-transparent text-fg-muted hover:text-fg'
      }`}
    >
      <span className={active ? 'text-fg' : 'text-fg-subtle'}>{icon}</span>
      {label}
    </button>
  )
}
