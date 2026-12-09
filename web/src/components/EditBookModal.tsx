import { useEffect, useRef, useState, type ChangeEvent, type FormEvent } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { Check, CheckCircle2, ImageUp, Loader2, Sparkles } from 'lucide-react'
import { api } from '../lib/api'
import { coverUrl as buildCoverUrl } from '../lib/format'
import type { Book, UpdateBookInput } from '../lib/types'
import { BookCover } from './BookCover'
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
  const [hasCover, setHasCover] = useState(Boolean(book.cover_path))
  const [coverUploadError, setCoverUploadError] = useState<string | null>(null)
  const [coverUploadSuccess, setCoverUploadSuccess] = useState<string | null>(null)
  const [hardcoverId, setHardcoverId] = useState<number | null>(book.hardcover_id ?? null)
  const [hardcoverEditionId, setHardcoverEditionId] = useState<number | null>(
    book.hardcover_edition_id ?? null,
  )
  const [hcSelection, setHcSelection] = useState<HardcoverSelection | null>(null)

  useEffect(() => {
    if (!open) return
    setTab('fields')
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
    setHasCover(Boolean(book.cover_path))
    setCoverUploadError(null)
    setCoverUploadSuccess(null)
    setHardcoverId(book.hardcover_id ?? null)
    setHardcoverEditionId(book.hardcover_edition_id ?? null)
    setHcSelection(null)
    // Only reset form fields when modal opens or switches to a different book
    // so live cover uploads do not wipe unsaved metadata edits.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, book.id])

  const applyHardcoverSelection = (sel: HardcoverSelection | null) => {
    setHcSelection(sel)
    if (!sel) return
    const { book: hc, edition } = sel
    setHardcoverId(hc.id)
    setHardcoverEditionId(edition?.id ?? hc.default_edition_id ?? null)
    setTitle(edition?.title || hc.title)
    if (hc.authors && hc.authors.length > 0) {
      setAuthorsStr(hc.authors.map((a) => a.name).join(', '))
    }
    setSeriesName(hc.series_name ?? '')
    setSeriesIndex(hc.series_index != null ? String(hc.series_index) : '')
    const year = edition?.release_year ?? hc.published_year
    setPublishedYear(year != null ? String(year) : '')
    const pages = edition?.pages ?? hc.page_count
    setPageCount(pages != null ? String(pages) : '')
    setIsbn13(edition?.isbn13 || hc.isbn13 || '')
    if (hc.tags && hc.tags.length > 0) {
      setTagsStr(hc.tags.join(', '))
    }
    if (hc.description) {
      setDescription(hc.description)
    }
    const chosenCover = edition?.cover_url || hc.cover_url
    if (chosenCover) {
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
      ...(hcSelection ? { refresh_from_hardcover: true } : {}),
      ...(coverUrl ? { cover_url: coverUrl } : {}),
    }

    updateMutation.mutate(payload)
  }

  return (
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
            className="rounded-md border border-rule bg-paper px-4 py-2 text-sm font-medium text-ink hover:bg-surface transition-colors cursor-pointer"
          >
            Cancel
          </button>
          <button
            type="submit"
            form="edit-book-form"
            disabled={updateMutation.isPending}
            className="inline-flex items-center gap-2 rounded-md bg-cloth px-4 py-2 text-sm font-medium text-white hover:bg-cloth-hover disabled:opacity-50 transition-colors cursor-pointer"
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
      <div className="mb-5 flex border-b border-rule gap-6">
        <button
          type="button"
          onClick={() => setTab('fields')}
          className={`pb-2.5 text-sm font-medium border-b-2 transition-colors cursor-pointer ${
            tab === 'fields'
              ? 'border-cloth text-ink'
              : 'border-transparent text-ink-muted hover:text-ink'
          }`}
        >
          Book details
        </button>
        <button
          type="button"
          onClick={() => setTab('hardcover')}
          className={`inline-flex items-center gap-1.5 pb-2.5 text-sm font-medium border-b-2 transition-colors cursor-pointer ${
            tab === 'hardcover'
              ? 'border-cloth text-ink'
              : 'border-transparent text-ink-muted hover:text-ink'
          }`}
        >
          <Sparkles className="h-3.5 w-3.5" />
          Match Hardcover
        </button>
      </div>

      {updateMutation.isError && (
        <p className="mb-4 rounded-md border border-wax/30 bg-wax-soft px-3.5 py-2.5 text-sm text-wax">
          {updateMutation.error.message}
        </p>
      )}

      {tab === 'hardcover' ? (
        <div className="space-y-3">
          <p className="text-sm text-ink-muted">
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
            <div className="flex items-center justify-between rounded-md border border-cloth/30 bg-cloth-soft/50 px-3 py-2 text-xs">
              <span className="text-ink">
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
                className="text-ink-muted hover:text-wax cursor-pointer"
              >
                Unlink
              </button>
            </div>
          )}

          <div className="grid gap-4 sm:grid-cols-2">
            <div className="sm:col-span-2">
              <label className="block text-xs font-medium text-ink-muted mb-1" htmlFor="edit-title">
                Title
              </label>
              <input
                id="edit-title"
                type="text"
                required
                value={title}
                onChange={(e) => setTitle(e.target.value)}
                className="w-full rounded-md border border-rule bg-card px-3 py-2 text-sm text-ink focus:border-cloth focus:outline-none"
              />
            </div>

            <div className="sm:col-span-2">
              <label
                className="block text-xs font-medium text-ink-muted mb-1"
                htmlFor="edit-authors"
              >
                Authors (comma-separated)
              </label>
              <input
                id="edit-authors"
                type="text"
                value={authorsStr}
                onChange={(e) => setAuthorsStr(e.target.value)}
                className="w-full rounded-md border border-rule bg-card px-3 py-2 text-sm text-ink focus:border-cloth focus:outline-none"
              />
            </div>

            <div>
              <label
                className="block text-xs font-medium text-ink-muted mb-1"
                htmlFor="edit-series"
              >
                Series
              </label>
              <input
                id="edit-series"
                type="text"
                value={seriesName}
                onChange={(e) => setSeriesName(e.target.value)}
                placeholder="e.g. The Stormlight Archive"
                className="w-full rounded-md border border-rule bg-card px-3 py-2 text-sm text-ink placeholder:text-ink-faint focus:border-cloth focus:outline-none"
              />
            </div>

            <div>
              <label
                className="block text-xs font-medium text-ink-muted mb-1"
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
                className="w-full rounded-md border border-rule bg-card px-3 py-2 font-mono text-sm text-ink placeholder:text-ink-faint focus:border-cloth focus:outline-none"
              />
            </div>

            <div>
              <label className="block text-xs font-medium text-ink-muted mb-1" htmlFor="edit-isbn">
                ISBN-13
              </label>
              <input
                id="edit-isbn"
                type="text"
                value={isbn13}
                onChange={(e) => setIsbn13(e.target.value)}
                className="w-full rounded-md border border-rule bg-card px-3 py-2 font-mono text-sm text-ink focus:border-cloth focus:outline-none"
              />
            </div>

            <div className="grid grid-cols-2 gap-3">
              <div>
                <label
                  className="block text-xs font-medium text-ink-muted mb-1"
                  htmlFor="edit-year"
                >
                  Published year
                </label>
                <input
                  id="edit-year"
                  type="number"
                  value={publishedYear}
                  onChange={(e) => setPublishedYear(e.target.value)}
                  className="w-full rounded-md border border-rule bg-card px-3 py-2 font-mono text-sm text-ink focus:border-cloth focus:outline-none"
                />
              </div>
              <div>
                <label
                  className="block text-xs font-medium text-ink-muted mb-1"
                  htmlFor="edit-pages"
                >
                  Pages
                </label>
                <input
                  id="edit-pages"
                  type="number"
                  value={pageCount}
                  onChange={(e) => setPageCount(e.target.value)}
                  className="w-full rounded-md border border-rule bg-card px-3 py-2 font-mono text-sm text-ink focus:border-cloth focus:outline-none"
                />
              </div>
            </div>

            <div className="sm:col-span-2">
              <label className="block text-xs font-medium text-ink-muted mb-1" htmlFor="edit-tags">
                Tags (comma-separated)
              </label>
              <input
                id="edit-tags"
                type="text"
                value={tagsStr}
                onChange={(e) => setTagsStr(e.target.value)}
                placeholder="science fiction, classic, space opera"
                className="w-full rounded-md border border-rule bg-card px-3 py-2 text-sm text-ink placeholder:text-ink-faint focus:border-cloth focus:outline-none"
              />
            </div>

            <div className="sm:col-span-2 rounded-md border border-rule bg-surface/40 p-3.5 space-y-3">
              <div className="flex flex-wrap items-center gap-4">
                <BookCover
                  src={coverUrl || (hasCover ? buildCoverUrl(book.id, coverRev) : null)}
                  title={title || book.title}
                  size="sm"
                />
                <div className="flex-1 min-w-0 space-y-2">
                  <div>
                    <p className="text-xs font-medium text-ink">Cover artwork</p>
                    <p className="text-[11px] text-ink-muted">
                      Upload a custom cover image directly or paste an image URL below.
                    </p>
                  </div>
                  <div className="flex flex-wrap items-center gap-2">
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
                      className="inline-flex items-center gap-1.5 rounded-md border border-rule bg-card px-3 py-1.5 text-xs font-medium text-ink hover:border-cloth hover:text-cloth disabled:opacity-50 transition-colors cursor-pointer"
                    >
                      {uploadCoverMutation.isPending ? (
                        <>
                          <Loader2 className="h-3.5 w-3.5 animate-spin" />
                          Uploading...
                        </>
                      ) : (
                        <>
                          <ImageUp className="h-3.5 w-3.5" />
                          Upload Cover File
                        </>
                      )}
                    </button>
                    <span className="text-[11px] text-ink-faint">JPG, PNG, or WebP</span>
                  </div>
                </div>
              </div>

              {coverUploadSuccess && (
                <p className="inline-flex items-center gap-1.5 text-xs font-medium text-cloth">
                  <CheckCircle2 className="h-3.5 w-3.5 shrink-0" />
                  {coverUploadSuccess}
                </p>
              )}

              {coverUploadError && (
                <p className="rounded-md border border-wax/30 bg-wax-soft px-3 py-2 text-xs text-wax">
                  {coverUploadError}
                </p>
              )}

              <div>
                <label
                  className="block text-xs font-medium text-ink-muted mb-1"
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
                  className="w-full rounded-md border border-rule bg-card px-3 py-2 text-sm text-ink placeholder:text-ink-faint focus:border-cloth focus:outline-none"
                />
              </div>
            </div>

            <div className="sm:col-span-2">
              <label className="block text-xs font-medium text-ink-muted mb-1" htmlFor="edit-desc">
                Description
              </label>
              <textarea
                id="edit-desc"
                rows={4}
                value={description}
                onChange={(e) => setDescription(e.target.value)}
                className="w-full rounded-md border border-rule bg-card px-3 py-2 text-sm text-ink leading-relaxed focus:border-cloth focus:outline-none"
              />
            </div>
          </div>
        </form>
      )}
    </Modal>
  )
}
