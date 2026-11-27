// Topic cards, the FAQ and the updates on the public trust center page (#523).
process.env.TZ = 'America/Los_Angeles' // west of UTC: new Date('2026-11-15') would show the 14th
import test from 'node:test'
import assert from 'node:assert/strict'
// FIRST, before any import that reaches vue: see support/renderSfc.js.
import { compileSfc, renderSfcSettled } from './support/renderSfc.js'

const Page = await compileSfc(new URL('../src/components/TrustCenterPage.vue', import.meta.url).pathname, { stubChildren: true })

const store = new Map()
globalThis.localStorage = {
  getItem: k => (store.has(k) ? store.get(k) : null),
  setItem: (k, v) => store.set(k, String(v)),
  removeItem: k => store.delete(k),
}
const json = (status, body) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

const DOC = '11111111-1111-4111-8111-111111111111'
const base = (id, kind, order = 1, level = 'public') => ({ id, kind, section: '', sort_order: order, access_level: level, title: 'T', version: '0.2', approved_at: 1760000000 })
const card = (id, title, items, order = 1) => ({ ...base(id, 'card', order), title, items })
const faq = (id, title, entries) => ({ ...base(id, 'faq'), title, entries })
const upd = (id, title, notices) => ({ ...base(id, 'update'), title, notices })
const docRow = { id: DOC, kind: 'document', section: '', sort_order: 1, access_level: 'public', title: 'Policy', version: '1.0', approved_at: 1760000000, content_hash: 'a'.repeat(64) }

// `list` may be a function so a test can change what the server sends over time.
function stub(list, { signedIn = false } = {}) {
  const calls = []
  globalThis.fetch = async (url) => {
    const u = String(url)
    calls.push(u)
    if (u.endsWith('/api/v1/config')) return json(200, { locales: [{ tag: 'en', name: 'English' }] })
    if (u.endsWith('/api/v1/trust/acme')) return json(200, { title: '', security_contact: '', branding_name: 'Acme', branding_color: '', default_locale: 'en', show_powered_by: false, overview: null, visitor_sign_in: true, nda_required: false })
    if (u.endsWith('/api/v1/trust/acme/items')) return json(200, typeof list === 'function' ? list() : list)
    if (u.endsWith('/api/v1/trust/acme/visitor')) return json(200, signedIn ? { visitor: { email: 'a@b.test', name: 'A' }, nda: { status: 'none' } } : { visitor: null, nda: null })
    return json(404, {})
  }
  return calls
}
const props = (extra = {}) => ({ slug: 'acme', basePath: '/acme/trust', ...extra })
const ready = h => h.includes('data-trust="page"') || h.includes('data-trust="error"')
const mount = (p, interact) => renderSfcSettled(Page, p, ready, interact)
const dom = html => { const d = document.createElement('div'); d.innerHTML = html; return d }
const flush = () => new Promise(r => setTimeout(r, 40))

test('cards render as tiles with sanitized html and a Source link to the document page', async () => {
  stub([card('c1', 'Encryption', [
    { html: 'We encrypt <strong>everything</strong><script>window.x=1</script><img src=x onerror="window.y=1">', source: null },
    { html: 'See the policy', source: { id: DOC, title: 'Information Security Policy' } },
  ])])
  const host = dom(await mount(props()))
  const grid = host.querySelector('[data-trust="cards"]')
  assert.ok(grid, 'cards section')
  const tiles = grid.querySelectorAll('[data-trust="card"]')
  assert.equal(tiles.length, 1)
  assert.equal(tiles[0].querySelector('[data-trust="card-title"]').textContent.trim(), 'Encryption')
  const items = tiles[0].querySelectorAll('[data-trust="card-item"]')
  assert.equal(items.length, 2)
  assert.ok(items[0].innerHTML.includes('<strong>everything</strong>'))
  assert.ok(!/<script|onerror/i.test(items[0].innerHTML), items[0].innerHTML)
  assert.equal(items[0].querySelector('[data-trust="card-source"]'), null)
  const src = items[1].querySelector('[data-trust="card-source"]')
  assert.equal(src.getAttribute('href'), `/acme/trust/documents/${DOC}`)
  assert.equal(src.textContent.trim(), 'Source: Information Security Policy')
  assert.ok(!host.querySelector('[data-trust="empty"]'), 'a page with only cards is not empty')
})

test('Source navigates in the app; a document link inside the html routes like document links', async () => {
  stub([card('c1', 'Encryption', [{ html: 'Read <a data-trust-document="' + DOC + '">the policy</a>', source: { id: DOC, title: 'P' } }])])
  const navs = []
  await mount({ ...props(), onNavigate: p => navs.push(p) }, async host => {
    host.querySelector('[data-trust="card-source"]').dispatchEvent(new window.MouseEvent('click', { bubbles: true, cancelable: true, button: 0 }))
    host.querySelector('a[data-trust-document]').dispatchEvent(new window.MouseEvent('click', { bubbles: true, cancelable: true, button: 0 }))
  })
  assert.deepEqual(navs, [`/acme/trust/documents/${DOC}`, `/acme/trust/documents/${DOC}`])
})

test('the sections come in order: cards, certifications, documents, subprocessors, FAQ, updates', async () => {
  stub([
    docRow,
    { id: 's1', kind: 'subprocessor', section: '', sort_order: 1, access_level: 'public', name: 'Cloud Co', purpose: '', location: '', data_categories: '' },
    { id: 'k1', kind: 'certification', section: '', sort_order: 1, access_level: 'public', title: 'ISO', link_type: 'certificate', source: 'link', url: 'https://x.test' },
    upd('u1', 'News', [{ date: '2026-03-01', title: 'A', html: '<p>a</p>' }]),
    faq('f1', 'Questions', [{ question: 'Q?', html: '<p>A</p>' }]),
    card('c1', 'Card', [{ html: 'x', source: null }]),
  ])
  const html = await mount(props())
  const at = k => html.indexOf(`data-trust="${k}"`)
  const order = ['cards', 'certifications', 'documents', 'subprocessors', 'faq', 'updates'].map(at)
  assert.ok(order.every(i => i > 0), JSON.stringify(order))
  assert.deepEqual([...order].sort((a, b) => a - b), order)
})

test('the FAQ is a list of closed disclosures; the question is text and the answer is sanitized', async () => {
  stub([faq('f1', 'Common questions', [
    { question: 'Is <b>data</b> encrypted?', html: '<p>Yes <em>always</em></p><iframe src="https://evil.test"></iframe>' },
    { question: 'Where is it stored?', html: '<p>EU</p>' },
  ])])
  const host = dom(await mount(props()))
  const sec = host.querySelector('[data-trust="faq"]')
  assert.equal(sec.querySelector('[data-trust="faq-title"]').textContent.trim(), 'Common questions')
  const entries = sec.querySelectorAll('details[data-trust="faq-entry"]')
  assert.equal(entries.length, 2)
  for (const e of entries) assert.equal(e.hasAttribute('open'), false, 'all closed by default')
  const q = entries[0].querySelector('summary')
  assert.equal(q.textContent, 'Is <b>data</b> encrypted?', 'the question is plain text')
  assert.equal(q.querySelector('b'), null)
  assert.ok(entries[0].querySelector('[data-trust="faq-answer"]').innerHTML.includes('<em>always</em>'))
  assert.ok(!entries[0].innerHTML.includes('<iframe'))
})

test('updates show the calendar day of the date string, whatever the time zone, newest 5 first, with a toggle', async () => {
  const notices = []
  for (let i = 0; i < 7; i++) notices.push({ date: `2026-11-${String(15 - i).padStart(2, '0')}`, title: `Notice ${i}`, html: `<p>body ${i}</p><script>1</script>` })
  stub([upd('u1', 'Security updates', notices)])
  assert.equal(new Date('2026-11-15').getDate(), 14, 'the test time zone must be west of UTC')
  let h5, h7, label5, label7
  await mount(props(), async (host, settle) => {
    const sec = () => host.querySelector('[data-trust="updates"]')
    h5 = [...sec().querySelectorAll('[data-trust="notice"]')].map(n => [n.querySelector('[data-trust="notice-date"]').textContent.trim(), n.querySelector('[data-trust="notice-title"]').textContent.trim()])
    label5 = sec().querySelector('[data-trust="updates-toggle"]').textContent.trim()
    sec().querySelector('[data-trust="updates-toggle"]').click()
    await settle(() => sec().querySelectorAll('[data-trust="notice"]').length === 7)
    h7 = sec().querySelectorAll('[data-trust="notice"]').length
    label7 = sec().querySelector('[data-trust="updates-toggle"]').textContent.trim()
    assert.ok(!sec().innerHTML.includes('<script'))
  })
  assert.equal(h5.length, 5)
  assert.deepEqual(h5[0], ['Nov 15, 2026', 'Notice 0'], 'the 15th, not the 14th')
  assert.deepEqual(h5[4], ['Nov 11, 2026', 'Notice 4'])
  assert.equal(label5, 'Show all updates')
  assert.equal(h7, 7)
  assert.equal(label7, 'Show fewer updates')
})

test('no toggle for 5 or fewer notices', async () => {
  stub([upd('u1', 'Updates', [{ date: '2026-01-01', title: 'A', html: '' }])])
  const host = dom(await mount(props()))
  assert.equal(host.querySelector('[data-trust="updates-toggle"]'), null)
})

test('sections are absent when there are no rows, and nothing about gated content is shown', async () => {
  stub([docRow])
  const host = dom(await mount(props()))
  for (const k of ['cards', 'faq', 'updates']) assert.equal(host.querySelector(`[data-trust="${k}"]`), null, k)
  // A server that sent a gated row without content (it never does) is not rendered either.
  stub([{ ...base('c9', 'card', 1, 'gated'), title: 'Secret card' }, { ...base('f9', 'faq', 1, 'gated'), title: 'Secret faq' }])
  const none = await mount(props())
  assert.ok(!none.includes('Secret') && !none.includes('data-trust="cards"') && !none.includes('data-trust="faq"'), none)
  assert.ok(none.includes('data-trust="empty"'))
})

test('rows keep the server order: sort_order, then title', async () => {
  stub([card('c2', 'Zulu', [{ html: 'z', source: null }], 2), card('c1', 'Alpha', [{ html: 'a', source: null }], 2), card('c0', 'First', [{ html: 'f', source: null }], 1)])
  const host = dom(await mount(props()))
  assert.deepEqual([...host.querySelectorAll('[data-trust="card-title"]')].map(e => e.textContent.trim()), ['First', 'Alpha', 'Zulu'])
})

test('a gated card the visitor may now read appears after the list is read again', async () => {
  let signedIn = false
  const list = () => (signedIn ? [card('c1', 'Public card', [{ html: 'p', source: null }]), { ...card('c2', 'Gated card', [{ html: 'g', source: null }]), access_level: 'gated' }] : [card('c1', 'Public card', [{ html: 'p', source: null }])])
  stub(list)
  const before = dom(await mount(props()))
  assert.equal(before.querySelectorAll('[data-trust="card"]').length, 1)
  assert.ok(!before.innerHTML.includes('Gated card'))
  signedIn = true
  stub(list, { signedIn: true })
  const after = dom(await mount(props()))
  assert.equal(after.querySelectorAll('[data-trust="card"]').length, 2)
})

test('accepting the NDA reads the items again, and the gated card comes in', async () => {
  let accepted = false
  const hash = 'b'.repeat(64)
  const gated = { ...card('c2', 'Gated card', [{ html: 'g', source: null }]), access_level: 'gated' }
  globalThis.fetch = async (url, opts = {}) => {
    const u = String(url)
    if (u.endsWith('/api/v1/config')) return json(200, { locales: [{ tag: 'en', name: 'English' }] })
    if (u.endsWith('/api/v1/trust/acme')) return json(200, { title: '', security_contact: '', branding_name: 'Acme', branding_color: '', default_locale: 'en', show_powered_by: false, overview: null, visitor_sign_in: true, nda_required: true })
    if (u.endsWith('/api/v1/trust/acme/items')) return json(200, accepted ? [card('c1', 'Public card', [{ html: 'p', source: null }]), gated] : [card('c1', 'Public card', [{ html: 'p', source: null }])])
    if (u.endsWith('/api/v1/trust/acme/visitor')) return json(200, { visitor: { email: 'a@b.test', name: 'A' }, nda: { status: accepted ? 'accepted' : 'required' } })
    if (u.endsWith('/api/v1/trust/acme/nda/accept')) { accepted = true; return json(200, { visitor: { email: 'a@b.test', name: 'A' }, nda: { status: 'accepted' } }) }
    if (u.endsWith('/api/v1/trust/acme/nda')) return json(200, { version: '1', approved_at: 1760000000, content_hash: hash, title: 'NDA', html: '<p>x</p>', company: '' })
    return json(404, {})
  }
  let before, after
  await mount(props(), async (host, settle) => {
    await settle(h => h.includes('data-trust="nda-body"'))
    before = host.querySelectorAll('[data-trust="card"]').length
    const box = host.querySelector('[data-trust="nda-check"]')
    box.checked = true
    box.dispatchEvent(new window.Event('change', { bubbles: true }))
    await settle(() => !host.querySelector('[data-trust="nda-accept"]').disabled)
    host.querySelector('[data-trust="nda-accept"]').click()
    await settle(() => host.querySelectorAll('[data-trust="card"]').length === 2)
    after = host.querySelectorAll('[data-trust="card"]').length
  })
  assert.equal(before, 1)
  assert.equal(after, 2)
})

test('the preview renders exactly what its source gives', async () => {
  stub([])
  const source = {
    overview: async () => ({ title: '', security_contact: '', branding_name: 'Acme', branding_color: '', default_locale: 'en', show_powered_by: false, overview: null, visitor_sign_in: false, nda_required: false }),
    items: async () => [card('c1', 'Preview card', [{ html: 'only public', source: null }]), faq('f1', 'Preview faq', [{ question: 'Q', html: 'A' }])],
    document: async () => ({}),
  }
  const host = dom(await mount(props({ source })))
  assert.equal(host.querySelectorAll('[data-trust="card"]').length, 1)
  assert.equal(host.querySelectorAll('[data-trust="faq-entry"]').length, 1)
  assert.equal(host.querySelector('[data-trust="updates"]'), null)
})
