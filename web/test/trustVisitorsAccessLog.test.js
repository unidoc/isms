// The Visitors tab's History and Erase actions (#526) and Access action (#527).
import test from 'node:test'
import assert from 'node:assert/strict'
// FIRST, before any import that reaches vue: see support/renderSfc.js.
import { compileSfc } from './support/renderSfc.js'
import { renderRouted } from './support/renderRouted.js'
import { useConfirm } from '../src/composables/useConfirm.js'

const Section = await compileSfc(new URL('../src/components/trust/TrustVisitorsSection.vue', import.meta.url).pathname, { stubChildren: true })

const store = new Map()
globalThis.localStorage = {
  getItem: k => (store.has(k) ? store.get(k) : null),
  setItem: (k, v) => store.set(k, String(v)),
  removeItem: k => store.delete(k),
}
const json = (status, body) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
const visitor = (id, extra = {}) => ({
  id, email: `v${id}@auditco.test`, name: `Name ${id}`, company: `Co ${id}`, verified_at: 1, first_seen: 1, last_seen: 2,
  blocked: false, blocked_at: null, blocked_by: null, active_sessions: 1, ...extra,
})

function stub({ list = [visitor(1), visitor(2, { blocked: true })], erase = () => new Response(null, { status: 204 }) } = {}) {
  const st = { calls: [], list }
  globalThis.fetch = async (url, opts = {}) => {
    const method = opts.method || 'GET'
    const path = String(url).replace(/^.*\/api\/v1/, '')
    st.calls.push({ method, path })
    if (method === 'GET' && path === '/trust-center/visitors') return json(200, st.list)
    const m = path.match(/^\/trust-center\/visitors\/(\d+)$/)
    if (method === 'DELETE' && m) {
      const r = erase()
      if (r.status === 204) st.list = st.list.filter(v => v.id !== +m[1])
      return r
    }
    return json(404, {})
  }
  return st
}
const ready = h => ['data-trust="visitors-empty"', 'data-trust-visitor='].some(m => h.includes(m))
const row = (host, email) => host.querySelector(`[data-trust-visitor="${email}"]`)
const flush = () => new Promise(r => setTimeout(r, 40))
const deletes = st => st.calls.filter(c => c.method === 'DELETE')

// Answers the confirmation dialog the click opened, and returns what it asked.
async function answer(yes) {
  const c = useConfirm()
  await flush()
  assert.equal(c.visible.value, true, 'the confirmation opened')
  const text = c.message.value
  if (yes) c.onConfirm(); else c.onCancel()
  await flush()
  return text
}

test('History opens the Access log tab for that visitor, keeping other query keys', async () => {
  stub()
  let query
  await renderRouted(Section, { query: { foo: 'bar' }, ready, interact: async (host, _s, router) => {
    row(host, 'v1@auditco.test').querySelector('[data-trust=history]').click()
    await flush()
    query = { ...router.currentRoute.value.query }
  } })
  assert.deepEqual(query, { foo: 'bar', tab: 'access', visitor_id: '1' })
})

test('Erase asks first, says what is deleted and kept, and only then sends DELETE and reloads the list', async () => {
  const st = stub()
  let text, html
  html = await renderRouted(Section, { ready, interact: async (host, settle) => {
    row(host, 'v1@auditco.test').querySelector('[data-trust=erase]').click()
    text = await answer(true)
    await settle(h => !h.includes('v1@auditco.test'))
  } })
  assert.equal(text, 'Erase v1@auditco.test? Their name, company, sign-in links, sessions and NDA acceptances are deleted. Their access log entries are kept without the IP address. This cannot be undone.')
  assert.deepEqual(deletes(st), [{ method: 'DELETE', path: '/trust-center/visitors/1' }])
  assert.equal(st.calls.filter(c => c.method === 'GET').length, 2, 'the list was read again')
  assert.ok(!html.includes('v1@auditco.test') && html.includes('v2@auditco.test'))
})

test('Erasing a blocked visitor adds the warning that the block goes too', async () => {
  const st = stub()
  let text
  await renderRouted(Section, { ready, interact: async (host) => {
    row(host, 'v2@auditco.test').querySelector('[data-trust=erase]').click()
    text = await answer(true)
  } })
  assert.ok(text.endsWith('They are blocked: erasing removes the block too, so they could sign in again with this address.'), text)
  assert.equal(deletes(st).length, 1)
})

test('Cancelling the confirmation sends no request', async () => {
  const st = stub()
  await renderRouted(Section, { ready, interact: async (host) => {
    row(host, 'v1@auditco.test').querySelector('[data-trust=erase]').click()
    await answer(false)
  } })
  assert.equal(deletes(st).length, 0)
  assert.equal(st.calls.filter(c => c.method === 'GET').length, 1)
})

test('a failed erase shows the action error and keeps the row', async () => {
  stub({ erase: () => json(500, { message: 'boom' }) })
  const html = await renderRouted(Section, { ready, interact: async (host, settle) => {
    row(host, 'v1@auditco.test').querySelector('[data-trust=erase]').click()
    await answer(true)
    await settle(h => h.includes('data-trust="visitor-action-error"'))
  } })
  assert.ok(html.includes('data-trust="visitor-action-error"') && html.includes('v1@auditco.test'))
})

test('Erase is red and comes after Block/Unblock', async () => {
  stub()
  const html = await renderRouted(Section, { ready })
  const doc = new window.DOMParser().parseFromString(html, 'text/html')
  const btns = [...doc.querySelectorAll('[data-trust-visitor="v1@auditco.test"] button')].map(b => b.getAttribute('data-trust'))
  assert.deepEqual(btns, ['revoke', 'access-grants', 'history', 'block', 'erase'])
  assert.ok(doc.querySelector('[data-trust=erase]').className.includes('text-red-400'))
})

test('Access opens the Requests tab for that visitor, keeping other query keys', async () => {
  stub()
  let query
  await renderRouted(Section, { query: { foo: 'bar' }, ready, interact: async (host, _s, router) => {
    row(host, 'v1@auditco.test').querySelector('[data-trust=access-grants]').click()
    await flush()
    query = { ...router.currentRoute.value.query }
  } })
  assert.deepEqual(query, { foo: 'bar', tab: 'requests', visitor_id: '1' })
})
