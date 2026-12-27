// The ichor sign-in form: the issuer's authorize endpoint sends the browser to
// /login?ticket=..., this page posts {ticket, username, password} to /oidc/login and follows the
// redirect_uri it answers. Pure helpers only; the password never reaches a log, a URL or storage.
import type { Key } from './i18n.ts'
import { buildAuthUrl, discover, exchangeCode, idTokenClaims, PENDING, pkceChallenge, randomString, redirectUriFor, storedToken, type AuthConfig, type AuthProvider, type Discovery } from './oidc.ts'

export function ticketFromSearch(search: string): string {
  return new URLSearchParams(search).get('ticket') ?? ''
}

export function loginReady(f: { username: string; password: string }): boolean {
  return f.username.trim() !== '' && f.password !== ''
}

export function loginBody(ticket: string, f: { username: string; password: string }): string {
  return JSON.stringify({ ticket, username: f.username.trim(), password: f.password })
}

// loginErrorKey is the message for a refused login. A wrong password, an unknown user and a
// disabled user all look the same on purpose; only an expired ticket and the back-off differ.
export function loginErrorKey(status: number): Key {
  if (status === 400) return 'login.expired'
  if (status === 429) return 'login.rateLimited'
  if (status >= 500) return 'login.unavailable'
  return 'login.invalid'
}

// redirectTarget reads the answer of /oidc/login. Only an http(s) URL is followed.
export function redirectTarget(body: unknown, protocols: string[] = ['https:', 'http:']): string | null {
  const u = (body as { redirect_uri?: unknown } | null)?.redirect_uri
  if (typeof u !== 'string') return null
  try {
    const p = new URL(u)
    return protocols.includes(p.protocol) ? p.toString() : null
  } catch {
    return null
  }
}

// postLogin posts the credentials with the ticket to /oidc/login and returns the redirect_uri it
// answers (carrying the authorization code).
export async function postLogin(ticket: string, f: { username: string; password: string }): Promise<string> {
  let res: Response
  try {
    res = await fetch('/oidc/login', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: loginBody(ticket, f) })
  } catch {
    throw new LoginError('login.unavailable')
  }
  if (!res.ok) throw new LoginError(loginErrorKey(res.status))
  const target = redirectTarget(await res.json().catch(() => null))
  if (!target) throw new LoginError('login.unavailable')
  return target
}

// The in-page sign-in: no navigation. The browser asks the authorize
// endpoint for a ticket as JSON, posts the credentials, and exchanges the returned code with fetch,
// with the same PKCE, state and nonce checks as the redirect flow.
export class LoginError extends Error {
  key: Key
  constructor(key: Key) {
    super(key)
    this.key = key
  }
}

// requestTicket asks the issuer's authorize endpoint for a ticket as JSON, with the PKCE verifier,
// state and nonce of this sign-in. Shared by the password sign-in and the upstream sign-in.
async function requestTicket(cfg: AuthProvider) {
  const redirectUri = redirectUriFor(cfg.id, window.location.origin)
  const verifier = randomString()
  const state = randomString()
  const nonce = randomString()
  let d: Discovery
  let ticket: unknown
  try {
    d = await discover(cfg.issuer)
    const url = buildAuthUrl(d.authorization_endpoint, { clientId: cfg.clientId, redirectUri, state, nonce, challenge: await pkceChallenge(verifier), offline: cfg.id === 'ichor' })
    const res = await fetch(url, { headers: { Accept: 'application/json' } })
    ticket = res.ok ? (await res.json()).ticket : ''
  } catch {
    throw new LoginError('login.unavailable')
  }
  if (typeof ticket !== 'string' || !ticket) throw new LoginError('login.unavailable')
  return { d, redirectUri, verifier, state, nonce, ticket }
}

export async function passwordSignIn(cfg: AuthProvider, f: { username: string; password: string }): Promise<void> {
  const { d, redirectUri, verifier, state, nonce, ticket } = await requestTicket(cfg)
  const target = await postLogin(ticket, f)
  const back = new URL(target)
  if (back.origin + back.pathname !== redirectUri || back.searchParams.get('state') !== state) throw new LoginError('login.unavailable')
  const code = back.searchParams.get('code')
  if (!code) throw new LoginError('login.unavailable')
  try {
    await exchangeCode(d, cfg, code, verifier, nonce)
  } catch {
    throw new LoginError('login.unavailable')
  }
}

// postUpstreamStart posts the ticket to /oidc/upstream/start and returns the external provider's
// URL it answers. Only an https URL is followed. A 401 cannot happen here, so any other 4xx is an
// expired ticket.
export async function postUpstreamStart(ticket: string): Promise<string> {
  let res: Response
  try {
    res = await fetch('/oidc/upstream/start', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ ticket }) })
  } catch {
    throw new LoginError('login.unavailable')
  }
  if (!res.ok) throw new LoginError(res.status === 429 || res.status >= 500 ? loginErrorKey(res.status) : 'login.expired')
  const target = redirectTarget(await res.json().catch(() => null), ['https:'])
  if (!target) throw new LoginError('login.unavailable')
  return target
}

// startUpstreamSignIn starts a sign-in with the external provider: it stores the pending login as
// the ichor provider's, as startLogin does, so the code the provider's round trip ends with
// (Ichor's own code) is exchanged on /auth/callback like any other.
export async function startUpstreamSignIn(cfg: AuthProvider): Promise<void> {
  const { verifier, state, nonce, ticket } = await requestTicket(cfg)
  const target = await postUpstreamStart(ticket)
  sessionStorage.setItem(PENDING, JSON.stringify({ verifier, state, nonce, provider: cfg.id }))
  window.location.assign(target)
}

// upstreamName is the display name of the external provider, from /auth/config. Any failure means
// no upstream button: the password form stays.
export async function upstreamName(): Promise<string | undefined> {
  try {
    return ((await (await fetch('/auth/config')).json()) as AuthConfig).providers?.find((p) => p.id === 'ichor')?.upstream
  } catch {
    return undefined
  }
}

// signInAgain signs the tab in again after its own password change:
// the change moved the user's notBefore, which ended this tab's ID token, so the new password
// goes through the normal flow above as the user the old token names. Nothing new is minted
// server-side and the password stays in memory for this call. Any failure is a LoginError, and
// the caller then falls back to signing out.
export async function signInAgain(password: string): Promise<void> {
  const sub = idTokenClaims(storedToken() ?? '')?.sub
  let cfg: AuthProvider | undefined
  try {
    cfg = ((await (await fetch('/auth/config')).json()) as AuthConfig).providers?.find((p) => p.id === 'ichor')
  } catch {
    throw new LoginError('login.unavailable')
  }
  if (!cfg || typeof sub !== 'string' || !sub) throw new LoginError('login.unavailable')
  await passwordSignIn(cfg, { username: sub, password })
}
