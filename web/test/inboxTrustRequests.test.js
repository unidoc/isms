// The Inbox "Trust requests" tab (#527): for managers and admins only, with the
// open requests, their count, and a link to the Trust Center Requests tab
// filtered to the visitor.
import test from 'node:test'
import assert from 'node:assert/strict'
// FIRST, before any import that reaches vue: see support/renderSfc.js.
import { compileSfc } from './support/renderSfc.js'
import { renderRouted } from './support/renderRouted.js'

const Inbox = await compileSfc(new URL('../src/views/Inbox.vue', import.meta.url).pathname, { stubChildren: true })

const store = new Map()
globalThis.localStorage = {
  getItem: k => (store.has(k) ? store.get(k) : null),
  setItem: (k, v) => store.set(k, String(v)),
  removeItem: k => store.delete(k),
}
globalThis.location = { origin: 'https://isms.test', hostname: 'isms.test', pathname: '/inbox', search: '', hash: '' }
const json = (status, body) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

const request = (id, extra = {}) => ({
  id, created_at: 1760000000 + id, reason: 'auditor', message: 'ignored here',
  visitor: { id: 40 + id, email: `v${id}@auditco.test`, name: 'Ada', company: 'Audit Co', blocked: false },
  items: [{ id: id * 10, item_id: 'p', kind: 'document', title: `Doc ${id}`, status: 'pending' }, { id: id * 10 + 1, item_id: 'q', kind: 'document', title: 'Done', status: 'approved' }],
  ...extra,
})

function stub(role, requests = [request(1), request(2)]) {
  const st = { calls: [] }
  globalThis.fetch = async (url) => {
    const u = new URL(String(url), 'http://x')
    const path = u.pathname.replace(/^.*\/api\/v1/, '')
    st.calls.push({ path, q: Object.fromEntries(u.searchParams) })
    if (path === '/me') return json(200, { role, email: 'me@acme.test' })
    if (path === '/trust-center/requests') return role === 'admin' || role === 'manager' ? json(200, { requests, next_before: null }) : json(403, { message: 'forbidden' })
    if (path === '/users') return json(200, [])
    if (path === '/suggestions') return json(200, [])
    return json(200, { data: [] })
  }
  return st
}
const flush = () => new Promise(r => setTimeout(r, 60))
const settled = h => h.includes('data-testid="active-tab"')
const tabs = host => [...host.querySelectorAll('button')].map(b => b.textContent.replaceAll(/\s+/g, ' ').trim()).filter(Boolean)
const trustTab = host => [...host.querySelectorAll('button')].find(b => b.textContent.includes('Trust requests'))

test('a manager and an admin see the tab with the number of open requests, and ask for the open ones only', async () => {
  for (const role of ['manager', 'admin']) {
    const st = stub(role)
    let label, asked
    await renderRouted(Inbox, { ready: settled, interact: async (host) => {
      await flush()
      label = trustTab(host) && trustTab(host).textContent.replaceAll(/\s+/g, ' ').trim()
      asked = st.calls.filter(c => c.path === '/trust-center/requests')
    } })
    assert.equal(label, 'Trust requests 2', role)
    assert.equal(asked.length, 1)
    assert.equal(asked[0].q.status, 'open')
  }
})

test('contributors and readers get no tab and never ask for requests', async () => {
  for (const role of ['contributor', 'reader']) {
    const st = stub(role)
    let found
    await renderRouted(Inbox, { ready: settled, interact: async (host) => { await flush(); found = trustTab(host) } })
    assert.equal(found, undefined, role)
    assert.equal(st.calls.filter(c => c.path === '/trust-center/requests').length, 0, role)
  }
})

test('the tab lists each request: visitor email and company, reason, the pending item titles only, a link to the Requests tab for that visitor', async () => {
  stub('manager')
  let html
  await renderRouted(Inbox, { ready: settled, interact: async (host) => {
    await flush()
    trustTab(host).click()
    await flush()
    html = host.innerHTML
    const doc = new window.DOMParser().parseFromString(html, 'text/html')
    const rows = [...doc.querySelectorAll('[data-testid="trust-requests"] > a')]
    assert.equal(rows.length, 2)
    const r1 = rows.find(r => r.getAttribute('data-testid') === 'trust-request-1')
    assert.ok(r1.textContent.includes('v1@auditco.test · Audit Co'), r1.textContent)
    assert.ok(r1.textContent.includes('Auditor'))
    assert.ok(r1.textContent.includes('Asking for: Doc 1') && !r1.textContent.includes('Done'), r1.textContent)
    assert.ok(/\/trust-center\?tab=requests&visitor_id=41$/.test(r1.getAttribute('href')), r1.getAttribute('href'))
    assert.ok(!r1.textContent.includes('ignored here'), 'the visitor message stays out of the list')
  } })
  assert.ok(html)
})

test('no open requests: the empty state', async () => {
  stub('manager', [])
  await renderRouted(Inbox, { ready: settled, interact: async (host) => {
    await flush()
    trustTab(host).click()
    await flush()
    assert.ok(host.querySelector('[data-testid="trust-requests-empty"]').textContent.includes('No open trust center access requests.'))
    assert.ok(!trustTab(host).textContent.match(/\d/), 'no count badge at zero')
  } })
})

// A non-manager who opens the tab's URL lands on the first tab once the role is known.
async function mountAt(path, role, interact) {
  stub(role)
  const { createApp, h } = await import('vue')
  globalThis.history ??= window.history
  const { createRouter, createMemoryHistory } = await import('vue-router')
  const { i18n } = await import('../src/i18n.js')
  const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/inbox/:tab?', component: { render: () => null } }] })
  await router.push(path)
  await router.isReady()
  const app = createApp({ render: () => h(Inbox) })
  app.use(router).use(i18n)
  const host = document.createElement('div')
  document.body.appendChild(host)
  app.mount(host)
  await flush()
  await flush()
  const out = await interact(host)
  app.unmount()
  host.remove()
  return out
}

test('on the tab URL: a reader falls back to Comments, a manager stays on Trust requests', async () => {
  const active = host => host.querySelector('[data-testid="active-tab"]').textContent.trim()
  assert.ok((await mountAt('/inbox/trust_requests', 'reader', active)).startsWith('Comments'))
  assert.ok((await mountAt('/inbox/trust_requests', 'manager', active)).startsWith('Trust requests'))
})

test('the tab can also be asked for as ?tab=: a manager ends on it once the role resolves, a contributor falls back to Comments', async () => {
  const active = host => host.querySelector('[data-testid="active-tab"]').textContent.trim()
  assert.ok((await mountAt('/inbox?tab=trust_requests', 'admin', active)).startsWith('Trust requests'))
  assert.ok((await mountAt('/inbox?tab=trust_requests', 'manager', active)).startsWith('Trust requests'))
  assert.ok((await mountAt('/inbox?tab=trust_requests', 'contributor', active)).startsWith('Comments'))
})

test('the subtitle counts the open trust requests for a manager and not for anyone else', async () => {
  const sub = host => host.querySelector('p.text-sm.text-slate-500').textContent.trim()
  assert.equal(await mountAt('/inbox', 'manager', sub), '2 action items requiring attention')
  assert.equal(await mountAt('/inbox', 'admin', sub), '2 action items requiring attention')
  assert.equal(await mountAt('/inbox', 'reader', sub), '0 action items requiring attention')
})
