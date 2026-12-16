import { dispositionFilename } from './utils/trustCertifications.js'

const API = '/api/v1'

// Get the API token from localStorage
export function getApiToken() {
  return localStorage.getItem('isms_api_token') || ''
}

export function setApiToken(token) {
  localStorage.setItem('isms_api_token', token)
}

export function clearApiToken() {
  localStorage.removeItem('isms_api_token')
  localStorage.removeItem('isms_user_email')
  localStorage.removeItem('isms_user_name')
}

// Get the current user email from stored session or token
export function getCurrentUser() {
  return localStorage.getItem('isms_user_email') || ''
}

export function setCurrentUser(email, name) {
  if (email) localStorage.setItem('isms_user_email', email)
  if (name) localStorage.setItem('isms_user_name', name)
}

function getHeaders() {
  const headers = { 'Content-Type': 'application/json' }
  const token = getApiToken()
  if (token) {
    headers['Authorization'] = 'Bearer ' + token
  }
  return headers
}

// A 401 ends the session the request carried, not whatever session is stored
// when the answer arrives: a token stored while the request was in flight (the
// Cloudflare Access probe's fresh one) must survive a late 401 for the old one.
function endSession(sent) {
  if (getApiToken() !== sent) return
  clearApiToken()
  window.dispatchEvent(new Event('isms:unauthorized'))
}

async function fetchRaw(url) {
  let res
  const sent = getApiToken()
  try {
    res = await fetch(url, { headers: getHeaders() })
  } catch (e) {
    const err = new Error(e.message || 'Network error')
    err.isNetwork = true
    throw err
  }
  if (res.status === 401) {
    endSession(sent)
    const err = new Error('Authentication required')
    err.status = 401
    throw err
  }
  if (!res.ok) {
    // Reads the error body, which this helper did not do before: every GET in
    // the app comes through here, so it was the one path that threw away the
    // server's message and showed a bare "404 Not Found". Entity lookups are
    // overwhelmingly GETs, so leaving it unparsed would have kept `code` off
    // exactly the errors the catalogue exists for.
    const body = await res.json().catch(() => null)
    throw apiErrorFrom(res, body)
  }
  return await res.json()
}

// One shape for every HTTP error this module throws.
//
// Six fetch helpers each carried their own copy of
// `body.message || body.error || status`, which is how `code` came to be
// discarded six times over: the server has emitted a stable `code` and a param
// map alongside the English `message` since the error-code work landed
// (internal/isms/api/errors.go), and nothing here read them.
//
// `message` stays the thrown Error's message, unchanged. That is deliberate
// and load-bearing: ~191 call sites render `err.message` directly and none of
// them are touched here, so an unconverted server route and an untouched render
// site behave exactly as they do today. Translating is opt-in per site, through
// renderApiError() in composables/useApiError.js.
//
// `fallback` is a parameter rather than a constant because login's is
// "Login failed (401)", which is friendlier than "401 Unauthorized" and is what
// the login form has always shown.
//
// Exported for its tests: it is the join between the Go wire shape and
// renderApiError(), and both sides of that join are pinned while the middle was
// not. Nothing else imports it.
export function apiErrorFrom(res, body, fallback) {
  const err = new Error(body?.message || body?.error || fallback || `${res.status} ${res.statusText}`)
  err.status = res.status
  // Absent on a route that has not been converted yet, and on any non-JSON
  // error body. renderApiError() falls back to err.message when so.
  if (body?.code) err.code = body.code
  if (body?.params) err.params = body.params
  return err
}

async function fetchJSON(url) {
  const json = await fetchRaw(url)
  // Unwrap {"data": [...]} wrapper from simple list endpoints (used for unpaginated lists)
  if (json && typeof json === 'object' && !Array.isArray(json) && 'data' in json) {
    if (Array.isArray(json.data)) return json.data
    if (json.data === null && Object.keys(json).length === 1) return []
  }
  return json
}

// Wrap fetch to catch abort/network errors separately from HTTP errors
// The token each response's request was sent with, for checkAuth.
const sentTokens = new WeakMap()

async function safeFetch(url, opts) {
  // Callers build the headers (getHeaders) in the same tick, so this is the token
  // the request carries.
  const sent = getApiToken()
  try {
    const res = await fetch(url, opts)
    if (res && typeof res === 'object') sentTokens.set(res, sent)
    return res
  } catch (e) {
    const err = new Error(e.message || 'Network error')
    err.isNetwork = true
    throw err
  }
}

function checkAuth(res) {
  if (res.status === 401) {
    endSession(sentTokens.has(res) ? sentTokens.get(res) : getApiToken())
    const err = new Error('Authentication required')
    err.status = 401
    throw err
  }
}

async function postJSON(url, data) {
  const res = await safeFetch(url, { method: 'POST', headers: getHeaders(), body: JSON.stringify(data) })
  checkAuth(res)
  if (!res.ok) {
    const body = await res.json().catch(() => ({}))
    throw apiErrorFrom(res, body)
  }
  return res.json()
}

async function putJSON(url, data) {
  const res = await safeFetch(url, { method: 'PUT', headers: getHeaders(), body: JSON.stringify(data) })
  checkAuth(res)
  if (!res.ok) {
    const body = await res.json().catch(() => ({}))
    throw apiErrorFrom(res, body)
  }
  return res.json()
}

async function patchJSON(url, data) {
  const res = await safeFetch(url, { method: 'PATCH', headers: getHeaders(), body: JSON.stringify(data) })
  checkAuth(res)
  if (!res.ok) {
    const body = await res.json().catch(() => ({}))
    throw apiErrorFrom(res, body)
  }
  return res.json()
}

async function deleteJSON(url, data) {
  const opts = { method: 'DELETE', headers: getHeaders() }
  if (data !== undefined) opts.body = JSON.stringify(data)
  const res = await safeFetch(url, opts)
  checkAuth(res)
  if (!res.ok) {
    const body = await res.json().catch(() => ({}))
    throw apiErrorFrom(res, body)
  }
  return res.json()
}

// DELETE for endpoints that answer 204 with no body.
async function deleteNoContent(url) {
  const res = await safeFetch(url, { method: 'DELETE', headers: getHeaders() })
  checkAuth(res)
  if (!res.ok) {
    const body = await res.json().catch(() => ({}))
    throw apiErrorFrom(res, body)
  }
  return null
}

// GET a streamed file with the session; { blob, filename } for the caller to save.
async function downloadTrustFile(url) {
  const res = await safeFetch(url, { headers: getHeaders() })
  checkAuth(res)
  if (!res.ok) {
    const body = await res.json().catch(() => null)
    throw apiErrorFrom(res, body)
  }
  return { blob: await res.blob(), filename: dispositionFilename(res.headers.get('content-disposition')) }
}

// The query string of an access log request; empty values are left out.
function trustAccessQuery(params = {}) {
  const q = new URLSearchParams()
  for (const [k, v] of Object.entries(params)) {
    if (v === undefined || v === null || v === '') continue
    q.set(k, String(v))
  }
  const s = q.toString()
  return s ? '?' + s : ''
}

async function uploadFile(url, file, extraFields = {}) {
  const form = new FormData()
  form.append('file', file)
  for (const [k, v] of Object.entries(extraFields)) form.append(k, v)
  const token = getApiToken()
  const headers = {}
  if (token) headers['Authorization'] = 'Bearer ' + token
  const res = await safeFetch(url, { method: 'POST', headers, body: form })
  checkAuth(res)
  if (!res.ok) {
    const body = await res.json().catch(() => null)
    throw apiErrorFrom(res, body)
  }
  return res.json()
}

// Login: authenticate and store token + user info. When the user has TOTP
// enabled, the first call (without `otp`) returns `{otp_required: true}` with
// an empty token — the caller must prompt for the code and call login again
// with the otp argument.
async function login(email, password, otp, organization) {
  const body = { email, password }
  if (otp) body.otp = otp
  if (organization) body.organization = organization
  const res = await fetch(`${API}/auth/login`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  })
  if (!res.ok) {
    // `Login failed (401)` rather than the generic "401 Unauthorized" — the
    // login form has always shown this and it is friendlier than the status
    // line. The old `err.error || err.message` precedence is dropped, not
    // preserved: the login route answers with echo.NewHTTPError, which emits
    // `message` and never `error`, so the first branch was unreachable.
    const body = await res.json().catch(() => null)
    throw apiErrorFrom(res, body, `Login failed (${res.status})`)
  }
  const data = await res.json()
  if (data.token) {
    setApiToken(data.token)
    setCurrentUser(data.email, data.name)
  }
  return data
}

export { login }

// Appends a query string built from the non-empty entries of `params`, or
// nothing at all when none remain, so an empty call keeps the bare URL.
function withQuery(url, params) {
  const qs = new URLSearchParams(
    Object.entries(params || {}).filter(([, v]) => v !== undefined && v !== null && v !== ''),
  ).toString()
  return qs ? `${url}?${qs}` : url
}

// The anonymous trust center reads (#519). Plain fetch with no Authorization
// header and no isms:unauthorized event: a stored session must never change
// what a visitor's page shows, and a 401 here must not bounce to login. A
// non-2xx answer throws an Error carrying its HTTP status.
async function publicGetJSON(url) {
  const res = await fetch(url, { headers: { Accept: 'application/json' } })
  if (!res.ok) {
    const err = new Error(`${res.status}`)
    err.status = res.status
    throw err
  }
  return res.json()
}

// The visitor sign-in calls (#524). Like publicGetJSON: plain fetch, no
// Authorization header, no isms:unauthorized event. Same-origin credentials are
// the fetch default, so the HttpOnly visitor cookie travels. The server requires
// a JSON content type on every POST. A non-2xx answer throws an Error carrying
// status and, when the body is JSON, its code and params.
async function publicPostJSON(url, body) {
  const res = await fetch(url, {
    method: 'POST',
    credentials: 'same-origin',
    headers: { Accept: 'application/json', 'Content-Type': 'application/json' },
    body: JSON.stringify(body || {}),
  })
  if (!res.ok) {
    let data = null
    try { data = await res.json() } catch { /* not JSON */ }
    const err = new Error((data && data.message) || `${res.status}`)
    err.status = res.status
    if (data && data.code) err.code = data.code
    if (data && data.params) err.params = data.params
    // The whole body, for an answer that carries more than a message (the 409 of
    // an NDA acceptance holds the current NDA).
    if (data) err.body = data
    throw err
  }
  return res.json()
}

export const api = {
  // Raw helpers for custom calls
  postJSON,
  putJSON,
  deleteJSON,
  fetchJSON,
  fetchRaw,

  // Config
  getConfig: () => fetchJSON(`${API}/config`),

  // Trust center, anonymous (#519)
  publicConfig: () => publicGetJSON(`${API}/config`),
  trustOverview: (slug) => publicGetJSON(`${API}/trust/${encodeURIComponent(slug)}`),
  trustItems: (slug) => publicGetJSON(`${API}/trust/${encodeURIComponent(slug)}/items`),
  trustDocument: (slug, id) => publicGetJSON(`${API}/trust/${encodeURIComponent(slug)}/documents/${encodeURIComponent(id)}`),

  // Trust center visitor sign-in (#524)
  trustVisitor: (slug) => publicGetJSON(`${API}/trust/${encodeURIComponent(slug)}/visitor`),
  trustRequestLink: (slug, email) => publicPostJSON(`${API}/trust/${encodeURIComponent(slug)}/visitor/link`, { email }),
  trustInspectLink: (slug, token) => publicPostJSON(`${API}/trust/${encodeURIComponent(slug)}/visitor/link/inspect`, { token }),
  trustSignIn: (slug, token, name, company) => publicPostJSON(`${API}/trust/${encodeURIComponent(slug)}/visitor/session`, { token, name, company }),
  trustSignOut: (slug) => publicPostJSON(`${API}/trust/${encodeURIComponent(slug)}/visitor/sign-out`, {}),
  // Access requests for restricted items (#527): the visitor's own requests, and
  // sending one (signed in: created at once; not signed in: a confirming link is
  // emailed).
  trustRequests: (slug) => publicGetJSON(`${API}/trust/${encodeURIComponent(slug)}/requests`),
  trustRequestAccess: (slug, body) => publicPostJSON(`${API}/trust/${encodeURIComponent(slug)}/requests`, body),
  // The click-through NDA (#525): the current text for a signed-in visitor, and
  // the acceptance of the version whose hash is given.
  trustNDA: (slug) => publicGetJSON(`${API}/trust/${encodeURIComponent(slug)}/nda`),
  trustNDAAccept: (slug, contentHash) => publicPostJSON(`${API}/trust/${encodeURIComponent(slug)}/nda/accept`, { content_hash: contentHash }),

  // Cloudflare Access SSO: when behind CF Access, the proxy adds identity
  // headers and the server mints a session. Returns the login payload, or null
  // when not behind CF Access / not provisioned (a probe — never throws/redirects).
  cfSession: async () => {
    try {
      const res = await safeFetch(`${API}/auth/cf-session`, { headers: getHeaders() })
      if (!res.ok) return null
      return await res.json()
    } catch {
      return null
    }
  },

  // Users
  getMe: () => fetchJSON(`${API}/me`),
  getMyOrgs: () => fetchJSON(`${API}/me/organizations`),
  getMyDigest: () => fetchJSON(`${API}/me/digest`),
  setMyDigest: (enabled) => putJSON(`${API}/me/digest`, { enabled }),
  getUsers: () => fetchJSON(`${API}/users`),
  upsertUser: (user) => postJSON(`${API}/users`, user),
  getAvailableTemplates: () => fetchJSON(`${API}/templates/available`),
  addTemplate: (template) => postJSON(`${API}/templates`, { template }),
  removeTemplate: (name) => deleteJSON(`${API}/templates/${encodeURIComponent(name)}`),

  // Dynamic documents (git-backed, all folders)
  validateDocuments: () => fetchJSON(`${API}/documents/validate`),
  getAllDocuments: () => fetchJSON(`${API}/documents/all`),
  searchDocuments: (q, limit) => fetchJSON(`${API}/documents/search?q=${encodeURIComponent(q)}${limit ? '&limit=' + limit : ''}`),
  getChangedDocuments: (commits) => fetchJSON(`${API}/documents/changed${commits ? '?commits=' + commits : ''}`),
  getNeedsReview: () => fetchJSON(`${API}/documents/needs-review`),
  getDocument: (folder, id) => fetchJSON(`${API}/documents/file/${encodeURIComponent(folder)}/${encodeURIComponent(id)}`),
  getDocumentBlame: (docId) => fetchJSON(`${API}/documents/${encodeURIComponent(docId)}/blame`),
  updateDocumentMetadata: (docId, fields) => putJSON(`${API}/documents/${encodeURIComponent(docId)}/metadata`, { fields }),
  updateDocumentContent: (docId, content, version, author, owner) => putJSON(`${API}/documents/${encodeURIComponent(docId)}/content`, { content, ...(version && { version }), ...(author && { author }), ...(owner !== undefined && { owner }) }),
  createDocument: (doc) => postJSON(`${API}/documents`, doc),
  createFolder: (path, title) => postJSON(`${API}/documents/folders`, { path, title }),
  deleteFolder: (path) => deleteJSON(`${API}/documents/folders?path=${encodeURIComponent(path)}`),
  deleteDocument: (docId) => deleteJSON(`${API}/documents/${encodeURIComponent(docId)}`),
  getDocumentTrust: (docId) => fetchJSON(`${API}/documents/${encodeURIComponent(docId)}/trust-center`),
  // `confirm` answers a 409 trust_classification_confirm: it is sent only when true.
  publishDocumentTrust: (docId, accessLevel, confirm) => postJSON(`${API}/documents/${encodeURIComponent(docId)}/trust-center`, { ...(accessLevel && { access_level: accessLevel }), ...(confirm && { confirm_classification: true }) }),
  // What a visitor would get, for the signed-in manager's org, even while the trust center is off.
  trustPreviewOverview: () => fetchJSON(`${API}/trust-center/preview`),
  trustPreviewItems: () => fetchJSON(`${API}/trust-center/preview/items`),
  trustPreviewDocument: (id) => fetchJSON(`${API}/trust-center/preview/documents/${encodeURIComponent(id)}`),
  getTrustSettings: () => fetchJSON(`${API}/trust-center/settings`),
  updateTrustSettings: (patch) => putJSON(`${API}/trust-center/settings`, patch),
  listTrustVisitors: () => fetchJSON(`${API}/trust-center/visitors`),
  revokeTrustVisitorSessions: (id) => postJSON(`${API}/trust-center/visitors/${encodeURIComponent(id)}/revoke-sessions`, {}),
  setTrustVisitorBlocked: (id, blocked) => putJSON(`${API}/trust-center/visitors/${encodeURIComponent(id)}/blocked`, { blocked }),
  // Access requests, manager side (#527). Every decision is one call per request.
  listTrustRequests: (params) => fetchJSON(`${API}/trust-center/requests${trustAccessQuery(params)}`),
  decideTrustRequest: (id, decisions) => postJSON(`${API}/trust-center/requests/${encodeURIComponent(id)}/decide`, { decisions }),
  revokeTrustRequestItem: (id) => postJSON(`${API}/trust-center/requests/items/${encodeURIComponent(id)}/revoke`, {}),
  listTrustAccessItems: () => fetchJSON(`${API}/trust-center/access-log/items`),
  eraseTrustVisitor: (id) => deleteNoContent(`${API}/trust-center/visitors/${encodeURIComponent(id)}`),
  listTrustAccessLog: (params) => fetchJSON(`${API}/trust-center/access-log${trustAccessQuery(params)}`),
  downloadTrustAccessLog: (params) => downloadTrustFile(`${API}/trust-center/access-log${trustAccessQuery({ ...params, limit: undefined, cursor: undefined, format: 'csv' })}`),
  getTrustItems: () => fetchJSON(`${API}/trust-center/items`),
  setTrustItemLevel: (id, accessLevel, confirm) => patchJSON(`${API}/trust-center/items/${encodeURIComponent(id)}`, { access_level: accessLevel, ...(confirm && { confirm_classification: true }) }),
  createTrustContent: (body) => postJSON(`${API}/trust-center/content`, body),
  republishTrustContentItem: (id, confirm) => postJSON(`${API}/trust-center/items/${encodeURIComponent(id)}/republish`, { ...(confirm && { confirm_classification: true }) }),
  deleteTrustContentItem: (id) => deleteNoContent(`${API}/trust-center/items/${encodeURIComponent(id)}`),
  reorderTrustItems: (kind, ids) => putJSON(`${API}/trust-center/items/order`, { kind, ids }),
  // Certifications and reports (#521). Dates are YYYY-MM-DD text.
  getTrustCertifications: () => fetchJSON(`${API}/trust-center/certifications`),
  // Multipart for a file certification (uploadFile adds the file field), JSON for a link.
  createTrustCertificationFile: (file, fields) => uploadFile(`${API}/trust-center/certifications`, file, fields),
  createTrustCertificationLink: (body) => postJSON(`${API}/trust-center/certifications`, body),
  updateTrustCertification: (id, patch) => putJSON(`${API}/trust-center/certifications/${id}`, patch),
  replaceTrustCertificationFile: (id, file) => uploadFile(`${API}/trust-center/certifications/${id}/file`, file),
  verifyTrustCertification: (id) => postJSON(`${API}/trust-center/certifications/${id}/verify`, {}),
  deleteTrustCertification: (id) => deleteNoContent(`${API}/trust-center/certifications/${id}`),
  publishTrustCertification: (id, accessLevel) => postJSON(`${API}/trust-center/certifications/${id}/publish`, { access_level: accessLevel }),
  unpublishTrustCertification: (id) => deleteNoContent(`${API}/trust-center/certifications/${id}/publish`),
  getTrustSubprocessors: () => fetchJSON(`${API}/trust-center/subprocessors`),
  publishTrustSubprocessor: (supplierId) => postJSON(`${API}/trust-center/subprocessors`, { supplier_id: supplierId }),
  unpublishTrustSubprocessor: (supplierId) => deleteNoContent(`${API}/trust-center/subprocessors/${supplierId}`),
  // The file as { blob, filename }, through the session; the manager route works at any level and validity.
  downloadTrustCertificationFile: (id) => downloadTrustFile(`${API}/trust-center/certifications/${id}/file`),
  trustPreviewCertificationFile: (itemId) => downloadTrustFile(`${API}/trust-center/preview/certifications/${encodeURIComponent(itemId)}/file`),
  unpublishDocumentTrust: (docId) => deleteNoContent(`${API}/documents/${encodeURIComponent(docId)}/trust-center`),

  // Risks
  getRisks: () => fetchJSON(`${API}/risks`),
  addRisk: (risk) => postJSON(`${API}/risks`, risk),
  getRiskTaxonomy: () => fetchJSON(`${API}/risks/taxonomy`),
  getRiskAdvisories: (id) => fetchJSON(`${API}/risks/${id}/advisories`),

  // Assets
  getAssets: () => fetchJSON(`${API}/assets`),
  addAsset: (asset) => postJSON(`${API}/assets`, asset),
  updateAsset: (id, data) => putJSON(`${API}/assets/${id}`, data),

  // Suppliers
  getSuppliers: () => fetchJSON(`${API}/suppliers`),
  addSupplier: (supplier) => postJSON(`${API}/suppliers`, supplier),

  // Reviews
  // `params` adds query parameters, e.g. { involving: 'me', limit: 200 } for the
  // viewer's own work (the Inbox).
  getReviews: (status, params) => fetchJSON(withQuery(`${API}/reviews`, { ...(status && { status }), ...params })),
  // Paginated endpoint — use fetchRaw to keep the full {data, total, page, page_size}
  // shape. fetchJSON unwraps `data` into a bare array, which loses pagination metadata.
  getReviewsPaginated: (params) => fetchRaw(`${API}/reviews?${new URLSearchParams(params || {})}`),
  getReviewStats: () => fetchJSON(`${API}/reviews/stats`),
  createReview: (review) => postJSON(`${API}/reviews`, review),
  getReview: (id) => fetchJSON(`${API}/reviews/${id}`),
  updateReviewStatus: (id, status) => putJSON(`${API}/reviews/${id}/status`, { status }),
  forwardReview: (id, data) => postJSON(`${API}/reviews/${id}/forward`, data),
  getReviewTimeline: (id) => fetchJSON(`${API}/reviews/${id}/timeline`),
  getReviewDiff: (id, from, to) => {
    const p = new URLSearchParams()
    if (from) p.set('from', from)
    if (to) p.set('to', to) // per-event diff: a single proposal commit (commit^..commit)
    const qs = p.toString()
    return fetchJSON(`${API}/reviews/${id}/diff${qs ? '?' + qs : ''}`)
  },
  addReviewComment: (id, data) => postJSON(`${API}/reviews/${id}/comment`, typeof data === 'string' ? { body: data } : data),
  approveReview: (id, decision, comment) => postJSON(`${API}/reviews/${id}/approve`, { decision, comment }),
  mergeReview: (id) => postJSON(`${API}/reviews/${id}/merge`, {}),
  acceptAndMerge: (id) => postJSON(`${API}/reviews/${id}/accept-and-merge`, {}),
  sendForReview: (docId, data) => postJSON(`${API}/documents/${encodeURIComponent(docId)}/reviews`, data),
  getReviewAssignments: (id) => fetchJSON(`${API}/reviews/${id}/assignments`),
  getReviewContent: (id) => fetchJSON(`${API}/reviews/${id}/content`),
  updateReviewContent: (id, content) => putJSON(`${API}/reviews/${id}/content`, { content }),

  // Comments
  getAllOpenComments: (params) => fetchJSON(withQuery(`${API}/comments/open`, params)),
  getDocComments: (docId) => fetchJSON(`${API}/documents/${encodeURIComponent(docId)}/comments`),
  addComment: (comment) => postJSON(`${API}/comments`, comment),
  resolveComment: (id) => postJSON(`${API}/comments/${id}/resolve`),
  acceptSuggestion: (id) => postJSON(`${API}/comments/${id}/accept`),
  rejectSuggestion: (id) => postJSON(`${API}/comments/${id}/reject`),
  getReviewSuggestions: (reviewId) => fetchJSON(`${API}/reviews/${reviewId}/suggestions`),

  // Entity Comments (generic comments on any entity)
  getEntityComments: (type, id) => fetchJSON(`${API}/entity-comments/${encodeURIComponent(type)}/${encodeURIComponent(id)}`),
  createEntityComment: (comment) => postJSON(`${API}/entity-comments`, comment),
  resolveEntityComment: (id) => postJSON(`${API}/entity-comments/${id}/resolve`),
  deleteEntityComment: (id) => deleteJSON(`${API}/entity-comments/${id}`),

  // Reactions
  toggleReaction: (targetType, targetId, emoji) => postJSON(`${API}/reactions`, { target_type: targetType, target_id: targetId, emoji }),
  getReactions: (targetType, targetId) => fetchJSON(`${API}/reactions/${encodeURIComponent(targetType)}/${targetId}`),

  // Approvals
  getDocApprovals: (docId) => fetchJSON(`${API}/documents/${encodeURIComponent(docId)}/approvals`),

  // Decision log
  getDocDecisions: (docId) => fetchJSON(`${API}/documents/${encodeURIComponent(docId)}/decisions`),
  getReviewDecisions: (reviewId) => fetchJSON(`${API}/reviews/${reviewId}/decisions`),

  // Tasks
  getTasks: (assignee, status, params) => fetchJSON(`${API}/tasks?${new URLSearchParams({ ...(assignee && { assignee }), ...(status && { status }), ...params })}`),
  listTasksLinked: (params) => fetchJSON(`${API}/tasks?${new URLSearchParams(params || {})}`),
  getTask: (id) => fetchJSON(`${API}/tasks/${id}`),
  createTask: (task) => postJSON(`${API}/tasks`, task),
  updateTask: (id, task) => putJSON(`${API}/tasks/${id}`, task),
  updateTaskStatus: (id, status) => putJSON(`${API}/tasks/${id}/status`, { status }),
  updateTaskNotes: (id, notes) => putJSON(`${API}/tasks/${id}/notes`, { notes }),
  deleteTask: (id) => deleteJSON(`${API}/tasks/${id}`),

  // Entity Suggestions
  getSuggestions: (params) => fetchJSON(`${API}/suggestions?${new URLSearchParams(params || {})}`),
  getSuggestion: (id) => fetchJSON(`${API}/suggestions/${id}`),
  createSuggestion: (sg) => postJSON(`${API}/suggestions`, sg),
  updateSuggestion: (id, sg) => putJSON(`${API}/suggestions/${id}`, sg),
  deleteSuggestion: (id) => deleteJSON(`${API}/suggestions/${id}`),
  claimSuggestion: (id) => postJSON(`${API}/suggestions/${id}/claim`),
  applySuggestion: (id, opts) => postJSON(`${API}/suggestions/${id}/apply`, opts || {}),
  rejectEntitySuggestion: (id, reason) => postJSON(`${API}/suggestions/${id}/reject`, { reason }),
  withdrawSuggestion: (id) => postJSON(`${API}/suggestions/${id}/withdraw`),

  // Approval Policies
  listPolicies: () => fetchJSON(`${API}/admin/policies`),
  createPolicy: (policy) => postJSON(`${API}/admin/policies`, policy),
  updatePolicy: (id, policy) => putJSON(`${API}/admin/policies/${id}`, policy),
  deletePolicy: (id) => deleteJSON(`${API}/admin/policies/${id}`),
  getReviewPolicyStatus: (reviewId) => fetchJSON(`${API}/reviews/${reviewId}/policy-status`),

  // Changes
  getChanges: (status, params) => fetchJSON(withQuery(`${API}/changes`, { ...(status && { status }), ...params })),
  getChange: (id) => fetchJSON(`${API}/changes/${id}`),
  createChange: (change) => postJSON(`${API}/changes`, change),
  updateChange: (id, data) => putJSON(`${API}/changes/${id}`, data),
  updateChangeStatus: (id, status) => putJSON(`${API}/changes/${id}/status`, { status }),
  deleteChange: (id) => deleteJSON(`${API}/changes/${id}`),

  // Implementation
  getImplementation: (type, status) => fetchJSON(`${API}/implementation?${new URLSearchParams({ ...(type && { item_type: type }), ...(status && { status }) })}`),
  updateImplementation: (itemId, data) => putJSON(`${API}/implementation/${encodeURIComponent(itemId)}`, data),
  getProgress: () => fetchJSON(`${API}/implementation/progress`),

  // Notifications
  getNotifications: (unreadOnly) => fetchJSON(`${API}/notifications${unreadOnly ? '?unread=true' : ''}`),
  markRead: (id) => postJSON(`${API}/notifications/${id}/read`),
  markAllRead: () => postJSON(`${API}/notifications/read-all`),
  getUnreadCount: () => fetchJSON(`${API}/notifications/count`),

  // Activity
  getActivity: (limit) => fetchJSON(`${API}/activity?limit=${limit || 20}`),
  getEntityChangelog: (type, id) => fetchJSON(`${API}/changelog/${encodeURIComponent(type)}/${encodeURIComponent(id)}`),

  // Branding
  uploadBranding: (file, type = 'logo') => uploadFile(`${API}/admin/branding/upload`, file, { type }),
  getBrandingFiles: () => fetchJSON(`${API}/admin/branding/files`),
  deleteBranding: (name) => deleteJSON(`${API}/admin/branding/${encodeURIComponent(name)}`),
  getDocActivity: (docId) => fetchJSON(`${API}/documents/${encodeURIComponent(docId)}/activity`),

  // Systems
  getSystems: () => fetchJSON(`${API}/systems`),
  listSystemsLinked: (params) => fetchJSON(`${API}/systems?${new URLSearchParams(params || {})}`),
  createSystem: (system) => postJSON(`${API}/systems`, system),
  updateSystem: (id, data) => putJSON(`${API}/systems/${id}`, data),
  getAccessReviews: (systemId) => fetchJSON(`${API}/systems/${systemId}/access-reviews`),
  createAccessReview: (systemId, review) => postJSON(`${API}/systems/${systemId}/access-reviews`, review),
  deleteAccessReview: (id) => deleteJSON(`${API}/access-reviews/${id}`),

  // Export a document as PDF or DOCX. The token is in localStorage, not a cookie,
  // so the file is fetched here and handed back as a blob to save. A chosen
  // version is sent by its row id (`version_id`), because a version's label can
  // be empty and "" means the working copy; no versionId (or "") is the current
  // working copy and sends nothing. `unprintable` is how many distinct
  // characters the server's PDF fonts could not print (shown as "?"), 0 if none;
  // `missingDiagrams` how many distinct Mermaid diagrams print as a placeholder,
  // 0 if none. `signal` (an AbortSignal) cancels the request.
  exportDocument: async (docId, { format, versionId, diagrams, signal } = {}) => {
    const q = new URLSearchParams({ format })
    if (versionId !== undefined && versionId !== null && String(versionId) !== '') q.set('version_id', String(versionId))
    const url = `${API}/documents/${encodeURIComponent(docId)}/export?${q}`
    let res
    if (diagrams?.length) {
      // The pictures of the document's Mermaid diagrams, each a file part named
      // by its hash. No Content-Type: the browser sets the multipart boundary.
      const fd = new FormData()
      for (const { hash, blob } of diagrams) fd.append('diagram', blob, hash)
      const headers = getHeaders()
      delete headers['Content-Type']
      res = await safeFetch(url, { method: 'POST', headers, body: fd, signal })
    } else {
      res = await safeFetch(url, { headers: getHeaders(), signal })
    }
    checkAuth(res)
    if (!res.ok) {
      const body = await res.json().catch(() => ({}))
      throw apiErrorFrom(res, body)
    }
    const cd = res.headers.get('content-disposition') || ''
    const m = /filename="?([^";]+)"?/.exec(cd)
    const count = name => {
      const n = Number.parseInt(res.headers.get(name) || '', 10)
      return Number.isFinite(n) && n > 0 ? n : 0
    }
    return {
      blob: await res.blob(),
      filename: m ? m[1] : `${docId}.${format}`,
      unprintable: count('x-export-unprintable-characters'),
      missingDiagrams: count('x-export-missing-diagrams'),
    }
  },

  // The Mermaid diagrams an export of that version prints: [{hash, source}].
  getExportDiagrams: async (docId, { versionId, signal } = {}) => {
    const q = new URLSearchParams()
    if (versionId !== undefined && versionId !== null && String(versionId) !== '') q.set('version_id', String(versionId))
    const qs = q.toString()
    const res = await safeFetch(`${API}/documents/${encodeURIComponent(docId)}/export/diagrams${qs ? '?' + qs : ''}`, { headers: getHeaders(), signal })
    checkAuth(res)
    if (!res.ok) {
      const body = await res.json().catch(() => ({}))
      throw apiErrorFrom(res, body)
    }
    const body = await res.json()
    return Array.isArray(body?.diagrams) ? body.diagrams : []
  },

  // Versions & Diff
  getDocVersions: (docId) => fetchJSON(`${API}/documents/${encodeURIComponent(docId)}/versions`),
  getDocDiff: (docId, from, to) => fetchJSON(`${API}/documents/${encodeURIComponent(docId)}/diff?from=${from}&to=${to || 'HEAD'}`),

  // Audit
  getAuditProgrammes: () => fetchJSON(`${API}/audit/programmes`),
  getAuditProgramme: (id) => fetchJSON(`${API}/audit/programmes/${id}`),
  createAuditProgramme: (prog) => postJSON(`${API}/audit/programmes`, prog),
  updateAuditProgramme: (id, data) => putJSON(`${API}/audit/programmes/${id}`, data),
  deleteAuditProgramme: (id) => deleteJSON(`${API}/audit/programmes/${id}`),
  getAuditCalendar: (year) => fetchJSON(`${API}/audit/calendar?year=${year || new Date().getUTCFullYear()}`),
  // fetchRaw, not fetchJSON: the caller reads `.data` and `.total` off the
  // envelope, and fetchJSON unwraps `{data: [...]}` to a bare array — which
  // left the audit Findings tab and its four counters permanently at zero.
  getAuditFindingsPaginated: (params) => fetchRaw(`${API}/audit/findings?${new URLSearchParams(params || {})}`),
  listAuditFindings: (params) => fetchJSON(`${API}/audit/findings?${new URLSearchParams(params || {})}`),
  getAudits: (programmeId) => fetchJSON(`${API}/audits${programmeId ? '?programme_id=' + programmeId : ''}`),
  listAudits: (params) => fetchJSON(`${API}/audits?${new URLSearchParams(params || {})}`),
  createAudit: (audit) => postJSON(`${API}/audits`, audit),
  getAudit: (id) => fetchJSON(`${API}/audits/${id}`),
  updateAudit: (id, data) => putJSON(`${API}/audits/${id}`, data),
  updateAuditStatus: (id, status) => putJSON(`${API}/audits/${id}/status`, { status }),
  getAuditItems: (auditId) => fetchJSON(`${API}/audits/${auditId}/items`),
  createAuditItem: (auditId, data) => postJSON(`${API}/audits/${auditId}/items`, data),
  updateAuditItem: (id, data) => putJSON(`${API}/audit-items/${id}`, data),
  deleteAuditItem: (id) => deleteJSON(`${API}/audit-items/${id}`),
  getAuditFindings: (auditId) => fetchJSON(`${API}/audits/${auditId}/findings`),
  getAuditFinding: (id) => fetchJSON(`${API}/audit-findings/${id}`),
  addAuditFinding: (finding) => postJSON(`${API}/audit-findings`, finding),
  updateAuditFinding: (id, data) => putJSON(`${API}/audit-findings/${id}`, data),
  deleteAuditFinding: (id) => deleteJSON(`${API}/audit-findings/${id}`),

  // Legal Register
  getLegal: (status) => fetchJSON(`${API}/legal${status ? '?status=' + status : ''}`),
  createLegal: (item) => postJSON(`${API}/legal`, item),
  getLegalTaxonomy: () => fetchJSON(`${API}/legal/taxonomy`),
  getLegalItem: (id) => fetchJSON(`${API}/legal/${id}`),
  updateLegal: (id, data) => putJSON(`${API}/legal/${id}`, data),
  deleteLegal: (id) => deleteJSON(`${API}/legal/${id}`),

  // Incidents
  getIncidents: (status, severity, assignee) => fetchJSON(`${API}/incidents?${new URLSearchParams({ ...(status && { status }), ...(severity && { severity }), ...(assignee && { assignee }) })}`),
  createIncident: (incident) => postJSON(`${API}/incidents`, incident),
  getIncident: (id) => fetchJSON(`${API}/incidents/${id}`),
  updateIncident: (id, data) => putJSON(`${API}/incidents/${id}`, data),
  updateIncidentStatus: (id, status) => putJSON(`${API}/incidents/${id}/status`, { status }),
  updateIncidentProgress: (id, data) => putJSON(`${API}/incidents/${id}/progress`, data),
  deleteIncident: (id) => deleteJSON(`${API}/incidents/${id}`),
  getIncidentStats: () => fetchJSON(`${API}/incidents/stats`),

  // Corrective Actions
  getCorrectiveActions: (status, severity, assignee) => fetchJSON(`${API}/corrective-actions?${new URLSearchParams({ ...(status && { status }), ...(severity && { severity }), ...(assignee && { assignee }) })}`),
  listCorrectiveActionsLinked: (params) => fetchJSON(`${API}/corrective-actions?${new URLSearchParams(params || {})}`),
  createCorrectiveAction: (ca) => postJSON(`${API}/corrective-actions`, ca),
  getCorrectiveAction: (id) => fetchJSON(`${API}/corrective-actions/${id}`),
  updateCorrectiveAction: (id, data) => putJSON(`${API}/corrective-actions/${id}`, data),
  updateCorrectiveActionStatus: (id, status) => putJSON(`${API}/corrective-actions/${id}/status`, { status }),
  updateCorrectiveActionProgress: (id, data) => putJSON(`${API}/corrective-actions/${id}/progress`, data),
  deleteCorrectiveAction: (id) => deleteJSON(`${API}/corrective-actions/${id}`),
  getCorrectiveActionStats: () => fetchJSON(`${API}/corrective-actions/stats`),

  // Programs
  getPrograms: () => fetchJSON(`${API}/programs`),
  createProgram: (program) => postJSON(`${API}/programs`, program),
  getProgram: (id) => fetchJSON(`${API}/programs/${id}`),
  updateProgram: (id, data) => putJSON(`${API}/programs/${id}`, data),
  deleteProgram: (id) => deleteJSON(`${API}/programs/${id}`),

  // Objectives
  getObjectives: (programId, status) => fetchJSON(`${API}/objectives?${new URLSearchParams({ ...(programId && { program_id: programId }), ...(status && { status }) })}`),
  createObjective: (objective) => postJSON(`${API}/objectives`, objective),
  getObjective: (id) => fetchJSON(`${API}/objectives/${id}`),
  updateObjective: (id, data) => putJSON(`${API}/objectives/${id}`, data),
  deleteObjective: (id) => deleteJSON(`${API}/objectives/${id}`),
  archiveObjective: (id) => postJSON(`${API}/objectives/${id}/archive`),
  unarchiveObjective: (id) => postJSON(`${API}/objectives/${id}/unarchive`),

  // Checkins
  getCheckins: (objectiveId, limit, offset) => fetchJSON(`${API}/objectives/${objectiveId}/checkins?${new URLSearchParams({ ...(limit && { limit }), ...(offset && { offset }) })}`),
  createCheckin: (objectiveId, checkin) => postJSON(`${API}/objectives/${objectiveId}/checkins`, checkin),
  updateCheckin: (id, data) => putJSON(`${API}/checkins/${id}`, data),
  deleteCheckin: (id) => deleteJSON(`${API}/checkins/${id}`),

  // Evidence
  uploadEvidence: async (checkinId, file, title) => {
    const form = new FormData()
    form.append('file', file)
    if (title) form.append('title', title)
    const headers = {}
    const token = getApiToken()
    if (token) headers['Authorization'] = 'Bearer ' + token
    const res = await fetch(`${API}/checkins/${checkinId}/evidence`, {
      method: 'POST',
      headers,
      body: form,
    })
    if (!res.ok) throw new Error(`${res.status} ${res.statusText}`)
    return res.json()
  },
  getEvidence: (checkinId) => fetchJSON(`${API}/checkins/${checkinId}/evidence`),
  // Evidence download has two backends: S3 returns JSON {url} to redirect to;
  // the local (file) backend streams the file directly. Branch on Content-Type
  // so the local backend works instead of failing to parse bytes as JSON (#31).
  downloadEvidence: async (id) => {
    const res = await safeFetch(`${API}/evidence/${id}/download`, { headers: getHeaders() })
    checkAuth(res)
    if (!res.ok) {
      const e = new Error(`${res.status} ${res.statusText}`)
      e.status = res.status
      throw e
    }
    if ((res.headers.get('content-type') || '').includes('application/json')) {
      return await res.json() // S3 backend: { url, title, content_type }
    }
    // Local backend: the file itself — hand back a blob + filename to save.
    const cd = res.headers.get('content-disposition') || ''
    const m = /filename="?([^"]+)"?/.exec(cd)
    return { blob: await res.blob(), filename: m ? m[1] : `evidence-${id}` }
  },
  deleteEvidence: (id) => deleteJSON(`${API}/evidence/${id}`),

  // Overdue
  getOverdue: () => fetchJSON(`${API}/overdue`),
  createOverdueTasks: () => postJSON(`${API}/overdue/tasks`, {}),

  // Readings (periodic assessments)
  getRiskReadings: (id) => fetchJSON(`${API}/risks/${id}/readings`),
  createRiskReading: (id, data) => postJSON(`${API}/risks/${id}/readings`, data),
  getLegalReadings: (id) => fetchJSON(`${API}/legal/${id}/readings`),
  createLegalReading: (id, data) => postJSON(`${API}/legal/${id}/readings`, data),
  getAssetReadings: (id) => fetchJSON(`${API}/assets/${id}/readings`),
  createAssetReading: (id, data) => postJSON(`${API}/assets/${id}/readings`, data),
  getSupplierReadings: (id) => fetchJSON(`${API}/suppliers/${id}/readings`),
  createSupplierReading: (id, data) => postJSON(`${API}/suppliers/${id}/readings`, data),
  getSystemReadings: (id) => fetchJSON(`${API}/systems/${id}/readings`),
  createSystemReading: (id, data) => postJSON(`${API}/systems/${id}/readings`, data),

  // Supplier reviews (periodic supplier assessments)
  getSupplierReviews: (id) => fetchJSON(`${API}/suppliers/${id}/reviews`),
  createSupplierReview: (id, data) => postJSON(`${API}/suppliers/${id}/reviews`, data),

  // Asset reviews (periodic asset assessments)
  getAssetReviews: (id) => fetchJSON(`${API}/assets/${id}/reviews`),
  createAssetReview: (id, data) => postJSON(`${API}/assets/${id}/reviews`, data),

  // Universal search (for linking)
  search: (q) => fetchJSON(`${API}/search?q=${encodeURIComponent(q || '')}`),

  // Entity cross-references
  getReferences: (type, id) => fetchJSON(`${API}/references?type=${encodeURIComponent(type)}&id=${encodeURIComponent(id)}`),
  createReference: (ref) => postJSON(`${API}/references`, ref),
  deleteReference: (id) => deleteJSON(`${API}/references/${id}`),
  // External evidence links on register records (suppliers so far)
  getExternalLinks: (type, id) => fetchJSON(`${API}/external-links?type=${encodeURIComponent(type)}&id=${encodeURIComponent(id)}`),
  createExternalLink: (body) => postJSON(`${API}/external-links`, body),
  updateExternalLink: (id, body) => putJSON(`${API}/external-links/${id}`, body),
  verifyExternalLink: (id) => postJSON(`${API}/external-links/${id}/verify`, {}),
  deleteExternalLink: (id) => deleteJSON(`${API}/external-links/${id}`),

  // Personal Access Tokens (self-service)
  getMyAPIKeys: () => fetchJSON(`${API}/auth/api-keys`),
  createMyAPIKey: (data) => postJSON(`${API}/auth/api-keys`, data),
  revokeMyAPIKey: (id) => deleteJSON(`${API}/auth/api-keys/${id}`),

  // Auth
  login,
  logout: () => postJSON(`${API}/auth/logout`, {}),
  refresh: async () => {
    const res = await fetch(`${API}/auth/refresh`, {
      method: 'POST',
      headers: getHeaders(),
    })
    if (!res.ok) throw new Error('refresh failed')
    const data = await res.json()
    setApiToken(data.token)
    return data
  },

  // OIDC
  getOIDCProviders: (orgSlug) => fetchJSON(`${API}/auth/oidc/providers?org=${encodeURIComponent(orgSlug)}`),

  // Linking single sign-on to the signed-in account (Settings)
  oidcLinkBegin: (provider) => postJSON(`${API}/auth/oidc/link`, { provider }),
  oidcLinkComplete: (code) => postJSON(`${API}/auth/oidc/link/complete`, { code }),
  listIdentities: () => fetchJSON(`${API}/auth/identities`),
  unlinkIdentity: (id) => deleteJSON(`${API}/auth/identities/${id}`),

  // Passkeys
  passkeyLoginBegin: (email) => postJSON(`${API}/auth/passkey/login/begin`, { email }),
  passkeyLoginComplete: (email, data) => {
    return postJSON(`${API}/auth/passkey/login/complete?email=${encodeURIComponent(email)}`, data)
  },
  passkeyRegisterBegin: () => postJSON(`${API}/auth/passkey/register/begin`, {}),
  passkeyRegisterComplete: (data) => postJSON(`${API}/auth/passkey/register/complete`, data),
  listPasskeys: () => fetchJSON(`${API}/auth/passkeys`),
  deletePasskey: (id) => deleteJSON(`${API}/auth/passkeys/${id}`),
  renamePasskey: (id, name) => putJSON(`${API}/auth/passkeys/${id}`, { name }),
}

export default api
