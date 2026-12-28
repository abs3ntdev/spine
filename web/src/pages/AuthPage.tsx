import { useState, type FormEvent } from 'react'
import { useMutation } from '@tanstack/react-query'
import { setSession } from '../lib/session'
import { Loader2, Moon, Sun } from 'lucide-react'
import { api } from '../lib/api'
import { useTheme } from '../lib/theme'
import { SpineMark } from '../components/SpineMark'

interface AuthPageProps {
  mode: 'login' | 'setup'
}

export function AuthPage({ mode }: AuthPageProps) {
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
    gcTime: 0,
    onSuccess: ({ user }) => setSession(user),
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
    <div className="min-h-dvh bg-canvas text-fg flex flex-col">
      <div className="flex justify-end p-4 sm:p-6">
        <button
          type="button"
          onClick={toggleTheme}
          aria-label="Toggle theme"
          className="inline-flex items-center gap-2 rounded-lg px-3 py-2 text-sm text-fg-muted hover:bg-fill-hover hover:text-fg transition-colors cursor-pointer"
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

      <main className="flex flex-1 items-center justify-center px-6 py-6 sm:pb-24">
        <div className="w-full max-w-[22rem]">
          <div className="flex items-center gap-2.5 border-b border-border pb-5">
            <SpineMark className="size-8 text-primary" />
            <span className="font-display text-2xl tracking-tight">Spine</span>
          </div>
          <div className="pt-7 space-y-6">
            <div className="space-y-2">
              <h1 className="font-display text-[1.75rem] leading-tight tracking-tight">
                {mode === 'setup' ? 'Create your library' : 'Sign in to your library'}
              </h1>
              {mode === 'setup' && (
                <p className="text-sm text-fg-muted">Your first account will be the administrator.</p>
              )}
            </div>

            {errorMessage && (
              <div role="alert" className="rounded-lg border border-danger-border bg-danger-soft px-3.5 py-2.5 text-sm text-danger-fg">
                {errorMessage}
              </div>
            )}

            <form onSubmit={handleSubmit} className="space-y-4">
              <div>
                <label
                  className="block text-sm font-semibold mb-1.5"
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
                  className="w-full rounded-lg border border-border-strong bg-surface px-3 py-2 text-base focus:border-primary"
                />
              </div>

              {mode === 'setup' && (
                <div>
                  <label
                    className="block text-sm font-semibold mb-1.5"
                    htmlFor="auth-display"
                  >
                    Display name <span className="font-normal text-fg-muted">(optional)</span>
                  </label>
                  <input
                    id="auth-display"
                    type="text"
                    value={displayName}
                    onChange={(e) => setDisplayName(e.target.value)}
                    autoComplete="name"
                    className="w-full rounded-lg border border-border-strong bg-surface px-3 py-2 text-base focus:border-primary"
                  />
                </div>
              )}

              <div>
                <label
                  className="block text-sm font-semibold mb-1.5"
                  htmlFor="auth-pass"
                >
                  Password {mode === 'setup' && <span className="font-normal text-fg-muted">(at least 8 characters)</span>}
                </label>
                <input
                  id="auth-pass"
                  type="password"
                  autoComplete={mode === 'setup' ? 'new-password' : 'current-password'}
                  required
                  value={password}
                  onChange={(e) => setPassword(e.target.value)}
                  className="w-full rounded-lg border border-border-strong bg-surface px-3 py-2 text-base focus:border-primary"
                />
              </div>

              {mode === 'setup' && (
                <div>
                  <label
                    className="block text-sm font-semibold mb-1.5"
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
                    className="w-full rounded-lg border border-border-strong bg-surface px-3 py-2 text-base focus:border-primary"
                  />
                </div>
              )}

              <button
                type="submit"
                disabled={mutation.isPending}
                className="mt-2 flex w-full items-center justify-center gap-2 rounded-lg bg-primary px-4 py-2.5 font-semibold text-primary-fg hover:bg-primary-hover disabled:opacity-60 transition-colors cursor-pointer"
              >
                {mutation.isPending && <Loader2 className="h-4 w-4 animate-spin" />}
                {mode === 'setup' ? 'Create administrator account' : 'Sign in'}
              </button>
            </form>
          </div>
        </div>
      </main>
    </div>
  )
}
