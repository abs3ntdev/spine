import { useState, type FormEvent } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useNavigate } from 'react-router'
import { BookOpen, Loader2, Moon, Sun } from 'lucide-react'
import { api } from '../lib/api'
import { useTheme } from '../lib/theme'

interface AuthPageProps {
  mode: 'login' | 'setup'
}

export function AuthPage({ mode }: AuthPageProps) {
  const navigate = useNavigate()
  const qc = useQueryClient()
  const { theme, toggleTheme } = useTheme()

  const [username, setUsername] = useState('')
  const [displayName, setDisplayName] = useState('')
  const [password, setPassword] = useState('')
  const [confirmPassword, setConfirmPassword] = useState('')
  const [validationError, setValidationError] = useState<string | null>(null)

  const mutation = useMutation({
    mutationFn: async () => {
      if (mode === 'setup') {
        return api.setup({
          username: username.trim(),
          display_name: displayName.trim() || username.trim(),
          password,
        })
      }
      return api.login({
        username: username.trim(),
        password,
      })
    },
    onSuccess: async () => {
      await qc.invalidateQueries({ queryKey: ['auth', 'status'] })
      navigate('/', { replace: true })
    },
  })

  const handleSubmit = (e: FormEvent) => {
    e.preventDefault()
    setValidationError(null)
    if (!username.trim() || !password) {
      setValidationError('Enter both a username and password.')
      return
    }
    if (mode === 'setup') {
      if (password.length < 8) {
        setValidationError('Use a password with at least 8 characters.')
        return
      }
      if (password !== confirmPassword) {
        setValidationError('Passwords do not match.')
        return
      }
    }
    mutation.mutate()
  }

  const errorMessage = validationError || (mutation.isError ? mutation.error.message : null)

  return (
    <div className="min-h-screen bg-paper text-ink flex flex-col">
      <div className="flex items-center justify-between px-6 py-5">
        <div className="flex items-baseline gap-2">
          <span className="font-serif text-2xl font-medium tracking-[-0.02em] text-ink">
            spine
          </span>
          <span className="h-1.5 w-1.5 rounded-full bg-cloth" />
        </div>
        <button
          type="button"
          onClick={toggleTheme}
          className="inline-flex items-center gap-1.5 rounded-md border border-rule bg-card px-3 py-1.5 text-xs font-medium text-ink-muted hover:text-ink transition-colors cursor-pointer"
        >
          {theme === 'dark' ? (
            <>
              <Sun className="h-3.5 w-3.5 text-gilt" />
              Warm Paper
            </>
          ) : (
            <>
              <Moon className="h-3.5 w-3.5 text-gilt" />
              E-Ink Dark
            </>
          )}
        </button>
      </div>

      <div className="flex-1 flex items-center justify-center px-5 pb-16">
        <div className="w-full max-w-md">
          <div className="rounded-lg border border-rule bg-card p-7 sm:p-9 shadow-[0_8px_30px_-14px_rgba(28,25,23,0.12)]">
            <div className="mb-6 space-y-2">
              <div className="inline-flex h-10 w-10 items-center justify-center rounded-md bg-cloth-soft text-cloth">
                <BookOpen className="h-5 w-5" />
              </div>
              <h1 className="font-serif text-2xl sm:text-[28px] font-medium tracking-[-0.015em] text-ink">
                {mode === 'setup' ? 'Create your library' : 'Sign in to Spine'}
              </h1>
              <p className="text-sm text-ink-muted leading-relaxed">
                {mode === 'setup'
                  ? 'Set up the administrator account for your personal ebook catalog and sync hub.'
                  : 'Access your reading shelves, Hardcover editions, and device sync settings.'}
              </p>
            </div>

            {errorMessage && (
              <div className="mb-5 rounded-md border border-wax/30 bg-wax-soft px-3.5 py-2.5 text-sm text-wax">
                {errorMessage}
              </div>
            )}

            <form onSubmit={handleSubmit} className="space-y-4">
              <div>
                <label className="block text-xs font-medium text-ink-muted mb-1.5" htmlFor="auth-user">
                  Username
                </label>
                <input
                  id="auth-user"
                  type="text"
                  autoComplete="username"
                  autoFocus
                  required
                  value={username}
                  onChange={(e) => setUsername(e.target.value)}
                  placeholder="reader"
                  className="w-full rounded-md border border-rule bg-paper px-3.5 py-2.5 text-sm text-ink placeholder:text-ink-faint focus:border-cloth focus:outline-none"
                />
              </div>

              {mode === 'setup' && (
                <div>
                  <label
                    className="block text-xs font-medium text-ink-muted mb-1.5"
                    htmlFor="auth-display"
                  >
                    Display name
                  </label>
                  <input
                    id="auth-display"
                    type="text"
                    value={displayName}
                    onChange={(e) => setDisplayName(e.target.value)}
                    placeholder="Alex"
                    className="w-full rounded-md border border-rule bg-paper px-3.5 py-2.5 text-sm text-ink placeholder:text-ink-faint focus:border-cloth focus:outline-none"
                  />
                </div>
              )}

              <div>
                <label className="block text-xs font-medium text-ink-muted mb-1.5" htmlFor="auth-pass">
                  Password
                </label>
                <input
                  id="auth-pass"
                  type="password"
                  autoComplete={mode === 'setup' ? 'new-password' : 'current-password'}
                  required
                  value={password}
                  onChange={(e) => setPassword(e.target.value)}
                  placeholder="••••••••"
                  className="w-full rounded-md border border-rule bg-paper px-3.5 py-2.5 text-sm text-ink placeholder:text-ink-faint focus:border-cloth focus:outline-none"
                />
              </div>

              {mode === 'setup' && (
                <div>
                  <label
                    className="block text-xs font-medium text-ink-muted mb-1.5"
                    htmlFor="auth-confirm"
                  >
                    Confirm password
                  </label>
                  <input
                    id="auth-confirm"
                    type="password"
                    autoComplete="new-password"
                    required
                    value={confirmPassword}
                    onChange={(e) => setConfirmPassword(e.target.value)}
                    placeholder="••••••••"
                    className="w-full rounded-md border border-rule bg-paper px-3.5 py-2.5 text-sm text-ink placeholder:text-ink-faint focus:border-cloth focus:outline-none"
                  />
                </div>
              )}

              <button
                type="submit"
                disabled={mutation.isPending}
                className="mt-2 flex w-full items-center justify-center gap-2 rounded-md bg-cloth px-4 py-2.5 text-sm font-medium text-white hover:bg-cloth-hover disabled:opacity-60 transition-colors cursor-pointer"
              >
                {mutation.isPending && <Loader2 className="h-4 w-4 animate-spin" />}
                {mode === 'setup' ? 'Create administrator account' : 'Sign in'}
              </button>
            </form>
          </div>
        </div>
      </div>
    </div>
  )
}
