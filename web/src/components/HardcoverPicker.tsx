import { useState, type FormEvent } from 'react'
import { useQuery } from '@tanstack/react-query'
import { ArrowLeft, BookCheck, Check, Loader2, Search } from 'lucide-react'
import { api } from '../lib/api'
import { formatSeriesIndex } from '../lib/format'
import { memberships } from '../lib/series'
import type { HardcoverBook, HardcoverEdition } from '../lib/types'
import { BookCover } from './BookCover'

export interface HardcoverSelection {
  book: HardcoverBook
  edition?: HardcoverEdition
}

interface HardcoverPickerProps {
  initialQuery?: string
  selected?: HardcoverSelection | null
  onSelect: (selection: HardcoverSelection | null) => void
  compact?: boolean
}

export function HardcoverPicker({
  initialQuery = '',
  selected,
  onSelect,
  compact = false,
}: HardcoverPickerProps) {
  const [input, setInput] = useState(initialQuery)
  const [submittedQuery, setSubmittedQuery] = useState(initialQuery.trim())
  const [inspectingBookId, setInspectingBookId] = useState<number | null>(null)

  const searchQuery = useQuery({
    queryKey: ['hardcover', 'search', submittedQuery],
    queryFn: () => api.searchHardcover(submittedQuery),
    enabled: submittedQuery.length > 0,
  })

  const detailQuery = useQuery({
    queryKey: ['hardcover', 'book', inspectingBookId],
    queryFn: () => api.getHardcoverBook(inspectingBookId!),
    enabled: inspectingBookId !== null,
  })

  const handleSearch = (e: FormEvent) => {
    e.preventDefault()
    const trimmed = input.trim()
    if (!trimmed) return
    setInspectingBookId(null)
    setSubmittedQuery(trimmed)
  }

  const pickBookWithoutEdition = (book: HardcoverBook) => {
    onSelect({ book })
  }

  const pickEdition = (book: HardcoverBook, edition: HardcoverEdition) => {
    onSelect({ book, edition })
    setInspectingBookId(null)
  }

  return (
    <div className="space-y-3">
      {selected && (
        <div className="flex items-center justify-between gap-3 rounded-lg border border-border-strong bg-surface-sunken px-3.5 py-2.5">
          <div className="flex items-center gap-3 min-w-0">
            <BookCover
              src={selected.edition?.cover_url || selected.book.cover_url}
              title={selected.edition?.title || selected.book.title}
              size="xs"
            />
            <div className="min-w-0">
              <p className="text-sm font-medium text-fg truncate">{selected.book.title}</p>
              <p className="text-xs text-fg-muted truncate">
                {(selected.book.authors ?? []).map((a) => a.name).join(', ') || 'Unknown author'}
                {selected.edition && (
                  <span className="ml-1.5 font-mono text-[11px] text-fg">
                    · Edition #{selected.edition.id}
                    {selected.edition.format ? ` (${selected.edition.format})` : ''}
                  </span>
                )}
              </p>
            </div>
          </div>
          <button
            type="button"
            onClick={() => onSelect(null)}
            className="text-xs font-medium text-fg-muted hover:text-danger-fg transition-colors shrink-0 cursor-pointer"
          >
            Clear
          </button>
        </div>
      )}

      <form onSubmit={handleSearch} className="flex gap-2">
        <div className="relative flex-1">
          <Search className="pointer-events-none absolute left-3 top-1/2 h-4 w-4 -translate-y-1/2 text-fg-subtle" />
          <input
            type="text"
            value={input}
            onChange={(e) => setInput(e.target.value)}
            placeholder="Search Hardcover by title, author, or ISBN..."
            className="w-full rounded-lg border border-border bg-surface py-2 pl-9 pr-3 text-sm text-fg placeholder:text-fg-subtle focus:border-border-strong focus:outline-none"
          />
        </div>
        <button
          type="submit"
          disabled={!input.trim() || searchQuery.isFetching}
          className="inline-flex items-center gap-1.5 rounded-lg bg-primary px-3.5 py-2 text-sm font-medium text-primary-fg hover:bg-primary-hover disabled:opacity-50 transition-colors cursor-pointer"
        >
          {searchQuery.isFetching ? <Loader2 className="h-4 w-4 animate-spin" /> : 'Search'}
        </button>
      </form>

      {inspectingBookId !== null ? (
        <div className="rounded-lg border border-border bg-surface p-3.5 space-y-3">
          <div className="flex items-center justify-between gap-2">
            <button
              type="button"
              onClick={() => setInspectingBookId(null)}
              className="inline-flex items-center gap-1.5 text-xs font-medium text-fg-muted hover:text-fg cursor-pointer"
            >
              <ArrowLeft className="h-3.5 w-3.5" />
              Back to search results
            </button>
            {detailQuery.data && (
              <button
                type="button"
                onClick={() => {
                  pickBookWithoutEdition(detailQuery.data)
                  setInspectingBookId(null)
                }}
                className="text-xs font-medium text-fg hover:underline cursor-pointer"
              >
                Use default edition
              </button>
            )}
          </div>

          {detailQuery.isLoading ? (
            <div className="flex items-center justify-center py-8 text-sm text-fg-muted gap-2">
              <Loader2 className="h-4 w-4 animate-spin" />
              Loading editions...
            </div>
          ) : detailQuery.isError ? (
            <p className="py-4 text-sm text-danger-fg">
              Failed to load editions: {detailQuery.error.message}
            </p>
          ) : detailQuery.data ? (
            <div className="space-y-3">
              <div className="flex items-start gap-3 border-b border-border pb-3">
                <BookCover
                  src={detailQuery.data.cover_url}
                  title={detailQuery.data.title}
                  size="sm"
                />
                <div className="min-w-0">
                  <h4 className="font-display text-base text-fg">{detailQuery.data.title}</h4>
                  <p className="text-xs text-fg-muted">
                    {(detailQuery.data.authors ?? []).map((a) => a.name).join(', ')}
                  </p>
                  {memberships(detailQuery.data).map(({ name, position }) => (
                    <p key={name} className="mt-1 text-xs text-fg-muted wrap-anywhere">
                      {name} {formatSeriesIndex(position)}
                    </p>
                  ))}
                </div>
              </div>

              <div>
                <p className="mb-2 text-xs font-medium text-fg-muted">
                  Choose an edition ({(detailQuery.data.editions ?? []).length})
                </p>
                {(detailQuery.data.editions ?? []).length === 0 ? (
                  <p className="text-xs text-fg-muted py-2">
                    No individual editions returned. Use the default book metadata above.
                  </p>
                ) : (
                  <div className={`grid gap-2 overflow-y-auto ${compact ? 'max-h-56' : 'max-h-72'}`}>
                    {(detailQuery.data.editions ?? []).map((ed) => {
                      const isChosen =
                        selected?.book.id === detailQuery.data.id &&
                        selected?.edition?.id === ed.id
                      return (
                        <button
                          key={ed.id}
                          type="button"
                          onClick={() => pickEdition(detailQuery.data, ed)}
                          className={`flex items-center gap-3 rounded-lg border p-2.5 text-left transition-colors cursor-pointer ${
                            isChosen
                              ? 'border-border-strong bg-fill-selected'
                              : 'border-border bg-surface-raised hover:border-border-strong hover:bg-fill-row-hover'
                          }`}
                        >
                          <BookCover
                            src={ed.cover_url || detailQuery.data.cover_url}
                            title={ed.title || detailQuery.data.title}
                            size="xs"
                          />
                          <div className="min-w-0 flex-1">
                            <p className="text-sm font-medium text-fg truncate">
                              {ed.title || detailQuery.data.title}
                            </p>
                            <div className="mt-0.5 flex flex-wrap items-center gap-x-2.5 gap-y-0.5 text-xs text-fg-muted">
                              {ed.format && (
                                <span className="rounded bg-fill-muted px-1.5 py-0.5 text-[11px] font-medium text-fg">
                                  {ed.format}
                                </span>
                              )}
                              {ed.pages && (
                                <span className="font-mono tabular-nums">{ed.pages}p</span>
                              )}
                              {ed.release_year && (
                                <span className="font-mono tabular-nums">{ed.release_year}</span>
                              )}
                              {ed.publisher && <span className="truncate">{ed.publisher}</span>}
                              {ed.isbn13 && (
                                <span className="font-mono text-[11px] text-fg-subtle">
                                  {ed.isbn13}
                                </span>
                              )}
                            </div>
                          </div>
                          {isChosen && <Check className="h-4 w-4 text-fg shrink-0" />}
                        </button>
                      )
                    })}
                  </div>
                )}
              </div>
            </div>
          ) : null}
        </div>
      ) : submittedQuery ? (
        <div className="space-y-2">
          {searchQuery.isLoading ? (
            <div className="flex items-center justify-center py-6 text-sm text-fg-muted gap-2">
              <Loader2 className="h-4 w-4 animate-spin" />
              Searching Hardcover...
            </div>
          ) : searchQuery.isError ? (
            <p className="rounded-lg border border-danger-border bg-danger-soft px-3 py-2 text-sm text-danger-fg">
              {searchQuery.error.message}
            </p>
          ) : (searchQuery.data ?? []).length === 0 ? (
            <p className="py-4 text-center text-sm text-fg-muted">
              No Hardcover matches for “{submittedQuery}”.
            </p>
          ) : (
            <div
              className={`divide-y divide-border rounded-lg border border-border bg-surface overflow-y-auto ${
                compact ? 'max-h-56' : 'max-h-72'
              }`}
            >
              {(searchQuery.data ?? []).map((book) => (
                <div
                  key={book.id}
                  className="flex flex-col sm:flex-row sm:items-center justify-between gap-3 p-2.5 hover:bg-fill-row-hover transition-colors"
                >
                  <div className="flex items-center gap-3 min-w-0">
                    <BookCover src={book.cover_url} title={book.title} size="xs" />
                    <div className="min-w-0">
                      <div className="flex items-center gap-2">
                        <p className="font-display text-sm text-fg truncate">{book.title}</p>
                        {book.in_library && (
                          <span className="inline-flex items-center gap-1 rounded-full border border-success-border bg-success-soft px-2 py-0.5 text-[11px] font-medium text-success-fg shrink-0">
                            <BookCheck className="h-3 w-3" />
                            In library
                          </span>
                        )}
                      </div>
                      <p className="text-xs text-fg-muted truncate">
                        {(book.authors ?? []).map((a) => a.name).join(', ') || 'Unknown author'}
                        {book.published_year ? ` (${book.published_year})` : ''}
                        {memberships(book).map(({ name, position }) => (
                          <span key={name}> · {name} {formatSeriesIndex(position)}</span>
                        ))}
                      </p>
                    </div>
                  </div>
                  <div className="flex items-center gap-1.5 shrink-0">
                    <button
                      type="button"
                      onClick={() => setInspectingBookId(book.id)}
                      className="rounded-lg border border-border bg-surface-raised px-2.5 py-1 text-xs font-medium text-fg hover:bg-fill-hover transition-colors cursor-pointer"
                    >
                      Editions
                    </button>
                    <button
                      type="button"
                      onClick={() => pickBookWithoutEdition(book)}
                      className="rounded-lg bg-primary px-2.5 py-1 text-xs font-medium text-primary-fg hover:bg-primary-hover transition-colors cursor-pointer"
                    >
                      Select
                    </button>
                  </div>
                </div>
              ))}
            </div>
          )}
        </div>
      ) : null}
    </div>
  )
}
