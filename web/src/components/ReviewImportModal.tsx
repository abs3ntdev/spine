import { useEffect, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { Check, ChevronDown, ChevronRight, FileText, Loader2, Sparkles } from 'lucide-react'
import { api } from '../lib/api'
import { formatBytes } from '../lib/format'
import type { Download, Shelf } from '../lib/types'
import { HardcoverPicker, type HardcoverSelection } from './HardcoverPicker'
import { Modal } from './Modal'

interface ReviewImportModalProps {
  download: Download | null
  onClose: () => void
  shelves: Shelf[]
}

interface FileSelectionState {
  selected: boolean
  shelfId: string
  hardcover: HardcoverSelection | null
  pickerOpen: boolean
}

function cleanFileNameForSearch(name: string): string {
  return name
    .replace(/\.[^.]+$/, '')
    .replace(/[_-]+/g, ' ')
    .replace(/\([^)]*\)|\[[^\]]*\]/g, '')
    .trim()
}

export function ReviewImportModal({ download, onClose, shelves }: ReviewImportModalProps) {
  const qc = useQueryClient()
  const [rows, setRows] = useState<Record<string, FileSelectionState>>({})

  useEffect(() => {
    if (!download) return
    const initial: Record<string, FileSelectionState> = {}
    const files = download.candidate_files ?? []
    for (const f of files) {
      const isEpub = f.name.toLowerCase().endsWith('.epub') || f.format?.toLowerCase() === 'epub'
      initial[f.path] = {
        selected: isEpub || files.length === 1,
        shelfId: download.target_shelf_id ?? '',
        hardcover: null,
        pickerOpen: false,
      }
    }
    setRows(initial)
  }, [download])

  const importMutation = useMutation({
    mutationFn: () => {
      if (!download) throw new Error('No download selected')
      const files = download.candidate_files ?? []
      const selections = files
        .filter((f) => rows[f.path]?.selected)
        .map((f) => {
          const state = rows[f.path]
          return {
            path: f.path,
            hardcover_id: state?.hardcover?.book.id,
            hardcover_edition_id: state?.hardcover?.edition?.id,
            shelf_id: state?.shelfId || undefined,
          }
        })
      return api.importDownload(download.id, selections)
    },
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['downloads'] })
      void qc.invalidateQueries({ queryKey: ['books'] })
      void qc.invalidateQueries({ queryKey: ['series'] })
      void qc.invalidateQueries({ queryKey: ['shelves'] })
      onClose()
    },
  })

  if (!download) return null

  const files = download.candidate_files ?? []
  const selectedCount = files.filter((f) => rows[f.path]?.selected).length

  const updateRow = (path: string, patch: Partial<FileSelectionState>) => {
    setRows((prev) => ({
      ...prev,
      [path]: { ...prev[path], ...patch },
    }))
  }

  return (
    <Modal
      open={Boolean(download)}
      onClose={onClose}
      title="Review & import files"
      subtitle={download.release_title}
      maxWidth="2xl"
      footer={
        <>
          <span className="mr-auto text-xs text-ink-muted">
            {selectedCount} of {files.length} files selected
          </span>
          <button
            type="button"
            onClick={onClose}
            className="rounded-md border border-rule bg-paper px-4 py-2 text-sm font-medium text-ink hover:bg-surface transition-colors cursor-pointer"
          >
            Cancel
          </button>
          <button
            type="button"
            onClick={() => importMutation.mutate()}
            disabled={selectedCount === 0 || importMutation.isPending}
            className="inline-flex items-center gap-2 rounded-md bg-cloth px-4 py-2 text-sm font-medium text-white hover:bg-cloth-hover disabled:opacity-50 transition-colors cursor-pointer"
          >
            {importMutation.isPending ? (
              <>
                <Loader2 className="h-4 w-4 animate-spin" />
                Importing...
              </>
            ) : (
              <>
                <Check className="h-4 w-4" />
                Import {selectedCount} {selectedCount === 1 ? 'book' : 'books'}
              </>
            )}
          </button>
        </>
      }
    >
      <div className="space-y-4">
        <p className="text-sm text-ink-muted">
          This release contains multiple ebook files. Choose which volumes to import into Spine and
          optionally match each file to its Hardcover entry.
        </p>

        {importMutation.isError && (
          <p className="rounded-md border border-wax/30 bg-wax-soft px-3.5 py-2.5 text-sm text-wax">
            {importMutation.error.message}
          </p>
        )}

        <div className="divide-y divide-rule rounded-lg border border-rule bg-card">
          {files.map((file) => {
            const state = rows[file.path] ?? {
              selected: false,
              shelfId: '',
              hardcover: null,
              pickerOpen: false,
            }
            return (
              <div key={file.path} className="p-3.5 space-y-3">
                <div className="flex flex-wrap items-center gap-3">
                  <label className="flex items-center gap-3 flex-1 min-w-0 cursor-pointer">
                    <input
                      type="checkbox"
                      checked={state.selected}
                      onChange={(e) => updateRow(file.path, { selected: e.target.checked })}
                      className="h-4 w-4 rounded border-rule-strong accent-cloth"
                    />
                    <FileText className="h-4 w-4 text-ink-muted shrink-0" />
                    <div className="min-w-0">
                      <p className="text-sm font-medium text-ink truncate">{file.name}</p>
                      <p className="font-mono text-xs text-ink-muted tabular-nums">
                        {formatBytes(file.size_bytes)}
                        {file.format ? ` · ${file.format.toUpperCase()}` : ''}
                      </p>
                    </div>
                  </label>

                  <div className="flex items-center gap-2 shrink-0">
                    <select
                      aria-label={`Shelf for ${file.name}`}
                      value={state.shelfId}
                      onChange={(e) => updateRow(file.path, { shelfId: e.target.value })}
                      disabled={!state.selected}
                      className="rounded-md border border-rule bg-paper px-2.5 py-1.5 text-xs text-ink disabled:opacity-50 focus:border-cloth focus:outline-none"
                    >
                      <option value="">No shelf</option>
                      {shelves.map((s) => (
                        <option key={s.id} value={s.id}>
                          {s.name}
                        </option>
                      ))}
                    </select>

                    <button
                      type="button"
                      disabled={!state.selected}
                      onClick={() => updateRow(file.path, { pickerOpen: !state.pickerOpen })}
                      className={`inline-flex items-center gap-1 rounded-md border px-2.5 py-1.5 text-xs font-medium transition-colors cursor-pointer disabled:opacity-40 ${
                        state.hardcover
                          ? 'border-cloth/50 bg-cloth-soft text-cloth'
                          : 'border-rule bg-paper text-ink hover:bg-surface'
                      }`}
                    >
                      <Sparkles className="h-3.5 w-3.5" />
                      {state.hardcover ? state.hardcover.book.title.slice(0, 20) : 'Match Hardcover'}
                      {state.pickerOpen ? (
                        <ChevronDown className="h-3.5 w-3.5" />
                      ) : (
                        <ChevronRight className="h-3.5 w-3.5" />
                      )}
                    </button>
                  </div>
                </div>

                {state.pickerOpen && state.selected && (
                  <div className="pl-7 pt-1">
                    <HardcoverPicker
                      initialQuery={cleanFileNameForSearch(file.name)}
                      selected={state.hardcover}
                      onSelect={(sel) =>
                        updateRow(file.path, {
                          hardcover: sel,
                          pickerOpen: sel === null,
                        })
                      }
                      compact
                    />
                  </div>
                )}
              </div>
            )
          })}
        </div>
      </div>
    </Modal>
  )
}
