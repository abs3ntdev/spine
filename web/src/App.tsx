import { BrowserRouter, Navigate, Route, Routes } from 'react-router'
import { QueryClient, QueryClientProvider, useQuery } from '@tanstack/react-query'
import { Loader2 } from 'lucide-react'
import { AppShell } from './components/AppShell'
import { api } from './lib/api'
import { ThemeProvider } from './lib/theme'
import { AcquirePage } from './pages/AcquirePage'
import { AuthPage } from './pages/AuthPage'
import { BookDetailPage } from './pages/BookDetailPage'
import { LibraryPage } from './pages/LibraryPage'
import { ReadingLogPage } from './pages/ReadingLogPage'
import { SeriesPage } from './pages/SeriesPage'
import { SettingsPage } from './pages/SettingsPage'

const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      retry: 1,
      staleTime: 20_000,
      refetchOnWindowFocus: false,
    },
  },
})

function AuthGate() {
  const statusQuery = useQuery({
    queryKey: ['auth', 'status'],
    queryFn: api.authStatus,
    retry: false,
    staleTime: 60_000,
  })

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

  if (statusQuery.isError) {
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

  const user = data.user

  return (
    <AppShell user={user}>
      <Routes>
        <Route path="/" element={<LibraryPage user={user} />} />
        <Route path="/books/:id" element={<BookDetailPage />} />
        <Route path="/series" element={<SeriesPage />} />
        <Route path="/log" element={<ReadingLogPage />} />
        <Route path="/acquire" element={<AcquirePage />} />
        <Route path="/settings" element={<SettingsPage user={user} />} />
        <Route path="/login" element={<Navigate to="/" replace />} />
        <Route path="/setup" element={<Navigate to="/" replace />} />
        <Route path="*" element={<Navigate to="/" replace />} />
      </Routes>
    </AppShell>
  )
}

export function App() {
  return (
    <ThemeProvider>
      <QueryClientProvider client={queryClient}>
        <BrowserRouter>
          <AuthGate />
        </BrowserRouter>
      </QueryClientProvider>
    </ThemeProvider>
  )
}

export default App
