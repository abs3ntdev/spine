import { lazy, Suspense, useEffect, useState } from 'react'
import { BrowserRouter, Navigate, Route, Routes } from 'react-router'
import { QueryClientProvider, useQuery } from '@tanstack/react-query'
import { Loader2 } from 'lucide-react'
import { AppShell } from './components/AppShell'
import { api } from './lib/api'
import { ThemeProvider } from './lib/theme'
import {
  authClient,
  createAccountClient,
  refreshSession,
  sessionKey,
  sessionSignal,
  unauthorized,
} from './lib/session'
import type { User } from './lib/types'
import { AuthPage } from './pages/AuthPage'
import { LibraryPage } from './pages/LibraryPage'

const AcquirePage = lazy(() => import('./pages/AcquirePage').then((m) => ({ default: m.AcquirePage })))
const BookDetailPage = lazy(() =>
  import('./pages/BookDetailPage').then((m) => ({ default: m.BookDetailPage })),
)
const ReadingLogPage = lazy(() =>
  import('./pages/ReadingLogPage').then((m) => ({ default: m.ReadingLogPage })),
)
const SeriesPage = lazy(() => import('./pages/SeriesPage').then((m) => ({ default: m.SeriesPage })))
const SettingsPage = lazy(() =>
  import('./pages/SettingsPage').then((m) => ({ default: m.SettingsPage })),
)

function AuthGate() {
  const statusQuery = useQuery({
    queryKey: sessionKey,
    queryFn: async () => {
      try {
        return await api.authStatus()
      } catch (error) {
        // Replace the cached account on 401 so a later failed refetch can't restore it.
        if (error instanceof Error && unauthorized(error)) return { user: null, needs_setup: false }
        throw error
      }
    },
    retry: false,
    refetchOnWindowFocus: 'always',
  })

  useEffect(() => {
    const onStorage = (event: StorageEvent) => {
      if (event.key === sessionSignal) refreshSession()
    }
    // React Query watches visibility; also cover switching browser windows.
    window.addEventListener('focus', refreshSession)
    window.addEventListener('storage', onStorage)
    return () => {
      window.removeEventListener('focus', refreshSession)
      window.removeEventListener('storage', onStorage)
    }
  }, [])

  if (statusQuery.isLoading) {
    return (
      <div className="min-h-screen bg-canvas text-fg flex flex-col items-center justify-center gap-3">
        <span className="font-display text-3xl tracking-[-0.02em] text-fg">Spine</span>
        <div className="flex items-center gap-2 text-xs text-fg-muted">
          <Loader2 className="h-3.5 w-3.5 animate-spin" />
          Opening library...
        </div>
      </div>
    )
  }

  if (statusQuery.isLoadingError) {
    return (
      <div className="min-h-screen bg-canvas text-fg flex items-center justify-center px-6">
        <div className="max-w-md w-full rounded-xl border border-border bg-surface-raised p-6 space-y-3 text-center">
          <h1 className="font-display text-2xl text-fg">Unable to reach Spine</h1>
          <p className="text-sm text-fg-muted">{statusQuery.error.message}</p>
          <button
            type="button"
            onClick={() => void statusQuery.refetch()}
            className="rounded-lg bg-primary px-4 py-2 text-sm font-medium text-primary-fg hover:bg-primary-hover transition-colors cursor-pointer"
          >
            Retry
          </button>
        </div>
      </div>
    )
  }

  const data = statusQuery.data

  if (data?.needs_setup) {
    return (
      <Routes>
        <Route path="/setup" element={<AuthPage mode="setup" />} />
        <Route path="*" element={<Navigate to="/setup" replace />} />
      </Routes>
    )
  }

  if (!data?.user) {
    return (
      <Routes>
        <Route path="/login" element={<AuthPage mode="login" />} />
        <Route path="*" element={<Navigate to="/login" replace />} />
      </Routes>
    )
  }

  return <Account key={data.user.id} user={data.user} />
}

function Account({ user }: { user: User }) {
  const [client] = useState(() => createAccountClient(user.id))
  useEffect(() => () => client.clear(), [client])
  return (
    <QueryClientProvider client={client}>
      <AppShell user={user}>
        <Suspense fallback={<Loader2 aria-label="Loading" className="h-5 w-5 animate-spin text-fg-muted" />}>
          <Routes>
            <Route path="/" element={<LibraryPage user={user} />} />
            <Route path="/books/:id" element={<BookDetailPage />} />
            <Route path="/series" element={<SeriesPage user={user} />} />
            <Route path="/log" element={<ReadingLogPage />} />
            <Route path="/acquire" element={<AcquirePage />} />
            <Route path="/settings" element={<SettingsPage user={user} />} />
            <Route path="*" element={<Navigate to="/" replace />} />
          </Routes>
        </Suspense>
      </AppShell>
    </QueryClientProvider>
  )
}

export function App() {
  return (
    <ThemeProvider>
      <QueryClientProvider client={authClient}>
        <BrowserRouter>
          <AuthGate />
        </BrowserRouter>
      </QueryClientProvider>
    </ThemeProvider>
  )
}

export default App
