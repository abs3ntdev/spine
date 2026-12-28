import { useEffect, useMemo, useRef, useState } from 'react'
import { useNavigate } from 'react-router'
import { useQuery } from '@tanstack/react-query'
import {
  BookOpen,
  BookOpenCheck,
  CornerDownLeft,
  Download,
  Layers,
  Loader2,
  Moon,
  Search,
  Settings,
  Sun,
  Upload,
  X,
} from 'lucide-react'
import { api } from '../lib/api'
import { coverUrl, formatAuthors } from '../lib/format'
import { useTheme } from '../lib/theme'
import type { BookDetail } from '../lib/types'
import { BookCover } from './BookCover'
import { Overlay } from './Modal'

interface CommandPaletteProps {
  open: boolean
  onClose: () => void
  onOpenUpload: () => void
}

type PaletteItem =
  | {
      kind: 'book'
      id: string
      label: string
      sublabel: string
      detail: BookDetail
      onSelect: () => void
    }
  | {
      kind: 'nav' | 'action'
      id: string
      label: string
      sublabel?: string
      icon: typeof BookOpen
      onSelect: () => void
    }

export function CommandPalette({ open, onClose, onOpenUpload }: CommandPaletteProps) {
  const navigate = useNavigate()
  const { theme, toggleTheme } = useTheme()
  const inputRef = useRef<HTMLInputElement>(null)
  const listRef = useRef<HTMLDivElement>(null)

  const [query, setQuery] = useState('')
  const [debouncedQuery, setDebouncedQuery] = useState('')
  const [activeIndex, setActiveIndex] = useState(0)

  useEffect(() => {
    if (!open) {
      setQuery('')
      setDebouncedQuery('')
      setActiveIndex(0)
      return
    }
    const focusTimer = window.setTimeout(() => inputRef.current?.focus(), 10)
    return () => {
      window.clearTimeout(focusTimer)
    }
  }, [open])

  useEffect(() => {
    const timer = window.setTimeout(() => {
      setDebouncedQuery(query.trim())
    }, 140)
    return () => window.clearTimeout(timer)
  }, [query])

  const booksQuery = useQuery({
    queryKey: ['books', 'command-palette', debouncedQuery],
    queryFn: () =>
      api.listBooks({
        q: debouncedQuery || undefined,
        limit: 8,
        sort: debouncedQuery ? undefined : 'progress',
      }),
    enabled: open,
    staleTime: 10_000,
  })

  const navItems: PaletteItem[] = useMemo(() => {
    const go = (to: string) => () => {
      onClose()
      navigate(to)
    }
    return [
      { kind: 'nav', id: 'nav-library', label: 'Library', sublabel: 'Browse catalog', icon: BookOpen, onSelect: go('/') },
      { kind: 'nav', id: 'nav-series', label: 'Series', sublabel: 'Grouped volumes', icon: Layers, onSelect: go('/series') },
      { kind: 'nav', id: 'nav-acquire', label: 'Acquire', sublabel: 'Search & downloads', icon: Download, onSelect: go('/acquire') },
      { kind: 'nav', id: 'nav-log', label: 'Reading log', sublabel: 'Finished books & time', icon: BookOpenCheck, onSelect: go('/log') },
      { kind: 'nav', id: 'nav-settings', label: 'Settings', sublabel: 'Devices, sync & account', icon: Settings, onSelect: go('/settings') },
    ]
  }, [navigate, onClose])

  const actionItems: PaletteItem[] = useMemo(
    () => [
      {
        kind: 'action',
        id: 'act-upload',
        label: 'Upload EPUB',
        sublabel: 'Add a book to your library',
        icon: Upload,
        onSelect: () => {
          onClose()
          onOpenUpload()
        },
      },
      {
        kind: 'action',
        id: 'act-theme',
        label: theme === 'dark' ? 'Switch to light mode' : 'Switch to dark mode',
        sublabel: 'Change theme',
        icon: theme === 'dark' ? Sun : Moon,
        onSelect: () => {
          toggleTheme()
          onClose()
        },
      },
    ],
    [onClose, onOpenUpload, theme, toggleTheme],
  )

  const qLower = query.trim().toLowerCase()

  const filteredNav = useMemo(
    () =>
      qLower
        ? navItems.filter(
            (item) =>
              item.label.toLowerCase().includes(qLower) ||
              (item.sublabel?.toLowerCase().includes(qLower) ?? false),
          )
        : navItems,
    [navItems, qLower],
  )

  const filteredActions = useMemo(
    () =>
      qLower
        ? actionItems.filter(
            (item) =>
              item.label.toLowerCase().includes(qLower) ||
              (item.sublabel?.toLowerCase().includes(qLower) ?? false),
          )
        : actionItems,
    [actionItems, qLower],
  )

  const bookItems: PaletteItem[] = useMemo(
    () =>
      (booksQuery.data?.books ?? []).map((detail) => ({
        kind: 'book',
        id: `book-${detail.book.id}`,
        label: detail.book.title,
        sublabel: formatAuthors(detail.book),
        detail,
        onSelect: () => {
          onClose()
          navigate(`/books/${detail.book.id}`)
        },
      })),
    [booksQuery.data?.books, navigate, onClose],
  )

  const allItems = useMemo(
    () => [...bookItems, ...filteredNav, ...filteredActions],
    [bookItems, filteredNav, filteredActions],
  )

  useEffect(() => {
    setActiveIndex(0)
  }, [debouncedQuery, open])

  useEffect(() => {
    if (activeIndex >= allItems.length && allItems.length > 0) {
      setActiveIndex(allItems.length - 1)
    }
  }, [activeIndex, allItems.length])

  useEffect(() => {
    if (!open) return
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.isComposing) return
      if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
        e.preventDefault()
        inputRef.current?.focus()
        const step = e.key === 'ArrowDown' ? 1 : -1
        setActiveIndex((prev) =>
          allItems.length === 0 ? 0 : (prev + step + allItems.length) % allItems.length,
        )
      } else if (e.key === 'Enter' && e.target === inputRef.current) {
        const selected = allItems[activeIndex]
        if (selected) {
          e.preventDefault()
          selected.onSelect()
        }
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [open, onClose, allItems, activeIndex])

  useEffect(() => {
    const activeEl = listRef.current?.querySelector<HTMLElement>('[data-active="true"]')
    activeEl?.scrollIntoView({ block: 'nearest' })
  }, [activeIndex])

  if (!open) return null

  const bookOffset = 0
  const navOffset = bookItems.length
  const actionOffset = bookItems.length + filteredNav.length

  return (
    <Overlay
      onDismiss={onClose}
      className="items-start justify-center px-3 pt-[6dvh] sm:pt-[12dvh]"
      aria-label="Command palette"
    >
      <div className="relative z-10 flex max-h-[82dvh] w-full max-w-xl flex-col overflow-hidden rounded-xl border border-border bg-surface-raised shadow-2xl">
        {/* Search Input */}
        <div className="flex items-center gap-3 border-b border-border px-4 py-3">
          <Search className="size-5 shrink-0 text-primary" />
          <input
            ref={inputRef}
            type="text"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            aria-label="Search books, pages, or actions"
            placeholder="Search books, pages, or actions…"
            className="min-w-0 flex-1 rounded-md bg-transparent px-1 py-0.5 text-base text-fg placeholder:text-fg-subtle"
          />
          {booksQuery.isFetching && <Loader2 className="h-4 w-4 animate-spin text-fg-subtle" />}
          <button
            type="button"
            onClick={onClose}
            aria-label="Close search"
            className="rounded-md p-1.5 text-fg-muted hover:bg-fill-hover cursor-pointer"
          >
            <X className="size-4" />
          </button>
        </div>

        {/* Results */}
        <div ref={listRef} className="max-h-[55dvh] overflow-y-auto p-2 space-y-3">
          {bookItems.length > 0 && (
            <div className="space-y-0.5">
              <p className="px-2.5 py-1 text-xs font-semibold text-fg-muted">
                {debouncedQuery ? 'Books' : 'Recent books'}
              </p>
              {bookItems.map((item, idx) => {
                if (item.kind !== 'book') return null
                const globalIdx = bookOffset + idx
                const active = globalIdx === activeIndex
                const { book } = item.detail
                return (
                  <button
                    key={item.id}
                    type="button"
                    data-active={active}
                    onFocus={() => setActiveIndex(globalIdx)}
                    onMouseEnter={() => setActiveIndex(globalIdx)}
                    onClick={item.onSelect}
                    className={`flex w-full items-center gap-3 rounded-lg px-2.5 py-2 text-left transition-colors cursor-pointer ${
                      active ? 'bg-fill-selected text-primary' : 'text-fg hover:bg-fill-hover'
                    }`}
                  >
                    <BookCover
                      src={
                        book.cover_path
                          ? coverUrl(book.id, book.metadata_rev, book.updated_at)
                          : null
                      }
                      title={book.title}
                      size="xs"
                      className="w-7"
                    />
                    <div className="min-w-0 flex-1">
                      <p className="truncate text-sm font-semibold">{item.label}</p>
                      <p className="truncate text-xs text-fg-muted">{item.sublabel}</p>
                    </div>
                    {active && <CornerDownLeft className="h-3.5 w-3.5 shrink-0 text-fg-subtle" />}
                  </button>
                )
              })}
            </div>
          )}

          {filteredNav.length > 0 && (
            <div className="space-y-0.5">
              <p className="px-2.5 py-1 text-xs font-semibold text-fg-muted">Pages</p>
              {filteredNav.map((item, idx) => {
                if (item.kind === 'book') return null
                const Icon = item.icon
                const globalIdx = navOffset + idx
                const active = globalIdx === activeIndex
                return (
                  <button
                    key={item.id}
                    type="button"
                    data-active={active}
                    onFocus={() => setActiveIndex(globalIdx)}
                    onMouseEnter={() => setActiveIndex(globalIdx)}
                    onClick={item.onSelect}
                    className={`flex w-full items-center gap-3 rounded-lg px-2.5 py-2 text-left transition-colors cursor-pointer ${
                      active ? 'bg-fill-selected text-primary' : 'text-fg-muted hover:bg-fill-hover hover:text-fg'
                    }`}
                  >
                    <Icon className={`h-4 w-4 shrink-0 ${active ? 'text-primary' : 'text-fg-subtle'}`} />
                    <span className="text-sm font-semibold">{item.label}</span>
                    {item.sublabel && (
                      <span className="truncate text-xs text-fg-subtle">{item.sublabel}</span>
                    )}
                    {active && (
                      <CornerDownLeft className="ml-auto h-3.5 w-3.5 shrink-0 text-fg-subtle" />
                    )}
                  </button>
                )
              })}
            </div>
          )}

          {filteredActions.length > 0 && (
            <div className="space-y-0.5">
              <p className="px-2.5 py-1 text-xs font-semibold text-fg-muted">Actions</p>
              {filteredActions.map((item, idx) => {
                if (item.kind === 'book') return null
                const Icon = item.icon
                const globalIdx = actionOffset + idx
                const active = globalIdx === activeIndex
                return (
                  <button
                    key={item.id}
                    type="button"
                    data-active={active}
                    onFocus={() => setActiveIndex(globalIdx)}
                    onMouseEnter={() => setActiveIndex(globalIdx)}
                    onClick={item.onSelect}
                    className={`flex w-full items-center gap-3 rounded-lg px-2.5 py-2 text-left transition-colors cursor-pointer ${
                      active ? 'bg-fill-selected text-primary' : 'text-fg-muted hover:bg-fill-hover hover:text-fg'
                    }`}
                  >
                    <Icon className={`h-4 w-4 shrink-0 ${active ? 'text-primary' : 'text-fg-subtle'}`} />
                    <span className="text-sm font-semibold">{item.label}</span>
                    {item.sublabel && (
                      <span className="truncate text-xs text-fg-subtle">{item.sublabel}</span>
                    )}
                    {active && (
                      <CornerDownLeft className="ml-auto h-3.5 w-3.5 shrink-0 text-fg-subtle" />
                    )}
                  </button>
                )
              })}
            </div>
          )}

          {allItems.length === 0 && !booksQuery.isFetching && (
            <div className="py-10 text-center text-sm text-fg-muted">
              No results for “{query}”.
            </div>
          )}
        </div>

        {/* Footer Hints */}
        <div className="hidden sm:flex border-t border-border bg-surface-sunken px-4 py-2.5 text-xs text-fg-muted">
          <div className="flex items-center gap-3">
            <span className="inline-flex items-center gap-1.5">
              <kbd className="keycap">↑↓</kbd>
              Navigate
            </span>
            <span className="inline-flex items-center gap-1.5">
              <kbd className="keycap">↵</kbd>
              Open
            </span>
            <span className="inline-flex items-center gap-1.5">
              <kbd className="keycap">Esc</kbd>
              Close
            </span>
          </div>
        </div>
      </div>
    </Overlay>
  )
}
