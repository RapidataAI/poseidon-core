// Typed fetch wrapper over the gateway API. Encodes the status codes the
// dashboard treats specially so callers branch on a typed error rather than
// re-parsing responses everywhere.

export interface ApiErrorBody {
  error?: string
  message?: string
  [extra: string]: unknown
}

export class ApiError extends Error {
  readonly status: number
  readonly code: string
  readonly body: ApiErrorBody | null
  constructor(status: number, body: ApiErrorBody | null, fallback: string) {
    super(body?.message || body?.error || fallback)
    this.status = status
    this.code = body?.error || ''
    this.body = body
  }
  // 428 Precondition Required with error "missing_credentials": the user must
  // register the provider's credential before the action can proceed.
  get missingCredentials() {
    return this.status === 428 && this.code === 'missing_credentials'
  }
  // Any other 428 is a precondition the user can fix but the credential modal
  // can't: the wrong *flavor* of credential for the chosen harness, most of all.
  // The gateway's message names the fix, so a caller must show it rather than
  // fall through to a generic "try again" — retrying an unmet precondition is
  // the one thing guaranteed not to work.
  get precondition() {
    return this.status === 428 && !this.missingCredentials
  }
  // 403 no_access: the chat or session is private to its owner and the people it is shared with.
  get noAccess() {
    return this.status === 403 && this.code === 'no_access'
  }
  // 410 Gone: a sessions-list continue cursor expired; restart pagination.
  get cursorExpired() {
    return this.status === 410
  }
  // 503: a feature isn't wired in this deployment, or a pod needs waking.
  get unavailable() {
    return this.status === 503
  }
  // 401: the session cookie is gone or expired. Callers rarely branch on this
  // — request() has already started the bounce to /auth/login — but the flag
  // lets a UI suppress an error toast for a page that's about to unmount.
  get unauthenticated() {
    return this.status === 401
  }
}

// A 401 is not recoverable from inside the SPA: finishing OIDC needs a
// top-level navigation, and a fetch that follows the redirect itself just dies
// on the cross-origin hop to the identity provider. So send the whole document
// to the login page, remembering where we were.
//
// The guard matters because the dashboard polls: without it, every in-flight
// query would fire its own navigation the moment a session expires, and the
// pile-up is what left an expired tab rendering but inert.
let redirectingToLogin = false

function redirectToLogin() {
  if (redirectingToLogin || typeof window === 'undefined') return
  redirectingToLogin = true
  const { pathname, search, hash } = window.location
  // Don't send the user back to a path that isn't the SPA's own.
  const rd = pathname.startsWith('/auth/') ? '/' : pathname + search + hash
  window.location.assign(`/auth/login?rd=${encodeURIComponent(rd)}`)
}

async function parseError(res: Response, fallback: string): Promise<ApiError> {
  let body: ApiErrorBody | null = null
  try {
    body = (await res.json()) as ApiErrorBody
  } catch {
    // non-JSON error body — keep the fallback message
  }
  return new ApiError(res.status, body, fallback)
}

interface RequestOptions {
  method?: string
  body?: unknown
  signal?: AbortSignal
  // keepalive finishes sending the request when the page closes; bodies over 64 KiB are refused.
  keepalive?: boolean
}

// request issues a JSON API call and returns the decoded body, or throws an
// ApiError. A 204/empty body resolves to undefined (callers that expect no
// content use `void`).
export async function request<T>(path: string, opts: RequestOptions = {}): Promise<T> {
  const init: RequestInit = {
    method: opts.method ?? 'GET',
    headers: opts.body !== undefined ? { 'Content-Type': 'application/json' } : undefined,
    body: opts.body !== undefined ? JSON.stringify(opts.body) : undefined,
    signal: opts.signal,
    keepalive: opts.keepalive,
  }
  const res = await fetch(path, init)
  if (!res.ok) {
    if (res.status === 401) redirectToLogin()
    throw await parseError(res, `request failed: ${res.status}`)
  }
  if (res.status === 204) {
    return undefined as T
  }
  const text = await res.text()
  if (!text) {
    return undefined as T
  }
  return JSON.parse(text) as T
}

// upload posts a single file as multipart/form-data (field "file") and returns
// the decoded JSON body. Kept separate from request() because the body is
// FormData, not JSON — the browser must set the multipart Content-Type (with its
// boundary) itself, so we deliberately pass no headers.
export async function upload<T>(path: string, file: File, signal?: AbortSignal): Promise<T> {
  const form = new FormData()
  form.append('file', file)
  const res = await fetch(path, { method: 'POST', body: form, signal })
  if (!res.ok) {
    if (res.status === 401) redirectToLogin()
    throw await parseError(res, `upload failed: ${res.status}`)
  }
  const text = await res.text()
  return (text ? JSON.parse(text) : undefined) as T
}
