import { useState, type FormEvent } from 'react'
import { Link, useNavigate } from 'react-router'
import { ApiError } from '../api/client'
import { useLogin, useRegister } from '../api/hooks'
import { Logo } from '../components/Logo'
import { Spinner } from '../components/Spinner'

export function AuthPage({ mode }: { mode: 'login' | 'register' }) {
  const navigate = useNavigate()
  const login = useLogin()
  const register = useRegister()
  const mutation = mode === 'login' ? login : register
  const [email, setEmail] = useState('')
  const [password, setPassword] = useState('')

  const onSubmit = (e: FormEvent) => {
    e.preventDefault()
    mutation.mutate({ email, password }, { onSuccess: () => navigate('/', { replace: true }) })
  }

  const error = mutation.error
  const message =
    error instanceof ApiError
      ? error.code === 'bad_request'
        ? 'Please enter a valid email address.'
        : error.message
      : error
        ? 'Something went wrong. Please try again.'
        : null

  return (
    <div className="flex min-h-screen items-center justify-center px-4">
      <div className="w-full max-w-sm">
        <div className="mb-8 flex justify-center">
          <Logo className="text-2xl" />
        </div>
        <form onSubmit={onSubmit} className="space-y-4 rounded-2xl bg-neutral-900 p-6 ring-1 ring-white/5">
          <h1 className="text-lg font-medium">{mode === 'login' ? 'Sign in' : 'Create your account'}</h1>
          <label className="block">
            <span className="mb-1 block text-sm text-neutral-400">Email</span>
            <input
              type="email"
              required
              autoComplete="email"
              autoFocus
              value={email}
              onChange={(e) => setEmail(e.target.value)}
              className="w-full rounded-lg bg-neutral-800 px-3 py-2 outline-none ring-1 ring-white/10 focus:ring-blue-500"
            />
          </label>
          <label className="block">
            <span className="mb-1 block text-sm text-neutral-400">Password</span>
            <input
              type="password"
              required
              minLength={8}
              autoComplete={mode === 'login' ? 'current-password' : 'new-password'}
              value={password}
              onChange={(e) => setPassword(e.target.value)}
              className="w-full rounded-lg bg-neutral-800 px-3 py-2 outline-none ring-1 ring-white/10 focus:ring-blue-500"
            />
            {mode === 'register' && <span className="mt-1 block text-xs text-neutral-500">At least 8 characters.</span>}
          </label>
          {message && <p className="rounded-lg bg-red-500/10 px-3 py-2 text-sm text-red-300">{message}</p>}
          <button
            type="submit"
            disabled={mutation.isPending}
            className="flex w-full items-center justify-center gap-2 rounded-lg bg-blue-600 px-3 py-2 font-medium hover:bg-blue-500 disabled:opacity-60"
          >
            {mutation.isPending && <Spinner className="h-4 w-4" />}
            {mode === 'login' ? 'Sign in' : 'Create account'}
          </button>
        </form>
        <p className="mt-6 text-center text-sm text-neutral-400">
          {mode === 'login' ? (
            <>
              New here?{' '}
              <Link to="/register" className="text-blue-400 hover:underline">
                Create an account
              </Link>
            </>
          ) : (
            <>
              Already have an account?{' '}
              <Link to="/login" className="text-blue-400 hover:underline">
                Sign in
              </Link>
            </>
          )}
        </p>
      </div>
    </div>
  )
}
