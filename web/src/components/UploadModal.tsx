import { useRef, useState, type DragEvent } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useNavigate } from 'react-router'
import { AlertCircle, BookUp, FileText, Loader2, Upload } from 'lucide-react'
import { ApiError, api } from '../lib/api'
import { invalidateBooks } from '../lib/bookCache'
import { formatBytes } from '../lib/format'
import type { Shelf } from '../lib/types'
import { HardcoverPicker, type HardcoverSelection } from './HardcoverPicker'
import { Modal } from './Modal'

interface UploadModalProps {
  open: boolean
  onClose: () => void
  shelves: Shelf[]
  defaultShelfId?: string
}

function guessQueryFromFilename(name: string): string {
  return name
    .replace(/\.epub$/i, '')
    .replace(/[_-]+/g, ' ')
    .replace(/\([^)]*\)|\[[^\]]*\]/g, '')
    .trim()
}

export function UploadModal({ open, ...props }: UploadModalProps) {
  return open ? <UploadForm {...props} /> : null
}

function UploadForm({ onClose, shelves, defaultShelfId = '' }: Omit<UploadModalProps, 'open'>) {
  const navigate = useNavigate()
  const qc = useQueryClient()
  const fileInputRef = useRef<HTMLInputElement>(null)

  const [file, setFile] = useState<File | null>(null)
  const [dragging, setDragging] = useState(false)
  const [shelfId, setShelfId] = useState(defaultShelfId)
  const [hcMatch, setHcMatch] = useState<HardcoverSelection | null>(null)
  const [showHardcover, setShowHardcover] = useState(false)
  const [localError, setLocalError] = useState<string | null>(null)

  const handleClose = () => {
    if (uploadMutation.isPending) return
    onClose()
  }

  const acceptFile = (incoming: File | undefined) => {
    if (!incoming || uploadMutation.isPending) return
    if (!incoming.name.toLowerCase().endsWith('.epub')) {
      setLocalError('Choose an .epub file to upload.')
      return
    }
    setLocalError(null)
    if (file) {
      setHcMatch(null)
      setShowHardcover(false)
    }
    uploadMutation.reset()
    setFile(incoming)
  }

  const handleDrop = (e: DragEvent<HTMLDivElement>) => {
    e.preventDefault()
    setDragging(false)
    acceptFile(e.dataTransfer.files?.[0])
  }

  const uploadMutation = useMutation({
    mutationFn: () => {
      if (!file) throw new Error('Select an EPUB file first')
      return api.uploadBook({
        file,
        hardcover_id: hcMatch?.book.id,
        hardcover_edition_id: hcMatch?.edition?.id,
        shelf_id: shelfId || undefined,
      })
    },
    onSuccess: (created) => {
      invalidateBooks(qc, created?.book?.id)
      void qc.invalidateQueries({ queryKey: ['shelves'] })
      onClose()
      if (created?.book?.id) {
        navigate(`/books/${created.book.id}`)
      }
    },
  })

  const isDuplicateError =
    uploadMutation.isError &&
    uploadMutation.error instanceof ApiError &&
    uploadMutation.error.status === 409

  return (
    <Modal
      open
      onClose={handleClose}
      title="Upload EPUB"
      subtitle="Add a book directly to the library. Standard and Picco variants are generated automatically."
      maxWidth="lg"
      footer={
        <>
          <button
            type="button"
            onClick={handleClose}
            disabled={uploadMutation.isPending}
            className="rounded-lg border border-border bg-surface-raised px-4 py-2 text-sm font-medium text-fg hover:bg-fill-hover transition-colors cursor-pointer"
          >
            Cancel
          </button>
          <button
            type="button"
            onClick={() => uploadMutation.mutate()}
            disabled={!file || uploadMutation.isPending}
            className="inline-flex items-center gap-2 rounded-lg bg-primary px-4 py-2 text-sm font-medium text-primary-fg hover:bg-primary-hover disabled:opacity-50 transition-colors cursor-pointer"
          >
            {uploadMutation.isPending ? (
              <>
                <Loader2 className="h-4 w-4 animate-spin" />
                Uploading...
              </>
            ) : (
              <>
                <BookUp className="h-4 w-4" />
                Add to library
              </>
            )}
          </button>
        </>
      }
    >
      <div className="space-y-5">
        <div
          onDragOver={(e) => {
            e.preventDefault()
            setDragging(true)
          }}
          onDragLeave={() => setDragging(false)}
          onDrop={handleDrop}
          onClick={() => fileInputRef.current?.click()}
          className={`flex flex-col items-center justify-center rounded-xl border border-dashed px-6 py-8 text-center transition-colors cursor-pointer ${
            dragging
              ? 'border-border-strong bg-fill-hover'
              : file
                ? 'border-border-strong bg-surface-sunken'
                : 'border-border bg-surface-sunken/60 hover:border-border-strong hover:bg-fill-row-hover'
          }`}
        >
          <input
            ref={fileInputRef}
            type="file"
            disabled={uploadMutation.isPending}
            accept=".epub,application/epub+zip"
            className="hidden"
            onChange={(e) => acceptFile(e.target.files?.[0])}
          />
          {file ? (
            <div className="flex flex-col items-center gap-2">
              <div className="flex h-10 w-10 items-center justify-center rounded-full border border-border bg-surface-raised text-fg">
                <FileText className="h-5 w-5" />
              </div>
              <p className="text-sm font-medium text-fg break-all">{file.name}</p>
              <p className="font-mono text-xs text-fg-muted tabular-nums">
                {formatBytes(file.size)} · Click to replace
              </p>
            </div>
          ) : (
            <div className="flex flex-col items-center gap-2">
              <div className="flex h-10 w-10 items-center justify-center rounded-full border border-border bg-surface-raised text-fg-muted">
                <Upload className="h-4 w-4" />
              </div>
              <p className="text-sm font-medium text-fg">
                Drop an EPUB here, or browse your computer
              </p>
              <p className="text-xs text-fg-muted">Accepts DRM-free .epub files</p>
            </div>
          )}
        </div>

        {isDuplicateError ? (
          <div className="flex items-start gap-2.5 rounded-lg border border-warning-border bg-warning-soft px-3.5 py-2.5 text-sm text-warning-fg">
            <AlertCircle className="h-4 w-4 shrink-0 mt-0.5" />
            <div>
              <p className="font-medium">This book is already in your library.</p>
              <p className="text-xs opacity-90 mt-0.5">
                An identical EPUB file has already been imported, so no duplicate volume was added.
              </p>
            </div>
          </div>
        ) : (
          (localError || uploadMutation.isError) && (
            <p className="rounded-lg border border-danger-border bg-danger-soft px-3.5 py-2.5 text-sm text-danger-fg">
              {localError || uploadMutation.error?.message}
            </p>
          )
        )}

        <div>
          <label className="block text-xs font-medium text-fg-muted mb-1.5" htmlFor="upload-shelf">
            Add to shelf (optional)
          </label>
          <select
            id="upload-shelf"
            value={shelfId}
            onChange={(e) => setShelfId(e.target.value)}
            className="w-full rounded-lg border border-border bg-surface px-3 py-2 text-sm text-fg focus:border-border-strong focus:outline-none"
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

        <div className="border-t border-border pt-4">
          <div className="flex items-center justify-between mb-3">
            <div>
              <p className="text-sm font-medium text-fg">Attach Hardcover metadata</p>
              <p className="text-xs text-fg-muted">
                Optional. Pulls canonical title, series, cover, and description during import.
              </p>
            </div>
            <button
              type="button"
              onClick={() => setShowHardcover((v) => !v)}
              className="rounded-lg border border-border bg-surface-raised px-2.5 py-1 text-xs font-medium text-fg hover:bg-fill-hover transition-colors cursor-pointer"
            >
              {showHardcover ? 'Hide search' : 'Search Hardcover'}
            </button>
          </div>
          {showHardcover && (
            <HardcoverPicker
              key={file?.name ?? 'empty'}
              initialQuery={file ? guessQueryFromFilename(file.name) : ''}
              selected={hcMatch}
              onSelect={setHcMatch}
              compact
            />
          )}
        </div>
      </div>
    </Modal>
  )
}
