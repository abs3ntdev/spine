import type { QueryClient } from '@tanstack/react-query'

// Lists include reading progress and shelf membership. Detail and sync keys
// also own nested history queries, so invalidate by prefix, not exact match.
export function invalidateBooks(client: QueryClient, id?: string) {
  void client.invalidateQueries({ queryKey: id ? ['book', id] : ['book'] })
  void client.invalidateQueries({ queryKey: ['sync', 'events'] })
  void client.invalidateQueries({ queryKey: ['books'] })
  void client.invalidateQueries({ queryKey: ['series'] })
  void client.invalidateQueries({ queryKey: ['reading-log'] })
}

export function forgetBooks(client: QueryClient, ids: string[]) {
  for (const id of ids) {
    client.removeQueries({ queryKey: ['book', id] })
    client.removeQueries({ queryKey: ['sync', 'events', 'book', id] })
  }
}
