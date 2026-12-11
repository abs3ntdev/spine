import { useEffect, useRef, useState, type ChangeEvent, type FormEvent } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import {
  Check,
  CheckCircle2,
  Image as ImageIcon,
  ImageUp,
  Loader2,
  Lock,
  Sparkles,
  Unlock,
} from 'lucide-react'
import { api } from '../lib/api'
import { coverUrl as buildCoverUrl } from '../lib/format'
import type { Book, UpdateBookInput } from '../lib/types'
import { BookCover } from './BookCover'
import { CoverPickerModal } from './CoverPickerModal'
import { HardcoverPicker, type HardcoverSelection } from './HardcoverPicker'
import { Modal } from './Modal'

interface EditBookModalProps {
  open: boolean
  onClose: () => void
  book: Book
}

export function EditBookModal({ open, onClose, book }: EditBookModalProps) {
  const qc = useQueryClient()
  const coverInputRef = useRef<HTMLInputElement>(null)
  const [tab, setTab] = useState<'fields' | 'hardcover'>('fields')
  const [coverPickerOpen, setCoverPickerOpen] = useState(false)

  const [title, setTitle] = useState(book.title)
  const [authorsStr, setAuthorsStr] = useState(
    (book.authors ?? []).map((a) => a.name).join(', ') || book.authors_text,
  )
  const [seriesName, setSeriesName] = useState(book.series_name ?? '')
  const [seriesIndex, setSeriesIndex] = useState(
    book.series_index != null ? String(book.series_index) : '',
  )
  const [publishedYear, setPublishedYear] = useState(
    book.published_year != null ? String(book.published_year) : '',
  )
  const [pageCount, setPageCount] = useState(book.page_count != null ? String(book.page_count) : '')
  const [isbn13, setIsbn13] = useState(book.isbn13 ?? '')
  const [tagsStr, setTagsStr] = useState((book.tags ?? []).join(', '))
  const [description, setDescription] = useState(book.description ?? '')
  const [coverUrl, setCoverUrl] = useState('')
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
    setTitle(book.title)
    setAuthorsStr((book.authors ?? []).map((a) => a.name).join(', ') || book.authors_text)
    setSeriesName(book.series_name ?? '')
    setSeriesIndex(book.series_index != null ? String(book.series_index) : '')
    setPublishedYear(book.published_year != null ? String(book.published_year) : '')
    setPageCount(book.page_count != null ? String(book.page_count) : '')
    setIsbn13(book.isbn13 ?? '')
    setTagsStr((book.tags ?? []).join(', '))
    setDescription(book.description ?? '')
    setCoverUrl('')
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
    if (!lockedFields.includes('title')) {
      setTitle(edition?.title || hc.title)
    }
    if (!lockedFields.includes('authors') && hc.authors && hc.authors.length > 0) {
      setAuthorsStr(hc.authors.map((a) => a.name).join(', '))
    }
    if (!lockedFields.includes('series')) {
      setSeriesName(hc.series_name ?? '')
      setSeriesIndex(hc.series_index != null ? String(hc.series_index) : '')
    }
    const year = edition?.release_year ?? hc.published_year
    setPublishedYear(year != null ? String(year) : '')
    const pages = edition?.pages ?? hc.page_count
    setPageCount(pages != null ? String(pages) : '')
    setIsbn13(edition?.isbn13 || hc.isbn13 || '')
    if (!lockedFields.includes('tags') && hc.tags && hc.tags.length > 0) {
      setTagsStr(hc.tags.join(', '))
    }
    if (!lockedFields.includes('description') && hc.description) {
      setDescription(hc.description)
    }
    const chosenCover = edition?.cover_url || hc.cover_url
    if (!lockedFields.includes('cover') && chosenCover) {
      setCoverUrl(chosenCover)
    }
    setTab('fields')
  }

  const updateMutation = useMutation({
    mutationFn: (payload: UpdateBookInput) => api.updateBook(book.id, payload),
    onSuccess: (updated) => {
      if (updated?.book) {
        qc.setQueryData(['book', book.id], updated)
      }
      void qc.invalidateQueries({ queryKey: ['book', book.id] })
      void qc.invalidateQueries({ queryKey: ['books'] })
      void qc.invalidateQueries({ queryKey: ['series'] })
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
      void qc.invalidateQueries({ queryKey: ['book', book.id] })
      void qc.invalidateQueries({ queryKey: ['books'] })
      void qc.invalidateQueries({ queryKey: ['series'] })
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
    const authors = authorsStr
      .split(',')
      .map((s) => s.trim())
      .filter(Boolean)
      .map((name) => ({ name }))
    const tags = tagsStr
      .split(',')
      .map((s) => s.trim())
      .filter(Boolean)
    const parsedSeriesIdx = seriesIndex.trim() ? Number(seriesIndex) : null
    const parsedYear = publishedYear.trim() ? Number.parseInt(publishedYear, 10) : null
    const parsedPages = pageCount.trim() ? Number.parseInt(pageCount, 10) : null

    const payload: UpdateBookInput = {
      title: title.trim() || book.title,
      authors,
      series_name: seriesName.trim() ? seriesName.trim() : null,
      series_index:
        parsedSeriesIdx !== null && !Number.isNaN(parsedSeriesIdx) ? parsedSeriesIdx : null,
      published_year: parsedYear !== null && !Number.isNaN(parsedYear) ? parsedYear : null,
      page_count: parsedPages !== null && !Number.isNaN(parsedPages) ? parsedPages : null,
      isbn13: isbn13.trim() ? isbn13.trim() : null,
      tags,
      description,
      hardcover_id: hardcoverId,
      hardcover_edition_id: hardcoverEditionId,
      locked_fields: lockedFields,
      ...(hcSelection ? { refresh_from_hardcover: true } : {}),
      ...(coverUrl ? { cover_url: coverUrl } : {}),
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
              disabled={updateMutation.isPending}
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
                  value={title}
                  onChange={(e) => setTitle(e.target.value)}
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
                  value={authorsStr}
                  onChange={(e) => setAuthorsStr(e.target.value)}
                  className="w-full rounded-lg border border-border bg-surface px-3 py-2 text-sm text-fg focus:border-border-strong focus:outline-none"
                />
              </div>

              <div>
                <div className="flex items-center justify-between mb-1">
                  <label className="block text-xs font-medium text-fg-muted" htmlFor="edit-series">
                    Series
                  </label>
                  <FieldLockButton
                    fieldLabel="series"
                    locked={isLocked('series')}
                    onToggle={() => toggleLock('series')}
                  />
                </div>
                <input
                  id="edit-series"
                  type="text"
                  value={seriesName}
                  onChange={(e) => setSeriesName(e.target.value)}
                  placeholder="e.g. The Stormlight Archive"
                  className="w-full rounded-lg border border-border bg-surface px-3 py-2 text-sm text-fg placeholder:text-fg-subtle focus:border-border-strong focus:outline-none"
                />
              </div>

              <div>
                <label
                  className="block text-xs font-medium text-fg-muted mb-1"
                  htmlFor="edit-series-index"
                >
                  Book number in series
                </label>
                <input
                  id="edit-series-index"
                  type="number"
                  step="0.1"
                  value={seriesIndex}
                  onChange={(e) => setSeriesIndex(e.target.value)}
                  placeholder="e.g. 1"
                  className="w-full rounded-lg border border-border bg-surface px-3 py-2 font-mono text-sm text-fg placeholder:text-fg-subtle focus:border-border-strong focus:outline-none"
                />
              </div>

              <div>
                <label className="block text-xs font-medium text-fg-muted mb-1" htmlFor="edit-isbn">
                  ISBN-13
                </label>
                <input
                  id="edit-isbn"
                  type="text"
                  value={isbn13}
                  onChange={(e) => setIsbn13(e.target.value)}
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
                    value={publishedYear}
                    onChange={(e) => setPublishedYear(e.target.value)}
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
                    value={pageCount}
                    onChange={(e) => setPageCount(e.target.value)}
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
                  value={tagsStr}
                  onChange={(e) => setTagsStr(e.target.value)}
                  placeholder="science fiction, classic, space opera"
                  className="w-full rounded-lg border border-border bg-surface px-3 py-2 text-sm text-fg placeholder:text-fg-subtle focus:border-border-strong focus:outline-none"
                />
              </div>

              <div className="sm:col-span-2 rounded-xl border border-border bg-surface-sunken p-3.5 space-y-3">
                <div className="flex flex-wrap items-center gap-4">
                  <BookCover
                    src={
                      coverUrl ||
                      (hasCover ? buildCoverUrl(book.id, coverRev, coverUpdatedAt) : null)
                    }
                    title={title || book.title}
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
                    value={coverUrl}
                    onChange={(e) => setCoverUrl(e.target.value)}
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
                  value={description}
                  onChange={(e) => setDescription(e.target.value)}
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
          setCoverUrl('')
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
