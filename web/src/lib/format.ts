import type { Book, BookFile, ProgressStatus, Variant } from './types'

export const STATUS_OPTIONS: { value: ProgressStatus; label: string }[] = [
  { value: 'unread', label: 'Unread' },
  { value: 'reading', label: 'Reading' },
  { value: 'on_hold', label: 'On hold' },
  { value: 'finished', label: 'Finished' },
]

export function coverUrl(bookId: string, rev?: number, updatedAt?: string): string {
  const base = `/api/v1/books/${encodeURIComponent(bookId)}/cover`
  const params = new URLSearchParams()
  if (rev !== undefined) params.set('rev', String(rev))
  if (updatedAt) params.set('v', updatedAt)
  const qs = params.toString()
  return qs ? `${base}?${qs}` : base
}

export function downloadBookUrl(bookId: string, variant: Variant = 'standard'): string {
  return `/api/v1/books/${encodeURIComponent(bookId)}/download?variant=${variant}`
}

export function formatBytes(bytes: number | undefined | null): string {
  if (!bytes || bytes <= 0) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB']
  const i = Math.min(Math.floor(Math.log(bytes) / Math.log(1024)), units.length - 1)
  const val = bytes / 1024 ** i
  return `${val >= 10 || i === 0 ? val.toFixed(0) : val.toFixed(1)} ${units[i]}`
}

export function formatPercent(pct: number | undefined | null): string {
  if (pct === undefined || pct === null || Number.isNaN(pct)) return '0%'
  const normalized = pct <= 1 && pct > 0 ? pct * 100 : pct
  const clamped = Math.max(0, Math.min(100, normalized))
  if (clamped === 0 || clamped === 100) return `${Math.round(clamped)}%`
  return `${clamped.toFixed(1)}%`
}

export function normalizePercent(pct: number | undefined | null): number {
  if (pct === undefined || pct === null || Number.isNaN(pct)) return 0
  const val = pct <= 1 && pct > 0 ? pct * 100 : pct
  return Math.max(0, Math.min(100, val))
}

export function formatSeriesIndex(idx: number | null | undefined): string {
  if (idx === null || idx === undefined) return ''
  return `#${idx}`
}

export function formatAuthors(book: Pick<Book, 'authors' | 'authors_text'>): string {
  if (book.authors_text && book.authors_text.trim()) return book.authors_text
  if (book.authors && book.authors.length > 0) {
    return book.authors.map((a) => a.name).join(', ')
  }
  return 'Unknown author'
}

export function formatRelativeTime(iso: string | null | undefined): string {
  if (!iso) return ''
  const date = new Date(iso)
  if (Number.isNaN(date.getTime())) return ''
  const diffSec = Math.round((Date.now() - date.getTime()) / 1000)
  if (diffSec < 60) return 'just now'
  const diffMin = Math.round(diffSec / 60)
  if (diffMin < 60) return `${diffMin}m ago`
  const diffHr = Math.round(diffMin / 60)
  if (diffHr < 24) return `${diffHr}h ago`
  const diffDay = Math.round(diffHr / 24)
  if (diffDay < 30) return `${diffDay}d ago`
  return date.toLocaleDateString(undefined, {
    month: 'short',
    day: 'numeric',
    year: date.getFullYear() !== new Date().getFullYear() ? 'numeric' : undefined,
  })
}

export function formatDateTime(iso: string | null | undefined): string {
  if (!iso) return '—'
  const date = new Date(iso)
  if (Number.isNaN(date.getTime())) return '—'
  return date.toLocaleString(undefined, {
    month: 'short',
    day: 'numeric',
    hour: '2-digit',
    minute: '2-digit',
  })
}

export function formatShortDate(iso: string | null | undefined): string {
  if (!iso) return '—'
  const date = new Date(iso)
  if (Number.isNaN(date.getTime())) return '—'
  return date.toLocaleDateString(undefined, {
    month: 'short',
    day: 'numeric',
    year: 'numeric',
  })
}

export function formatDuration(seconds: number | undefined | null): string {
  if (!seconds || seconds <= 0 || Number.isNaN(seconds)) return '0m'
  if (seconds < 60) return '< 1m'
  const totalMinutes = Math.round(seconds / 60)
  const hours = Math.floor(totalMinutes / 60)
  const minutes = totalMinutes % 60
  if (hours === 0) return `${minutes}m`
  if (minutes === 0) return `${hours}h`
  return `${hours}h ${minutes}m`
}

export function findVariantFile(files: BookFile[] | null | undefined, variant: Variant): BookFile | undefined {
  return (files ?? []).find((f) => f.variant === variant)
}
