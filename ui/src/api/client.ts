import createClient, { type Middleware } from 'openapi-fetch'
import type { components, paths } from './schema'

export type Schemas = components['schemas']
export type StackSummary = Schemas['StackSummary']
export type StackDetail = Schemas['StackDetail']
export type Operation = Schemas['Operation']
export type Container = Schemas['Container']
export type FileEntry = Schemas['FileEntry']
export type Action = Operation['action']
export type FirewallState = Schemas['State']
export type FirewallPolicy = Schemas['Policy']
export type FirewallRule = Schemas['Rule']
export type FirewallPreview = Schemas['Preview']
export type BackupState = Schemas['BackupState']
export type BackupRun = Schemas['BackupRun']
export type BackupCoverage = Schemas['BackupCoverage']
export type ApplyRecord = Schemas['ApplyRecord']

const TOKEN_KEY = 'komposer.token'

export const token = {
  get: () => localStorage.getItem(TOKEN_KEY),
  set: (t: string) => localStorage.setItem(TOKEN_KEY, t),
  clear: () => localStorage.removeItem(TOKEN_KEY),
}

/** Called when the server rejects the token, so the app can ask again. */
let onUnauthorized: () => void = () => {}
export function setUnauthorizedHandler(fn: () => void) {
  onUnauthorized = fn
}

const auth: Middleware = {
  onRequest({ request }) {
    const t = token.get()
    if (t) request.headers.set('Authorization', `Bearer ${t}`)
    return request
  },
  onResponse({ response }) {
    if (response.status === 401) onUnauthorized()
    return response
  },
}

export const api = createClient<paths>({ baseUrl: '/' })
api.use(auth)

/** huma returns RFC 9457 problem details; turn one into a readable message. */
export function problem(err: unknown): string {
  if (!err || typeof err !== 'object') return String(err ?? 'Request failed')
  const p = err as Schemas['ErrorModel']
  const detail = p.detail ?? p.title ?? 'Request failed'
  const fields = (p.errors ?? []).map((e) => `${e.location ?? ''}: ${e.message ?? ''}`)
  return fields.length ? `${detail} (${fields.join('; ')})` : detail
}
