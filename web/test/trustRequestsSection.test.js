// The Requests tab of the trust center manager screen (#527): the open/all and
// visitor filters, paging, deciding each pending item, the 90-day default, revoking
// a grant, and the end date read as the day before the stored end instant.
process.env.TZ = 'UTC'
import test from 'node:test'
import assert from 'node:assert/strict'
// FIRST, before any import that reaches vue: see support/renderSfc.js.
import { compileSfc } from './support/renderSfc.js'
import { renderRouted } from './support/renderRouted.js'
import { useConfirm } from '../src/composables/useConfirm.js'

const Section = await compileSfc(new URL('../src/components/trust/TrustRequestsSection.vue', import.meta.url).pathname, { stubChildren: true })

const store = new Map()
globalThis.localStorage = {
  getItem: k => (store.has(k) ? store.get(k) : null),
  setItem: (k, v) => store.set(k, String(v)),
  removeItem: k => store.delete(k),
}
const json = (status, body) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
const DAY = 86400

const item = (id, title, status = 'pending', extra = {}) => ({
  id, item_id: `pub-${id}`, kind: 'document', title, status, expires_at: null, decided_by: null, decided_at: null, revoked_by: null, revoked_at: null, ...extra,
})
const req = (id, items, extra = {}) => ({
  id, created_at: 1760000000 + id, reason: 'auditor', message: '', status: 'pending',
  visitor: { id: 7, email: `v${id}@auditco.test`, name: 'Ada', company: 'Audit Co', blocked: false }, items, ...extra,
})

// `list(query)` answers GET /requests; `decide(id, body)` and `revoke(id)` answer the writes.
function stub({ list = () => ({ requests: [req(1, [item(11, 'Pen test'), item(12, 'SOC 2')])], next_before: null }), decide = null, revoke = null } = {}) {
  const st = { calls: [] }
  globalThis.fetch = async (url, opts = {}) => {
    const u = new URL(String(url), 'http://x')
    const path = u.pathname.replace(/^.*\/api\/v1/, '')
    const method = opts.method || 'GET'
    const body = opts.body ? JSON.parse(opts.body) : undefined
    st.calls.push({ method, path, q: Object.fromEntries(u.searchParams), body })
    if (method === 'GET' && path === '/trust-center/requests') return json(200, list(Object.fromEntries(u.searchParams)))
    let m = path.match(/^\/trust-center\/requests\/(\d+)\/decide$/)
    if (method === 'POST' && m && decide) return decide(+m[1], body)
    m = path.match(/^\/trust-center\/requests\/items\/(\d+)\/revoke$/)
    if (method === 'POST' && m && revoke) return revoke(+m[1])
    return json(404, {})
  }
  return st
}
const ready = h => ['data-trust="requests-empty"', 'data-trust="requests-error"', 'data-trust-request='].some(m => h.includes(m))
const flush = () => new Promise(r => setTimeout(r, 40))
const mount = (opts = {}) => renderRouted(Section, { ready, ...opts })
const norm = h => h.replaceAll(/<!--[\s\S]*?-->/g, '').replaceAll(/\s+/g, ' ')
const dom = html => new window.DOMParser().parseFromString(html, 'text/html')
const card = (host, id) => host.querySelector(`[data-trust-request="${id}"]`)
const it = (host, id) => host.querySelector(`[data-trust-item="${id}"]`)
const click = el => el.click()
const tick = (el, on) => { el.checked = on; el.dispatchEvent(new window.Event('change', { bubbles: true })) }
const setDate = (el, v) => { el.value = v; el.dispatchEvent(new window.Event('input', { bubbles: true })) }
const decides = st => st.calls.filter(c => c.method === 'POST' && c.path.endsWith('/decide'))
async function answer(yes) {
  const c = useConfirm()
  await flush()
  assert.equal(c.visible.value, true, 'the confirmation opened')
  const text = c.message.value
  if (yes) c.onConfirm(); else c.onCancel()
  await flush()
  return text
}
const today90 = () => new Date(Date.now() + 90 * DAY * 1000).toISOString().slice(0, 10)

test('the first read asks for the open requests, newest first as the server sends them; a card shows who, why, when and the items', async () => {
  const st = stub({ list: () => ({ requests: [req(2, [item(21, 'Pen test')], { message: 'line one\nline two', visitor: { id: 7, email: 'ada@auditco.test', name: 'Ada', company: 'Audit Co', blocked: true } }), req(1, [item(11, 'SOC 2')])], next_before: null }) })
  const host = dom(await mount())
  assert.deepEqual(st.calls[0].q, { status: 'open', limit: '50' })
  assert.deepEqual([...host.querySelectorAll('[data-trust="request"]')].map(c => c.getAttribute('data-trust-request')), ['2', '1'])
  const c = card(host, 2)
  assert.equal(c.querySelector('[data-trust="r-email"]').textContent, 'ada@auditco.test')
  assert.equal(c.querySelector('[data-trust="r-who"]').textContent, 'Ada \u00b7 Audit Co')
  assert.equal(c.querySelector('[data-trust="r-reason"]').textContent, 'Auditor')
  assert.ok(c.querySelector('[data-trust="r-blocked"]'))
  assert.equal(card(host, 1).querySelector('[data-trust="r-blocked"]'), null)
  const msg = c.querySelector('[data-trust="r-message"]')
  assert.equal(msg.textContent, 'line one\nline two')
  assert.ok(msg.className.includes('whitespace-pre-line'))
  assert.equal(card(host, 1).querySelector('[data-trust="r-message"]'), null, 'no message, no block')
  const fmt = sec => new Intl.DateTimeFormat('en-GB', { dateStyle: 'medium', timeStyle: 'short' }).format(new Date(sec * 1000))
  assert.equal(c.querySelector('[data-trust="r-created"]').textContent, fmt(1760000002))
})

test('what visitors typed is text, never markup', async () => {
  stub({ list: () => ({ requests: [req(1, [item(11, '<b>x</b>')], { message: '<img src=x onerror=alert(1)>', visitor: { id: 7, email: 'a@b.test', name: '<i>n</i>', company: '<u>c</u>', blocked: false } })], next_before: null }) })
  const html = await mount()
  const host = dom(html)
  assert.equal(host.querySelector('[data-trust="request"] img, [data-trust="request"] b, [data-trust="request"] i, [data-trust="request"] u'), null)
  assert.ok(norm(html).includes('&lt;img src=x'))
})

test('empty states: no open requests, none at all, none for the visitor', async () => {
  stub({ list: () => ({ requests: [], next_before: null }) })
  assert.ok(norm(await mount()).includes('No open access requests.'))
  stub({ list: () => ({ requests: [], next_before: null }) })
  assert.ok(norm(await mount({ interact: async (host) => { click(host.querySelector('[data-trust-filter="all"]')); await flush() } })).includes('No access requests yet.'))
  stub({ list: () => ({ requests: [], next_before: null }) })
  assert.ok(norm(await mount({ query: { visitor_id: '9' } })).includes('This visitor has no access requests.'))
})

test('Open is the default; All asks for every request; switching starts again from the first page', async () => {
  const st = stub()
  const html = await mount({ interact: async (host) => {
    assert.equal(host.querySelector('[data-trust-filter="open"]').getAttribute('aria-pressed'), 'true')
    click(host.querySelector('[data-trust-filter="all"]')); await flush()
    click(host.querySelector('[data-trust-filter="open"]')); await flush()
  } })
  assert.ok(html)
  assert.deepEqual(st.calls.map(c => c.q.status), ['open', 'all', 'open'])
  assert.ok(st.calls.every(c => c.q.before === undefined))
})

test('visitor_id in the route filters the request and shows a chip with the email; the x clears it', async () => {
  const st = stub()
  let query
  await mount({ query: { tab: 'requests', visitor_id: '7' }, interact: async (host, _s, router) => {
    assert.equal(st.calls[0].q.visitor_id, '7')
    const chip = host.querySelector('[data-trust="requests-visitor-chip"]')
    assert.ok(chip.textContent.includes('Visitor: v1@auditco.test'), chip.textContent)
    click(host.querySelector('[data-trust="requests-visitor-clear"]')); await flush()
    query = { ...router.currentRoute.value.query }
    assert.equal(host.querySelector('[data-trust="requests-visitor-chip"]'), null)
  } })
  assert.deepEqual(query, { tab: 'requests' })
  assert.equal(st.calls.at(-1).q.visitor_id, undefined, 'read again without the filter')
})

test('an invalid visitor_id is ignored', async () => {
  const st = stub()
  await mount({ query: { visitor_id: 'abc' } })
  assert.equal(st.calls[0].q.visitor_id, undefined)
})

test('Load more sends next_before, appends, and goes away on the last page', async () => {
  const st = stub({ list: q => (q.before ? { requests: [req(1, [item(11, 'B')])], next_before: null } : { requests: [req(3, [item(31, 'A')]), req(2, [item(21, 'A2')])], next_before: 2 }) })
  const html = await mount({ interact: async (host) => {
    click(host.querySelector('[data-trust="requests-more"]')); await flush()
  } })
  assert.equal(st.calls[1].q.before, '2')
  assert.deepEqual([...dom(html).querySelectorAll('[data-trust="request"]')].map(c => c.getAttribute('data-trust-request')), ['3', '2', '1'])
  assert.ok(!html.includes('data-trust="requests-more"'))
})

test('a failed load shows an error with Retry, and Retry reads again', async () => {
  let n = 0
  const st = stub({ list: () => (++n === 1 ? { requests: undefined } : { requests: [req(1, [item(11, 'A')])], next_before: null }) })
  globalThis.fetch = (f => async (u, o) => (n === 0 && String(u).includes('/requests') ? (n++, json(500, { message: 'boom' })) : f(u, o)))(globalThis.fetch)
  const html = await mount({ ready: h => h.includes('requests-error') || h.includes('data-trust-request='), interact: async (host) => {
    assert.ok(host.querySelector('[data-trust="requests-error"]'))
    click(host.querySelector('[data-trust="requests-retry"]')); await flush()
  } })
  assert.ok(html.includes('data-trust-request="1"'))
  assert.ok(st.calls.length >= 1)
})

test('a pending item offers Approve, Deny and Undecided (Undecided chosen); Approve shows an end date of today + 90 days (UTC) and a No end date box', async () => {
  stub()
  await mount({ interact: async (host) => {
    const p = it(host, 11)
    assert.equal(p.querySelector('[data-trust="choice-none"]').checked, true)
    assert.ok(p.querySelector('[data-trust="choice-approve"]') && p.querySelector('[data-trust="choice-deny"]'))
    assert.equal(p.querySelector('[data-trust="end-date"]'), null, 'no date until Approve')
    tick(p.querySelector('[data-trust="choice-approve"]'), true); await flush()
    assert.equal(p.querySelector('[data-trust="end-date"]').value, today90())
    assert.equal(p.querySelector('[data-trust="no-end-date"]').checked, false)
    tick(p.querySelector('[data-trust="no-end-date"]'), true); await flush()
    assert.equal(p.querySelector('[data-trust="end-date"]').disabled, true, 'No end date clears and disables the date')
  } })
})

test('Save decisions sends one call with the approved item (date), an approved item with no end date (null) and a denied one', async () => {
  const st = stub({
    list: () => ({ requests: [req(1, [item(11, 'A'), item(12, 'B'), item(13, 'C'), item(14, 'Skipped')])], next_before: null }),
    decide: (id) => json(200, req(id, [item(11, 'A', 'approved', { expires_at: Date.UTC(2027, 1, 1) / 1000, decided_by: 'mgr@acme.test', decided_at: 1760009999 }), item(12, 'B', 'approved'), item(13, 'C', 'denied'), item(14, 'Skipped')])),
  })
  const html = await mount({ interact: async (host) => {
    tick(it(host, 11).querySelector('[data-trust="choice-approve"]'), true); await flush()
    setDate(it(host, 11).querySelector('[data-trust="end-date"]'), '2027-01-31'); await flush()
    tick(it(host, 12).querySelector('[data-trust="choice-approve"]'), true); await flush()
    tick(it(host, 12).querySelector('[data-trust="no-end-date"]'), true); await flush()
    tick(it(host, 13).querySelector('[data-trust="choice-deny"]'), true); await flush()
    click(card(host, 1).querySelector('[data-trust="save-decisions"]')); await flush()
  } })
  assert.equal(decides(st).length, 1)
  assert.deepEqual(decides(st)[0].body, { decisions: [
    { item: 11, decision: 'approve', expires_on: '2027-01-31' },
    { item: 12, decision: 'approve', expires_on: null },
    { item: 13, decision: 'deny' },
  ] })
  assert.equal(decides(st)[0].path, '/trust-center/requests/1/decide')
  const host = dom(html)
  // The answer replaces the card: approved until the day before the end instant, no end date, denied.
  assert.equal(it(host, 11).querySelector('[data-trust="r-approved"]').textContent.trim(), 'Approved until 31 Jan 2027')
  assert.equal(it(host, 12).querySelector('[data-trust="r-approved"]').textContent.trim(), 'Approved, no end date')
  assert.equal(it(host, 13).querySelector('[data-trust="r-status"]').textContent.trim(), 'Denied')
})

test('Save with nothing chosen, or Approve with no date, sends nothing and says why', async () => {
  const st = stub()
  await mount({ interact: async (host) => {
    click(card(host, 1).querySelector('[data-trust="save-decisions"]')); await flush()
    assert.equal(card(host, 1).querySelector('[data-trust="r-error"]').textContent.trim(), 'Choose Approve or Deny for at least one item.')
    tick(it(host, 11).querySelector('[data-trust="choice-approve"]'), true); await flush()
    setDate(it(host, 11).querySelector('[data-trust="end-date"]'), ''); await flush()
    click(card(host, 1).querySelector('[data-trust="save-decisions"]')); await flush()
    assert.equal(card(host, 1).querySelector('[data-trust="r-error"]').textContent.trim(), 'Enter the last day of access or choose No end date.')
  } })
  assert.equal(decides(st).length, 0)
})

test('an unavailable item offers only Deny and says it is no longer available', async () => {
  const st = stub({
    list: () => ({ requests: [req(1, [item(11, 'Gone', 'unavailable')])], next_before: null }),
    decide: id => json(200, req(id, [item(11, 'Gone', 'denied')])),
  })
  await mount({ interact: async (host) => {
    const p = it(host, 11)
    assert.equal(p.querySelector('[data-trust="choice-approve"]'), null)
    assert.ok(p.querySelector('[data-trust="choice-deny"]'))
    assert.ok(p.querySelector('[data-trust="r-unavailable"]').textContent.includes('No longer available. It can only be denied.'))
    tick(p.querySelector('[data-trust="choice-deny"]'), true); await flush()
    click(card(host, 1).querySelector('[data-trust="save-decisions"]')); await flush()
  } })
  assert.deepEqual(decides(st)[0].body, { decisions: [{ item: 11, decision: 'deny' }] })
})

test('a failed save shows the translated error on that request; a 409 reads the list again', async () => {
  const st = stub({ decide: () => json(409, { message: 'x', code: 'trust_request_item_not_pending' }) })
  await mount({ interact: async (host) => {
    tick(it(host, 11).querySelector('[data-trust="choice-deny"]'), true); await flush()
    click(card(host, 1).querySelector('[data-trust="save-decisions"]')); await flush()
    assert.ok(card(host, 1).querySelector('[data-trust="r-error"]').textContent.includes('this item was already decided'), card(host, 1).textContent)
  } })
  assert.equal(st.calls.filter(c => c.method === 'GET').length, 2)
})

test('approved items show "until <last day>" = expires_at minus one day, or "No end date", with who and when in the tooltip; other states are labels', async () => {
  // The end instant is 00:00 UTC of 1 Mar 2027: the last day is 28 Feb.
  stub({ list: () => ({ requests: [req(1, [
    item(11, 'A', 'approved', { expires_at: Date.UTC(2027, 2, 1) / 1000, decided_by: 'mgr@acme.test', decided_at: 1760009999 }),
    item(12, 'B', 'approved'),
    item(13, 'C', 'denied'), item(14, 'D', 'expired'), item(15, 'E', 'revoked', { revoked_by: 'mgr2@acme.test', revoked_at: 1760009999 }),
  ])], next_before: null }) })
  const host = dom(await mount())
  const a = it(host, 11).querySelector('[data-trust="r-approved"]')
  assert.equal(a.textContent.trim(), 'Approved until 28 Feb 2027')
  assert.ok(a.getAttribute('title').startsWith('Decided by mgr@acme.test'), a.getAttribute('title'))
  assert.equal(it(host, 12).querySelector('[data-trust="r-approved"]').textContent.trim(), 'Approved, no end date')
  assert.equal(it(host, 13).querySelector('[data-trust="r-status"]').textContent.trim(), 'Denied')
  assert.equal(it(host, 14).querySelector('[data-trust="r-status"]').textContent.trim(), 'Expired')
  assert.equal(it(host, 15).querySelector('[data-trust="r-status"]').textContent.trim(), 'Revoked')
  assert.ok(it(host, 15).querySelector('[data-trust="r-status"]').getAttribute('title').startsWith('Revoked by mgr2@acme.test'))
  assert.equal(it(host, 13).querySelector('[data-trust="revoke-grant"]'), null, 'only an approved item can be revoked')
  assert.ok(it(host, 11).querySelector('[data-trust="revoke-grant"]'))
  assert.equal(card(host, 1).querySelector('[data-trust="save-decisions"]'), null, 'nothing pending, nothing to save')
})

test('Revoke asks first, names the item and the visitor, and only then sends the revoke and shows the item as revoked', async () => {
  const st = stub({
    list: () => ({ requests: [req(1, [item(11, 'Pen test', 'approved')])], next_before: null }),
    revoke: id => json(200, item(id, 'Pen test', 'revoked', { revoked_by: 'mgr@acme.test', revoked_at: 1760009999 })),
  })
  let text, html
  html = await mount({ interact: async (host) => {
    click(it(host, 11).querySelector('[data-trust="revoke-grant"]'))
    text = await answer(true)
    await flush()
  } })
  assert.equal(text, 'Revoke access to Pen test for v1@auditco.test? They lose access immediately.')
  const revokes = st.calls.filter(c => c.method === 'POST' && c.path.endsWith('/revoke'))
  assert.equal(revokes.length, 1)
  assert.equal(revokes[0].path, '/trust-center/requests/items/11/revoke')
  assert.equal(it(dom(html), 11).querySelector('[data-trust="r-status"]').textContent.trim(), 'Revoked')
})

test('cancelling the Revoke confirmation sends nothing; a 409 on revoke shows the error', async () => {
  const st = stub({ list: () => ({ requests: [req(1, [item(11, 'Pen test', 'approved')])], next_before: null }), revoke: () => json(409, { message: 'x', code: 'trust_grant_not_active' }) })
  await mount({ interact: async (host) => {
    click(it(host, 11).querySelector('[data-trust="revoke-grant"]'))
    await answer(false)
    assert.equal(st.calls.filter(c => c.path.endsWith('/revoke')).length, 0)
    click(it(host, 11).querySelector('[data-trust="revoke-grant"]'))
    await answer(true)
    await flush()
    assert.ok(card(host, 1).querySelector('[data-trust="r-error"]').textContent.includes('this access is not active'), card(host, 1).textContent)
  } })
})

test('every button is type=button', async () => {
  stub({ list: () => ({ requests: [req(1, [item(11, 'A'), item(12, 'B', 'approved')])], next_before: 1 }) })
  const host = dom(await mount())
  for (const b of host.querySelectorAll('button')) assert.equal(b.getAttribute('type'), 'button', b.outerHTML)
})
