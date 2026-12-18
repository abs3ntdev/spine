import { useEffect, useRef, useState, type ChangeEvent, type FormEvent } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import {
  Check,
  CheckCircle2,
  Image as ImageIcon,
  ImageUp,
  Loader2,
  Lock,
  Plus,
  Sparkles,
  Trash2,
  Unlock,
} from 'lucide-react'
import { api } from '../lib/api'
import { invalidateBooks } from '../lib/bookCache'
import { coverUrl as buildCoverUrl } from '../lib/format'
import { memberships } from '../lib/series'
import type { Book, SeriesMembership, UpdateBookInput } from '../lib/types'
import { BookCover } from './BookCover'
import { CoverPickerModal } from './CoverPickerModal'
import { HardcoverPicker, type HardcoverSelection } from './HardcoverPicker'
import { Modal } from './Modal'

interface EditBookModalProps {
  open: boolean
  onClose: () => void
  book: Book
}

function bookFields(book: Book) {
  return {
    title: book.title,
    authors: (book.authors ?? []).map((a) => a.name).join(', ') || book.authors_text,
    published_year: String(book.published_year ?? ''),
    page_count: String(book.page_count ?? ''),
    isbn13: book.isbn13 ?? '',
    tags: (book.tags ?? []).join(', '),
    description: book.description ?? '',
    cover_url: '',
  }
}

type FieldValues = Partial<ReturnType<typeof bookFields>>

function seriesRows(series: SeriesMembership[]) {
  return series.map((source) => ({
    source,
    name: source.name,
    position: String(source.position ?? ''),
    primary: source.primary,
  }))
}

type SeriesRow = ReturnType<typeof seriesRows>[number]

function serializeSeries(rows: SeriesRow[]): SeriesMembership[] {
  return rows.map(({ source, name, position, primary }) => ({
    // Keep the original identity through typing, but never transfer it to a new name.
    ...(name.trim().toLowerCase() === source.name.toLowerCase() ? source : {}),
    name: name.trim(),
    position: position === '' ? null : Number(position),
    primary,
  }))
}

function sameSeries(a: SeriesMembership[], b: SeriesMembership[]) {
  return a.length === b.length && a.every((s, i) =>
    s.name === b[i].name && s.position === b[i].position && s.primary === b[i].primary &&
    s.identifier === b[i].identifier && s.hardcover_id === b[i].hardcover_id &&
    s.featured === b[i].featured,
  )
}

function optionalNumber(value?: string) {
  if (value === undefined) return undefined
  return value.trim() && Number.isFinite(Number(value)) ? Number(value) : null
}

export function EditBookModal({ open, onClose, book }: EditBookModalProps) {
  const qc = useQueryClient()
  const coverInputRef = useRef<HTMLInputElement>(null)
  const [tab, setTab] = useState<'fields' | 'hardcover'>('fields')
  const [coverPickerOpen, setCoverPickerOpen] = useState(false)

  // Existing values are display fallbacks, not overrides of the server's Hardcover refresh.
  const [matched, setMatched] = useState<FieldValues>({})
  const [edits, setEdits] = useState<FieldValues>({})
  const [matchedSeries, setMatchedSeries] = useState<SeriesMembership[] | null>(null)
  const [editedSeries, setEditedSeries] = useState<SeriesRow[] | null>(null)
  const originalSeries = memberships(book)
  const rows = editedSeries ?? seriesRows(matchedSeries ?? originalSeries)
  const names = rows.map((row) => row.name.trim().toLowerCase())
  const duplicateSeries = new Set(names).size !== names.length
  const changes = { ...matched, ...edits }
  const fields = { ...bookFields(book), ...changes }
  const edit = (key: keyof FieldValues, value: string) => {
    setEdits((prev) => ({ ...prev, [key]: value }))
  }
  const [coverRev, setCoverRev] = useState(book.metadata_rev)
  const [coverUpdatedAt, setCoverUpdatedAt] = useState(book.updated_at)
  const [hasCover, setHasCover] = useState(Boolean(book.cover_path))
  const [coverUploadError, setCoverUploadError] = useState<string | null>(null)
  const [coverUploadSuccess, setCoverUploadSuccess] = useState<string | null>(null)
  const [hardcoverId, setHardcoverId] = useState<number | null>(book.hardcover_id ?? null)
  const [hardcoverEditionId, setHardcoverEditionId] = useState<number | null>(
    book.hardcover_edition_id ?? null,
  )
  const [hcSelection, setHcSelection] = useState<HardcoverSelection | null>(null)
  const [lockedFields, setLockedFields] = useState<string[]>(book.locked_fields ?? [])

  const isLocked = (field: string) => lockedFields.includes(field)

  const toggleLock = (field: string) => {
    setLockedFields((prev) =>
      prev.includes(field) ? prev.filter((f) => f !== field) : [...prev, field],
    )
  }

  useEffect(() => {
    if (!open) return
    setTab('fields')
    setCoverPickerOpen(false)
    setMatched({})
    setEdits({})
    setMatchedSeries(null)
    setEditedSeries(null)
    setCoverRev(book.metadata_rev)
    setCoverUpdatedAt(book.updated_at)
    setHasCover(Boolean(book.cover_path))
    setCoverUploadError(null)
    setCoverUploadSuccess(null)
    setHardcoverId(book.hardcover_id ?? null)
    setHardcoverEditionId(book.hardcover_edition_id ?? null)
    setHcSelection(null)
    setLockedFields(book.locked_fields ?? [])
    // Only reset form fields when modal opens or switches to a different book
    // so live cover updates do not wipe unsaved metadata edits.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, book.id])

  const applyHardcoverSelection = (sel: HardcoverSelection | null) => {
    setHcSelection(sel)
    if (!sel) return
    const { book: hc, edition } = sel
    setHardcoverId(hc.id)
    setHardcoverEditionId(edition?.id ?? hc.default_edition_id ?? null)
    const next: FieldValues = {}
    const remainingEdits = { ...edits }
    const apply = (
      key: keyof FieldValues,
      value: string | number | null | undefined,
      lock: string = key,
    ) => {
      if (isLocked(lock)) {
        if (matched[key] !== undefined) next[key] = matched[key]
      } else if (value != null && String(value).trim()) {
        next[key] = String(value)
        delete remainingEdits[key]
      }
    }
    apply('title', edition?.title || hc.title)
    apply('authors', hc.authors?.map((a) => a.name).join(', '))
    if (!isLocked('series')) {
      const series = memberships(hc)
      setMatchedSeries(series.length ? series : null)
      if (series.length) setEditedSeries(null)
    }
    apply('published_year', edition?.release_year ?? hc.published_year)
    apply('page_count', edition?.pages ?? hc.page_count)
    apply('isbn13', edition?.isbn13?.trim() || hc.isbn13)
    apply('tags', hc.tags?.join(', '))
    apply('description', hc.description)
    apply('cover_url', edition?.cover_url || hc.cover_url, 'cover')
    setMatched(next)
    setEdits(remainingEdits)
    setTab('fields')
  }

  const updateMutation = useMutation({
    mutationFn: (payload: UpdateBookInput) => api.updateBook(book.id, payload),
    onSuccess: (updated) => {
      if (updated?.book) {
        qc.setQueryData(['book', book.id], updated)
      }
      invalidateBooks(qc, book.id)
      onClose()
    },
  })

  const uploadCoverMutation = useMutation({
    mutationFn: (file: File) => api.uploadBookCover(book.id, file),
    onSuccess: (updated) => {
      setCoverUploadError(null)
      setCoverUploadSuccess('Cover uploaded and updated.')
      const nextRev = updated?.book?.metadata_rev
      setCoverRev((prev) => (nextRev !== undefined && nextRev !== prev ? nextRev : prev + 1))
      setCoverUpdatedAt(updated?.book?.updated_at ?? new Date().toISOString())
      setHasCover(true)
      if (updated?.book) {
        qc.setQueryData(['book', book.id], updated)
      }
      invalidateBooks(qc, book.id)
    },
    onError: (err) => {
      setCoverUploadSuccess(null)
      setCoverUploadError(err instanceof Error ? err.message : 'Failed to upload cover image.')
    },
  })

  const handleCoverFileChange = (e: ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0]
    e.target.value = ''
    if (!file) return
    if (!/\.(jpe?g|png|webp)$/i.test(file.name)) {
      setCoverUploadSuccess(null)
      setCoverUploadError('Choose a .jpg, .jpeg, .png, or .webp image file.')
      return
    }
    setCoverUploadError(null)
    setCoverUploadSuccess(null)
    uploadCoverMutation.mutate(file)
  }

  const handleSubmit = (e: FormEvent) => {
    e.preventDefault()
    // An absent field is left to the refresh; an edited empty string is a clear.
    const values = hcSelection ? changes : fields
    const series = serializeSeries(rows)
    const overrideMatch = hcSelection && matchedSeries && !sameSeries(series, matchedSeries)
    const seriesChanged = (editedSeries || matchedSeries) && !sameSeries(series, originalSeries)
    const authors = values.authors
      ?.split(',')
      .map((s) => s.trim())
      .filter(Boolean)
      .map((name) => ({ name }))
    const tags = values.tags
      ?.split(',')
      .map((s) => s.trim())
      .filter(Boolean)
    const payload: UpdateBookInput = {
      title: values.title?.trim() || undefined,
      authors,
      series: overrideMatch || seriesChanged ? series : undefined,
      published_year: optionalNumber(values.published_year),
      page_count: optionalNumber(values.page_count),
      isbn13: values.isbn13 === undefined ? undefined : values.isbn13.trim() || null,
      tags,
      description: values.description,
      hardcover_id: hardcoverId,
      hardcover_edition_id: hardcoverEditionId ?? (hcSelection ? undefined : null),
      locked_fields: lockedFields,
      ...(hcSelection ? { refresh_from_hardcover: true } : {}),
      cover_url: values.cover_url || undefined,
    }

    updateMutation.mutate(payload)
  }

  return (
    <>
      <Modal
        open={open}
        onClose={onClose}
        title="Edit metadata"
        subtitle="Update bibliographic fields directly or pull an edition from Hardcover."
        maxWidth="xl"
        footer={
          <>
            <button
              type="button"
              onClick={onClose}
              className="rounded-lg border border-border bg-surface-raised px-4 py-2 text-sm font-medium text-fg hover:bg-fill-hover transition-colors cursor-pointer"
            >
              Cancel
            </button>
            <button
              type="submit"
              form="edit-book-form"
              disabled={updateMutation.isPending || duplicateSeries}
              className="inline-flex items-center gap-2 rounded-lg bg-primary px-4 py-2 text-sm font-medium text-primary-fg hover:bg-primary-hover disabled:opacity-50 transition-colors cursor-pointer"
            >
              {updateMutation.isPending ? (
                <>
                  <Loader2 className="h-4 w-4 animate-spin" />
                  Saving...
                </>
              ) : (
                <>
                  <Check className="h-4 w-4" />
                  Save changes
                </>
              )}
            </button>
          </>
        }
      >
        <div className="mb-5 flex border-b border-border gap-6">
          <button
            type="button"
            onClick={() => setTab('fields')}
            className={`pb-2.5 text-sm font-medium border-b-2 transition-colors cursor-pointer ${
              tab === 'fields'
                ? 'border-fg text-fg'
                : 'border-transparent text-fg-muted hover:text-fg'
            }`}
          >
            Book details
          </button>
          <button
            type="button"
            onClick={() => setTab('hardcover')}
            className={`inline-flex items-center gap-1.5 pb-2.5 text-sm font-medium border-b-2 transition-colors cursor-pointer ${
              tab === 'hardcover'
                ? 'border-fg text-fg'
                : 'border-transparent text-fg-muted hover:text-fg'
            }`}
          >
            <Sparkles className="h-3.5 w-3.5" />
            Match Hardcover
          </button>
        </div>

        {updateMutation.isError && (
          <p className="mb-4 rounded-lg border border-danger-border bg-danger-soft px-3.5 py-2.5 text-sm text-danger-fg">
            {updateMutation.error.message}
          </p>
        )}

        {tab === 'hardcover' ? (
          <div className="space-y-3">
            <p className="text-sm text-fg-muted">
              Search Hardcover, inspect editions to match your cover and page count, then select to
              populate the form.
            </p>
            <HardcoverPicker
              initialQuery={book.title}
              selected={hcSelection}
              onSelect={applyHardcoverSelection}
            />
          </div>
        ) : (
          <form id="edit-book-form" onSubmit={handleSubmit} className="space-y-4">
            {hardcoverId && (
              <div className="flex items-center justify-between rounded-lg border border-border bg-surface-sunken px-3 py-2 text-xs">
                <span className="text-fg">
                  Linked to Hardcover book{' '}
                  <span className="font-mono font-medium">#{hardcoverId}</span>
                  {hardcoverEditionId && (
                    <>
                      {' '}
                      · Edition <span className="font-mono font-medium">#{hardcoverEditionId}</span>
                    </>
                  )}
                </span>
                <button
                  type="button"
                  onClick={() => {
                    setHardcoverId(null)
                    setHardcoverEditionId(null)
                    setHcSelection(null)
                  }}
                  className="text-fg-muted hover:text-danger-fg cursor-pointer"
                >
                  Unlink
                </button>
              </div>
            )}

            <div className="flex items-center gap-2 rounded-lg border border-border bg-surface-sunken px-3 py-2 text-xs text-fg-muted">
              <Lock className="h-3.5 w-3.5 text-fg-subtle shrink-0" />
              <span>
                Lock any field below to protect your edits when refreshing metadata from Hardcover.
              </span>
            </div>

            <div className="grid gap-4 sm:grid-cols-2">
              <div className="sm:col-span-2">
                <div className="flex items-center justify-between mb-1">
                  <label className="block text-xs font-medium text-fg-muted" htmlFor="edit-title">
                    Title
                  </label>
                  <FieldLockButton
                    fieldLabel="title"
                    locked={isLocked('title')}
                    onToggle={() => toggleLock('title')}
                  />
                </div>
                <input
                  id="edit-title"
                  type="text"
                  required
                  value={fields.title}
                  onChange={(e) => edit('title', e.target.value)}
                  className="w-full rounded-lg border border-border bg-surface px-3 py-2 text-sm text-fg focus:border-border-strong focus:outline-none"
                />
              </div>

              <div className="sm:col-span-2">
                <div className="flex items-center justify-between mb-1">
                  <label
                    className="block text-xs font-medium text-fg-muted"
                    htmlFor="edit-authors"
                  >
                    Authors (comma-separated)
                  </label>
                  <FieldLockButton
                    fieldLabel="authors"
                    locked={isLocked('authors')}
                    onToggle={() => toggleLock('authors')}
                  />
                </div>
                <input
                  id="edit-authors"
                  type="text"
                  value={fields.authors}
                  onChange={(e) => edit('authors', e.target.value)}
                  className="w-full rounded-lg border border-border bg-surface px-3 py-2 text-sm text-fg focus:border-border-strong focus:outline-none"
                />
              </div>

              <fieldset className="min-w-0 sm:col-span-2" aria-label="Series">
                <div className="flex items-center justify-between mb-1">
                  <span className="text-xs font-medium text-fg-muted">Series and position</span>
                  <FieldLockButton
                    fieldLabel="series"
                    locked={isLocked('series')}
                    onToggle={() => toggleLock('series')}
                  />
                </div>
                {rows.map((row, index) => (
                  <div
                    key={index}
                    className="mb-2 grid grid-cols-[minmax(0,1fr)_5.5rem] items-center gap-x-2 gap-y-1 border-b border-border pb-1 sm:grid-cols-[minmax(0,1fr)_7rem_auto_auto] sm:border-0 sm:pb-0"
                  >
                    <input
                      aria-label={`Series name ${index + 1}`}
                      required
                      pattern=".*\S.*"
                      placeholder="Series name"
                      value={row.name}
                      onChange={(e) => setEditedSeries(rows.map((r) =>
                        r === row ? { ...r, name: e.target.value } : r,
                      ))}
                      className="min-w-0 rounded-lg border border-border bg-surface px-3 py-2 text-sm text-fg focus:border-border-strong focus:outline-none"
                    />
                    <input
                      aria-label={`Position in series ${index + 1}`}
                      type="number"
                      step="any"
                      placeholder="Position"
                      value={row.position}
                      onChange={(e) => setEditedSeries(rows.map((r) =>
                        r === row ? { ...r, position: e.target.value } : r,
                      ))}
                      className="min-w-0 rounded-lg border border-border bg-surface px-2 py-2 font-mono text-sm text-fg focus:border-border-strong focus:outline-none"
                    />
                    <label className="flex cursor-pointer items-center gap-1.5 p-1.5 text-xs font-medium text-fg-muted">
                      <input
                        type="radio"
                        name="primary-series"
                        aria-label={`Primary series: ${row.name || index + 1}`}
                        checked={row.primary}
                        onChange={() => setEditedSeries(rows.map((r) => ({ ...r, primary: r === row })))}
                        className="accent-primary"
                      />
                      Primary
                    </label>
                    <button
                      type="button"
                      aria-label={`Remove series: ${row.name || index + 1}`}
                      onClick={() => {
                        const rest = rows.filter((r) => r !== row)
                        if (row.primary && rest.length) rest[0] = { ...rest[0], primary: true }
                        setEditedSeries(rest)
                      }}
                      className="cursor-pointer justify-self-end rounded-lg p-2 text-fg-muted hover:bg-danger-soft hover:text-danger-fg"
                    >
                      <Trash2 className="h-4 w-4" />
                    </button>
                  </div>
                ))}
                {duplicateSeries && (
                  <p role="alert" className="mb-2 text-xs text-danger-fg">Use a different name for each series.</p>
                )}
                <button
                  type="button"
                  onClick={() => setEditedSeries([
                    ...rows,
                    ...seriesRows([{ name: '', position: null, primary: rows.length === 0 }]),
                  ])}
                  className="inline-flex cursor-pointer items-center gap-1 rounded-lg border border-border bg-surface px-2.5 py-1.5 text-xs font-medium text-fg hover:bg-fill-hover"
                >
                  <Plus className="h-3.5 w-3.5" /> Add series
                </button>
              </fieldset>

              <div>
                <label className="block text-xs font-medium text-fg-muted mb-1" htmlFor="edit-isbn">
                  ISBN-13
                </label>
                <input
                  id="edit-isbn"
                  type="text"
                  value={fields.isbn13}
                  onChange={(e) => edit('isbn13', e.target.value)}
                  className="w-full rounded-lg border border-border bg-surface px-3 py-2 font-mono text-sm text-fg focus:border-border-strong focus:outline-none"
                />
              </div>

              <div className="grid grid-cols-2 gap-3">
                <div>
                  <label
                    className="block text-xs font-medium text-fg-muted mb-1"
                    htmlFor="edit-year"
                  >
                    Published year
                  </label>
                  <input
                    id="edit-year"
                    type="number"
                    value={fields.published_year}
                    onChange={(e) => edit('published_year', e.target.value)}
                    className="w-full rounded-lg border border-border bg-surface px-3 py-2 font-mono text-sm text-fg focus:border-border-strong focus:outline-none"
                  />
                </div>
                <div>
                  <label
                    className="block text-xs font-medium text-fg-muted mb-1"
                    htmlFor="edit-pages"
                  >
                    Pages
                  </label>
                  <input
                    id="edit-pages"
                    type="number"
                    value={fields.page_count}
                    onChange={(e) => edit('page_count', e.target.value)}
                    className="w-full rounded-lg border border-border bg-surface px-3 py-2 font-mono text-sm text-fg focus:border-border-strong focus:outline-none"
                  />
                </div>
              </div>

              <div className="sm:col-span-2">
                <div className="flex items-center justify-between mb-1">
                  <label className="block text-xs font-medium text-fg-muted" htmlFor="edit-tags">
                    Tags (comma-separated)
                  </label>
                  <FieldLockButton
                    fieldLabel="tags"
                    locked={isLocked('tags')}
                    onToggle={() => toggleLock('tags')}
                  />
                </div>
                <input
                  id="edit-tags"
                  type="text"
                  value={fields.tags}
                  onChange={(e) => edit('tags', e.target.value)}
                  placeholder="science fiction, classic, space opera"
                  className="w-full rounded-lg border border-border bg-surface px-3 py-2 text-sm text-fg placeholder:text-fg-subtle focus:border-border-strong focus:outline-none"
                />
              </div>

              <div className="sm:col-span-2 rounded-xl border border-border bg-surface-sunken p-3.5 space-y-3">
                <div className="flex flex-wrap items-center gap-4">
                  <BookCover
                    src={
                      fields.cover_url ||
                      (hasCover ? buildCoverUrl(book.id, coverRev, coverUpdatedAt) : null)
                    }
                    title={fields.title || book.title}
                    size="sm"
                  />
                  <div className="flex-1 min-w-0 space-y-2">
                    <div className="flex items-start justify-between gap-2">
                      <div>
                        <p className="text-xs font-medium text-fg">Cover artwork</p>
                        <p className="text-[11px] text-fg-muted">
                          Search online editions, upload an image file, or paste an image URL below.
                        </p>
                      </div>
                      <FieldLockButton
                        fieldLabel="cover"
                        locked={isLocked('cover')}
                        onToggle={() => toggleLock('cover')}
                      />
                    </div>
                    <div className="flex flex-wrap items-center gap-2">
                      <button
                        type="button"
                        onClick={() => setCoverPickerOpen(true)}
                        className="inline-flex items-center gap-1.5 rounded-lg bg-primary px-3 py-1.5 text-xs font-medium text-primary-fg hover:bg-primary-hover transition-colors cursor-pointer"
                      >
                        <ImageIcon className="h-3.5 w-3.5" />
                        Find cover online
                      </button>

                      <input
                        ref={coverInputRef}
                        type="file"
                        accept=".jpg,.jpeg,.png,.webp,image/jpeg,image/png,image/webp"
                        className="hidden"
                        onChange={handleCoverFileChange}
                      />
                      <button
                        type="button"
                        disabled={uploadCoverMutation.isPending}
                        onClick={() => coverInputRef.current?.click()}
                        className="inline-flex items-center gap-1.5 rounded-lg border border-border bg-surface-raised px-3 py-1.5 text-xs font-medium text-fg hover:bg-fill-hover disabled:opacity-50 transition-colors cursor-pointer"
                      >
                        {uploadCoverMutation.isPending ? (
                          <>
                            <Loader2 className="h-3.5 w-3.5 animate-spin" />
                            Uploading...
                          </>
                        ) : (
                          <>
                            <ImageUp className="h-3.5 w-3.5" />
                            Upload file
                          </>
                        )}
                      </button>
                      <span className="text-[11px] text-fg-subtle">JPG, PNG, or WebP</span>
                    </div>
                  </div>
                </div>

                {coverUploadSuccess && (
                  <p className="inline-flex items-center gap-1.5 text-xs font-medium text-success-fg">
                    <CheckCircle2 className="h-3.5 w-3.5 shrink-0" />
                    {coverUploadSuccess}
                  </p>
                )}

                {coverUploadError && (
                  <p className="rounded-lg border border-danger-border bg-danger-soft px-3 py-2 text-xs text-danger-fg">
                    {coverUploadError}
                  </p>
                )}

                <div>
                  <label
                    className="block text-xs font-medium text-fg-muted mb-1"
                    htmlFor="edit-cover-url"
                  >
                    Cover image URL (optional override)
                  </label>
                  <input
                    id="edit-cover-url"
                    type="url"
                    value={fields.cover_url}
                    onChange={(e) => edit('cover_url', e.target.value)}
                    placeholder="Leave blank to keep existing cover"
                    className="w-full rounded-lg border border-border bg-surface px-3 py-2 text-sm text-fg placeholder:text-fg-subtle focus:border-border-strong focus:outline-none"
                  />
                </div>
              </div>

              <div className="sm:col-span-2">
                <div className="flex items-center justify-between mb-1">
                  <label className="block text-xs font-medium text-fg-muted" htmlFor="edit-desc">
                    Description
                  </label>
                  <FieldLockButton
                    fieldLabel="description"
                    locked={isLocked('description')}
                    onToggle={() => toggleLock('description')}
                  />
                </div>
                <textarea
                  id="edit-desc"
                  rows={4}
                  value={fields.description}
                  onChange={(e) => edit('description', e.target.value)}
                  className="w-full rounded-lg border border-border bg-surface px-3 py-2 text-sm text-fg leading-relaxed focus:border-border-strong focus:outline-none"
                />
              </div>
            </div>
          </form>
        )}
      </Modal>

      <CoverPickerModal
        open={coverPickerOpen}
        onClose={() => setCoverPickerOpen(false)}
        book={book}
        onApplied={(updated) => {
          edit('cover_url', '')
          setCoverUploadError(null)
          setCoverUploadSuccess('Cover updated.')
          const nextRev = updated?.book?.metadata_rev
          setCoverRev((prev) => (nextRev !== undefined && nextRev !== prev ? nextRev : prev + 1))
          setCoverUpdatedAt(updated?.book?.updated_at ?? new Date().toISOString())
          setHasCover(true)
        }}
      />
    </>
  )
}

function FieldLockButton({
  fieldLabel,
  locked,
  onToggle,
}: {
  fieldLabel: string
  locked: boolean
  onToggle: () => void
}) {
  return (
    <button
      type="button"
      onClick={onToggle}
      aria-pressed={locked}
      aria-label={locked ? `Unlock ${fieldLabel}` : `Lock ${fieldLabel}`}
      title={
        locked
          ? `Locked: ${fieldLabel} will not be overwritten by Hardcover refreshes`
          : `Lock ${fieldLabel} against Hardcover refreshes`
      }
      className={`inline-flex items-center gap-1 rounded-full border px-2 py-0.5 text-[11px] font-medium transition-colors cursor-pointer shrink-0 ${
        locked
          ? 'border-warning-border bg-warning-soft text-warning-fg'
          : 'border-transparent text-fg-subtle hover:border-border hover:bg-fill-hover hover:text-fg-muted'
      }`}
    >
      {locked ? <Lock className="h-3 w-3" /> : <Unlock className="h-3 w-3" />}
      {locked ? 'Locked' : 'Lock'}
    </button>
  )
}
