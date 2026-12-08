// The Access log tab of the trust center manager screen (#526).
import test from 'node:test'
import assert from 'node:assert/strict'
// FIRST, before any import that reaches vue: see support/renderSfc.js.
import { compileSfc } from './support/renderSfc.js'
import { renderRouted } from './support/renderRouted.js'

const Section = await compileSfc(new URL('../src/components/trust/TrustAccessLogSection.vue', import.meta.url).pathname, { stubChildren: true })

const store = new Map()
globalThis.localStorage = {
  getItem: k => (store.has(k) ? store.get(k) : null),
  setItem: (k, v) => store.set(k, String(v)),
  removeItem: k => store.delete(k),
}
const json = (status, body) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

const entry = (id, extra = {}) => ({
  id, created_at: 1760000000 + id, action: 'viewed', actor: null, ip: '192.0.2.1',
  visitor: { id: 7, email: 'ada@auditco.test', name: 'Ada', company: 'Audit Co', erased: false },
  item: { kind: 'document', public_id: 'p1', ref: 'doc-1', title: 'Pen test', },
  version: '2', version_id: 5, content_hash: 'h', commit_hash: 'c', file_path: 'x.md', file_name: '', file_sha256: '', ...extra,
})
const visitors = [{ id: 7, email: 'ada@auditco.test' }, { id: 8, email: 'bob@auditco.test' }]
// The items the log has rows for, whether or not they are still published.
const items = [
  { kind: 'certification', ref: '4', title: 'ISO cert' },
  { kind: 'document', ref: 'pen-test', title: 'Pen test' },
]

// log(query) answers each request; every request is recorded.
function stub({ log = () => ({ entries: [entry(1)], next_cursor: null }), csv = null } = {}) {
  const st = { calls: [], saved: [], items: null }
  globalThis.fetch = async (url) => {
    const u = new URL(String(url), 'http://x')
    const path = u.pathname.replace(/^.*\/api\/v1/, '')
    st.calls.push({ path, q: Object.fromEntries(u.searchParams) })
    if (path === '/trust-center/visitors') return json(200, visitors)
    if (path === '/trust-center/access-log/items') return json(200, st.items || items)
    if (path === '/trust-center/access-log') {
      if (u.searchParams.get('format') === 'csv') {
        return csv || new Response('time,action\n', { status: 200, headers: { 'Content-Type': 'text/csv', 'Content-Disposition': 'attachment; filename="trust-access-log-2026-11-29.csv"' } })
      }
      const r = log(Object.fromEntries(u.searchParams), st)
      return r instanceof Response ? r : json(200, r)
    }
    return json(404, {})
  }
  return st
}
const logCalls = st => st.calls.filter(c => c.path === '/trust-center/access-log' && c.q.format !== 'csv')
const ready = h => ['data-trust="access-empty"', 'data-trust="access-error"', 'data-trust-entry='].some(m => h.includes(m))
const mount = (opts = {}) => renderRouted(Section, { ready, ...opts })
const norm = h => h.replaceAll(/<!--[\s\S]*?-->/g, '').replaceAll(/\s+/g, ' ')
const pick = (host, sel, value) => { const el = host.querySelector(sel); el.value = value; el.dispatchEvent(new window.Event('change')) }
const flush = () => new Promise(r => setTimeout(r, 40))

test('the first request asks for 100 rows with no filters, and the table shows the entry', async () => {
  const st = stub()
  const html = norm(await mount())
  assert.deepEqual(logCalls(st)[0].q, { limit: '100' })
  const doc = new window.DOMParser().parseFromString(html, 'text/html')
  const row = doc.querySelector('[data-trust-entry="1"]')
  assert.equal(row.querySelector('[data-trust=e-visitor]').textContent.trim(), 'ada@auditco.test')
  assert.equal(row.querySelector('[data-trust=e-visitor] span').getAttribute('title'), 'Ada · Audit Co')
  assert.equal(row.querySelector('[data-trust=e-action]').textContent.trim(), 'Viewed a document')
  assert.equal(row.querySelector('[data-trust=e-item]').textContent.trim(), 'Pen test · v2')
  assert.equal(row.querySelector('[data-trust=e-by]').textContent.trim(), '-')
  assert.equal(row.querySelector('[data-trust=e-ip]').textContent.trim(), '192.0.2.1')
  const fmt = new Intl.DateTimeFormat('en-GB', { dateStyle: 'medium', timeStyle: 'short' }).format(new Date(1760000001 * 1000))
  assert.equal(row.querySelector('[data-trust=e-time]').textContent.trim(), fmt)
})

test('the filter selects list the visitors, the items the log has (as kind:ref), and the fourteen actions', async () => {
  stub()
  const html = await mount()
  const doc = new window.DOMParser().parseFromString(html, 'text/html')
  const opts = sel => [...doc.querySelectorAll(`${sel} option`)].map(o => o.textContent.trim())
  assert.deepEqual(opts('[data-trust=filter-visitor]'), ['All visitors', 'ada@auditco.test', 'bob@auditco.test'])
  assert.deepEqual(opts('[data-trust=filter-item]'), ['All items', 'ISO cert', 'Pen test'])
  assert.deepEqual([...doc.querySelectorAll('[data-trust=filter-item] option')].map(o => o.value), ['', 'certification:4', 'document:pen-test'])
  const actions = opts('[data-trust=filter-action]')
  assert.equal(actions.length, 15)
  assert.equal(actions[0], 'All actions')
  assert.deepEqual(actions.slice(-5), ['Requested access', 'Approved access', 'Denied access', 'Revoked access', 'Access expired'])
  assert.ok(html.includes('UTC days'))
})

test('each filter changes the request and starts again from the first page (no cursor)', async () => {
  const st = stub({ log: q => (q.cursor ? { entries: [entry(2)], next_cursor: null } : { entries: [entry(1)], next_cursor: 'CUR1' }) })
  await mount({ interact: async (host, settle) => {
    host.querySelector('[data-trust=access-more]').click()
    await settle(h => h.includes('data-trust-entry="2"'))
    pick(host, '[data-trust=filter-item]', 'certification:4')
    await flush()
    pick(host, '[data-trust=filter-action]', 'downloaded')
    await flush()
    const from = host.querySelector('[data-trust=filter-since]'); from.value = '2026-01-02'; from.dispatchEvent(new window.Event('change'))
    await flush()
    const to = host.querySelector('[data-trust=filter-until]'); to.value = '2026-01-09'; to.dispatchEvent(new window.Event('change'))
    await flush()
  } })
  const calls = logCalls(st).map(c => c.q)
  assert.deepEqual(calls[1], { limit: '100', cursor: 'CUR1' })
  assert.deepEqual(calls[2], { limit: '100', item: 'certification:4' })
  assert.deepEqual(calls[3], { limit: '100', item: 'certification:4', action: 'downloaded' })
  assert.deepEqual(calls[4], { limit: '100', item: 'certification:4', action: 'downloaded', from: '2026-01-02' })
  assert.deepEqual(calls[5], { limit: '100', item: 'certification:4', action: 'downloaded', from: '2026-01-02', to: '2026-01-09' })
  assert.ok(calls.slice(2).every(q => !('cursor' in q)), 'a filter change drops the cursor')
})

test('visitor_id comes from the route, the select follows it, and choosing a visitor writes it back (keeping tab=access)', async () => {
  const st = stub()
  let query
  const html = await mount({ query: { tab: 'access', visitor_id: '8' }, interact: async (host, settle, r) => {
    assert.equal(host.querySelector('[data-trust=filter-visitor]').value, '8')
    pick(host, '[data-trust=filter-visitor]', '7')
    await flush()
    query = { ...r.currentRoute.value.query }
  } })
  assert.equal(logCalls(st)[0].q.visitor_id, '8')
  assert.equal(logCalls(st)[1].q.visitor_id, '7')
  assert.deepEqual(query, { tab: 'access', visitor_id: '7' })
  assert.ok(html.includes('data-trust="filter-clear"'))
})

test('a visitor id that is not in the list is offered as "Deleted visitor #id"', async () => {
  stub()
  const html = await mount({ query: { visitor_id: '99' } })
  const doc = new window.DOMParser().parseFromString(html, 'text/html')
  assert.ok([...doc.querySelectorAll('[data-trust=filter-visitor] option')].some(o => o.textContent.trim() === 'Deleted visitor #99' && o.value === '99'))
})

test('two items with one title are told apart by their kind', async () => {
  const st = stub()
  st.items = [{ kind: 'certification', ref: '4', title: 'SOC 2' }, { kind: 'document', ref: 'soc2', title: 'SOC 2' }]
  const doc = new window.DOMParser().parseFromString(await mount(), 'text/html')
  assert.deepEqual([...doc.querySelectorAll('[data-trust=filter-item] option')].map(o => o.textContent.trim()), ['All items', 'SOC 2 (Certification)', 'SOC 2 (Document)'])
})

test('a hidden tab requests nothing; the first time it is shown it loads, and each later time again', async () => {
  const st = stub()
  const { reactive } = await import('vue')
  const props = reactive({ active: false })
  const counts = []
  const logs = () => logCalls(st).length
  await mount({ props, ready: () => true, interact: async (host, settle) => {
    await flush()
    counts.push(st.calls.length)
    props.active = true
    await settle(h => h.includes('data-trust-entry='))
    counts.push(logs())
    props.active = false
    await flush()
    props.active = true
    await flush()
    counts.push(logs())
  } })
  assert.equal(counts[0], 0, 'nothing is requested while hidden')
  assert.equal(counts[1], 1)
  assert.equal(counts[2], 2)
  assert.ok(st.calls.some(c => c.path === '/trust-center/visitors') && st.calls.some(c => c.path === '/trust-center/access-log/items'))
})

test('an invalid visitor_id in the route is ignored', async () => {
  const st = stub()
  await mount({ query: { visitor_id: 'abc' } })
  assert.ok(!('visitor_id' in logCalls(st)[0].q))
})

test('Load more sends the cursor, appends, and disappears on the last page', async () => {
  const st = stub({ log: q => (q.cursor ? { entries: [entry(2)], next_cursor: null } : { entries: [entry(1)], next_cursor: 'CUR1' }) })
  let after
  const html = norm(await mount({ interact: async (host, settle) => {
    host.querySelector('[data-trust=access-more]').click()
    await settle(h => h.includes('data-trust-entry="2"'))
    after = host.querySelectorAll('[data-trust-entry]').length
  } }))
  assert.equal(logCalls(st)[1].q.cursor, 'CUR1')
  assert.equal(after, 2)
  assert.ok(!html.includes('data-trust="access-more"'))
})

test('an erased visitor is "Deleted visitor #id"; a missing visitor and item are "-"; a download shows the file name and the actor shows', async () => {
  stub({ log: () => ({ next_cursor: null, entries: [
    entry(1, { visitor: { id: 12, email: '', name: '', company: '', erased: true } }),
    entry(2, { visitor: null, item: null, action: 'sessions_revoked', actor: 'mgr@acme.test' }),
    entry(3, { action: 'downloaded', item: { kind: 'certification', public_id: 'p2', ref: '4', title: 'ISO cert' }, version: '', file_name: 'iso.pdf' }),
  ] }) })
  const html = await mount()
  const doc = new window.DOMParser().parseFromString(html, 'text/html')
  const cell = (id, c) => doc.querySelector(`[data-trust-entry="${id}"] [data-trust=${c}]`).textContent.trim()
  assert.equal(cell(1, 'e-visitor'), 'Deleted visitor #12')
  assert.ok(doc.querySelector('[data-trust-entry="1"] [data-trust=e-erased]').className.includes('text-slate-500'))
  assert.equal(cell(2, 'e-visitor'), '-')
  assert.equal(cell(2, 'e-item'), '-')
  assert.equal(cell(2, 'e-by'), 'mgr@acme.test')
  assert.equal(cell(2, 'e-action'), 'Sessions revoked')
  assert.equal(cell(3, 'e-item'), 'ISO cert · iso.pdf')
})

test('names, companies and titles are text, never markup', async () => {
  window.__x = 0
  stub({ log: () => ({ next_cursor: null, entries: [entry(1, {
    visitor: { id: 7, email: '<img src=x onerror="window.__x=1">', name: '<b>n</b>', company: 'c', erased: false },
    item: { kind: 'document', public_id: 'p', ref: 'r', title: '<script>window.__x=2</script>' },
  })] }) })
  const html = await mount()
  const doc = new window.DOMParser().parseFromString(html, 'text/html')
  assert.equal(doc.querySelector('tbody img'), null)
  assert.equal(doc.querySelector('tbody script'), null)
  assert.equal(doc.querySelector('tbody b'), null)
  assert.equal(window.__x, 0)
})

test('empty states: no activity, and no match with filters', async () => {
  stub({ log: () => ({ entries: [], next_cursor: null }) })
  assert.ok(norm(await mount()).includes('No activity yet.'))
  assert.ok(norm(await mount({ query: { visitor_id: '7' } })).includes('No entries match these filters.'))
})

test('Download CSV asks for the same filters as csv, unpaged, and saves with the server filename', async () => {
  const st = stub()
  const made = []
  const origURL = globalThis.URL
  globalThis.URL = Object.assign(function (...a) { return new origURL(...a) }, origURL, { createObjectURL: (b) => { made.push(b); return 'blob:x' }, revokeObjectURL() {} })
  let name
  const origCreate = document.createElement.bind(document)
  document.createElement = (tag) => { const el = origCreate(tag); if (tag === 'a') el.click = () => { name = el.download }; return el }
  try {
    await mount({ query: { visitor_id: '7' }, interact: async (host, settle) => {
      pick(host, '[data-trust=filter-action]', 'viewed')
      await flush()
      host.querySelector('[data-trust=access-csv]').click()
      await settle(() => name !== undefined)
    } })
  } finally {
    globalThis.URL = origURL
    document.createElement = origCreate
  }
  const csv = st.calls.find(c => c.q.format === 'csv')
  assert.deepEqual(csv.q, { visitor_id: '7', action: 'viewed', format: 'csv' })
  assert.equal(name, 'trust-access-log-2026-11-29.csv')
  assert.equal(made.length, 1)
})

test('a failed download shows an inline error and the button works again', async () => {
  stub({ csv: json(500, { message: 'boom' }) })
  const html = norm(await mount({ interact: async (host, settle) => {
    host.querySelector('[data-trust=access-csv]').click()
    await settle(h => h.includes('data-trust="access-csv-error"'))
    await flush()
  } }))
  assert.ok(html.includes('Could not download the access log'), html)
  assert.equal(new window.DOMParser().parseFromString(html, 'text/html').querySelector('[data-trust=access-csv]').hasAttribute('disabled'), false, 'not stuck disabled')
})

test('a failed load shows an error with Retry, and Retry reads the first page again', async () => {
  let n = 0
  const st = stub({ log: () => (++n === 1 ? json(500, { message: 'boom' }) : { entries: [entry(1)], next_cursor: null }) })
  const html = await mount({ ready: h => h.includes('data-trust="access-error"'), interact: async (host, settle) => {
    host.querySelector('[data-trust=access-retry]').click()
    await settle(h => h.includes('data-trust-entry='))
  } })
  assert.ok(html.includes('data-trust-entry='), html)
  assert.equal(logCalls(st).length, 2)
})

test('Clear filters resets every filter, the visitor in the route included', async () => {
  const st = stub()
  let query
  await mount({ query: { tab: 'access', visitor_id: '7' }, interact: async (host, settle, r) => {
    pick(host, '[data-trust=filter-action]', 'viewed')
    await flush()
    host.querySelector('[data-trust=filter-clear]').click()
    await flush()
    query = { ...r.currentRoute.value.query }
  } })
  const last = logCalls(st).at(-1).q
  assert.deepEqual(last, { limit: '100' })
  assert.deepEqual(query, { tab: 'access' })
})

test('every button is type=button', async () => {
  stub({ log: () => ({ entries: [entry(1)], next_cursor: 'C' }) })
  const doc = new window.DOMParser().parseFromString(await mount(), 'text/html')
  for (const b of doc.querySelectorAll('button')) assert.equal(b.getAttribute('type'), 'button', b.outerHTML)
})
