import { MutationCache, QueryCache, QueryClient } from '@tanstack/react-query'
import { api, ApiError } from './api'
import type { AuthStatusResponse, User } from './types'

// Only the public status query and login/setup live outside the account boundary.
export const authClient = new QueryClient()
export const sessionKey = ['auth', 'status']
export const sessionSignal = 'spine-session-change'

export function refreshSession() {
  void authClient.invalidateQueries({ queryKey: sessionKey })
}

export function setSession(user: User | null) {
  void authClient.cancelQueries({ queryKey: sessionKey })
  authClient.setQueryData<AuthStatusResponse>(sessionKey, { user, needs_setup: false })
  try {
    localStorage.setItem(sessionSignal, String(Date.now()))
  } catch {
    // Focus and visibility changes also recheck the session.
  }
}

export function unauthorized(error: Error) {
  return error instanceof ApiError && error.status === 401
}

export function createAccountClient(userId: string) {
  const current = () => authClient.getQueryData<AuthStatusResponse>(sessionKey)?.user?.id === userId
  const onError = (error: Error) => {
    if (unauthorized(error) && current()) setSession(null)
  }

  return new QueryClient({
    queryCache: new QueryCache({ onError }),
    mutationCache: new MutationCache({
      onError,
      // A completed request from the previous account must not navigate the
      // new one or trigger a follow-up import/scan in its session.
      onSuccess() {
        if (!current()) throw new Error('Account changed.')
      },
      // The session cookie is shared. A tab may miss the storage signal or a
      // user may submit a stale form before the focus refetch completes.
      async onMutate() {
        const status = await api.authStatus()
        if (!current() || status.user?.id !== userId) {
          refreshSession()
          throw new Error('Account changed. Please try again.')
        }
      },
    }),
    defaultOptions: {
      queries: {
        retry: (count, error) => count < 1 && !unauthorized(error),
        staleTime: 20_000,
        refetchOnWindowFocus: false,
      },
      // Never queue a validated write for replay under a future session.
      mutations: { networkMode: 'always' },
    },
  })
}
