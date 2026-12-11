import { useState, type FormEvent } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useNavigate } from 'react-router'
import { Loader2, Moon, Sun } from 'lucide-react'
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
    <div className="min-h-screen bg-canvas text-fg flex flex-col">
      <div className="flex items-center justify-between px-6 py-5">
        <span className="font-display text-xl tracking-[-0.02em] text-fg">Spine</span>
        <button
          type="button"
          onClick={toggleTheme}
          aria-label="Toggle theme"
          className="inline-flex items-center gap-1.5 rounded-lg border border-border bg-surface-raised px-3 py-1.5 text-xs font-medium text-fg-muted hover:bg-fill-hover hover:text-fg transition-colors cursor-pointer"
        >
          {theme === 'dark' ? (
            <>
              <Sun className="h-3.5 w-3.5" />
              Light
            </>
          ) : (
            <>
              <Moon className="h-3.5 w-3.5" />
              Dark
            </>
          )}
        </button>
      </div>

      <div className="flex-1 flex items-center justify-center px-5 pb-16">
        <div className="w-full max-w-sm">
          <div className="rounded-xl border border-border bg-surface-raised p-7 sm:p-8 space-y-6">
            <div className="space-y-1.5">
              <h1 className="font-display text-2xl sm:text-[26px] tracking-[-0.02em] text-fg">
                {mode === 'setup' ? 'Create your library' : 'Sign in to Spine'}
              </h1>
              <p className="text-sm text-fg-muted leading-relaxed">
                {mode === 'setup'
                  ? 'Set up the administrator account for your personal ebook catalog and sync hub.'
                  : 'Access your reading shelves, Hardcover editions, and device sync settings.'}
              </p>
            </div>

            {errorMessage && (
              <div className="rounded-lg border border-danger-border bg-danger-soft px-3.5 py-2.5 text-sm text-danger-fg">
                {errorMessage}
              </div>
            )}

            <form onSubmit={handleSubmit} className="space-y-4">
              <div>
                <label
                  className="block text-xs font-medium text-fg-muted mb-1.5"
                  htmlFor="auth-user"
                >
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
                  className="w-full rounded-lg border border-border bg-surface px-3.5 py-2 text-sm text-fg placeholder:text-fg-subtle focus:border-border-strong focus:outline-none"
                />
              </div>

              {mode === 'setup' && (
                <div>
                  <label
                    className="block text-xs font-medium text-fg-muted mb-1.5"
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
                    className="w-full rounded-lg border border-border bg-surface px-3.5 py-2 text-sm text-fg placeholder:text-fg-subtle focus:border-border-strong focus:outline-none"
                  />
                </div>
              )}

              <div>
                <label
                  className="block text-xs font-medium text-fg-muted mb-1.5"
                  htmlFor="auth-pass"
                >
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
                  className="w-full rounded-lg border border-border bg-surface px-3.5 py-2 text-sm text-fg placeholder:text-fg-subtle focus:border-border-strong focus:outline-none"
                />
              </div>

              {mode === 'setup' && (
                <div>
                  <label
                    className="block text-xs font-medium text-fg-muted mb-1.5"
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
                    className="w-full rounded-lg border border-border bg-surface px-3.5 py-2 text-sm text-fg placeholder:text-fg-subtle focus:border-border-strong focus:outline-none"
                  />
                </div>
              )}

              <button
                type="submit"
                disabled={mutation.isPending}
                className="mt-2 flex w-full items-center justify-center gap-2 rounded-lg bg-primary px-4 py-2.5 text-sm font-medium text-primary-fg hover:bg-primary-hover disabled:opacity-60 transition-colors cursor-pointer"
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
