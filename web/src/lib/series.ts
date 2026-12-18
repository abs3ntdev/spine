import type { Book, HardcoverBook, SeriesMembership } from './types'

export function memberships(book: Book | HardcoverBook): SeriesMembership[] {
  if (book.series != null) return book.series
  return book.series_name
    ? [{ name: book.series_name, position: book.series_index ?? null, primary: true }]
    : []
}

export function displaySeries(book: Book, filter: string) {
  const series = memberships(book)
  if (filter) return series.find((s) => s.name === filter.trim())
  return series.find((s) => s.primary) ?? series[0]
}

export function seriesUrl(name: string) {
  return `/?series=${encodeURIComponent(name)}&sort=series`
}
