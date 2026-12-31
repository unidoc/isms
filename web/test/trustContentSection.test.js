// The "Cards, FAQ and updates" section of the trust center manager screen (#523).
import test from 'node:test'
import assert from 'node:assert/strict'
// FIRST, before any import that reaches vue: see support/renderSfc.js.
import { compileSfc, renderSfcSettled } from './support/renderSfc.js'

const Section = await compileSfc(new URL('../src/components/trust/TrustContentSection.vue', import.meta.url).pathname, { stubChildren: true })

const store = new Map()
globalThis.localStorage = {
  getItem: k => (store.has(k) ? store.get(k) : null),
  setItem: (k, v) => store.set(k, String(v)),
  removeItem: k => store.delete(k),
}
const json = (status, body) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
const served = v => ({ version: v, approved_at: 1760000000, content_hash: 'h' })
const row = (id, kind, docId, title, order, over = {}, content = {}) => ({
  id, kind, section: '', access_level: 'gated', sort_order: order, hidden_reason: '', published_at: 1760000000,
  document: null, certification: null, subprocessor: null,
  content: {
    document_id: docId, title, document_status: 'approved', served_version: served('1.0'), newest_approved_version: '1.0',
    parse_error: null, warnings: [], entry_count: 2, status: 'published', ...content,
  },
  ...over,
})
const A = '11111111-1111-4111-8111-111111111111'
const B = '22222222-2222-4222-8222-222222222222'
const C = '33333333-3333-4333-8333-333333333333'
const F = '44444444-4444-4444-8444-444444444444'
const U = '55555555-5555-4555-8555-555555555555'

const TREE = [{ name: 'policies', subfolders: [{ name: 'it', subfolders: [] }], files: [] }, { name: 'trust', subfolders: [], files: [] }]

function stub(list, handler = () => undefined, settings = { default_access_level: 'gated' }) {
  const calls = []
  const state = { list }
  globalThis.fetch = async (url, opts = {}) => {
    const method = opts.method || 'GET'
    const path = String(url).replace(/^.*\/api\/v1/, '')
    const body = opts.body ? JSON.parse(opts.body) : undefined
    calls.push({ method, path, body })
    const r = handler(method, path, body, state)
    if (r) return r
    if (method === 'GET' && path === '/trust-center/items') return json(200, state.list)
    if (method === 'GET' && path === '/trust-center/settings') return json(200, settings)
    if (method === 'GET' && path === '/documents/all') return json(200, { data: TREE })
    return json(404, {})
  }
  return calls
}
const ready = h => h.includes('data-trust-row') || h.includes('data-trust="content-empty"') || h.includes('data-trust="load-error"')
const mount = (interact, isReady = ready) => renderSfcSettled(Section, {}, isReady, interact)
const click = (host, sel) => {
  const el = host.querySelector(sel)
  assert.ok(el, `${sel} not found: ${host.innerHTML}`)
  el.click()
}
const rowEl = (host, docId) => host.querySelector(`[data-trust-row="${docId}"]`)
const flush = () => new Promise(r => setTimeout(r, 30))
const setValue = (host, sel, v, ev = 'input') => { const el = host.querySelector(sel); el.value = v; el.dispatchEvent(new window.Event(ev, { bubbles: true })) }

test('rows: kind badge, title, level, and the order card, FAQ, updates (cards by sort_order)', async () => {
  stub([row(U, 'update', 'upd', 'News', 1), row(B, 'card', 'card-b', 'Beta', 2), row(F, 'faq', 'faq', 'FAQ', 1), row(A, 'card', 'card-a', 'Alpha', 1)])
  let seen
  await mount(async host => {
    seen = [...host.querySelectorAll('[data-trust-row]')].map(r => [r.getAttribute('data-trust-kind'), r.querySelector('[data-trust="title"]').textContent.trim(), r.querySelector('[data-trust="kind"]').textContent.trim(), r.querySelector('[data-trust="level"]').value])
  })
  assert.deepEqual(seen, [['card', 'Alpha', 'Card', 'gated'], ['card', 'Beta', 'Card', 'gated'], ['faq', 'FAQ', 'FAQ', 'gated'], ['update', 'News', 'Updates', 'gated']])
})

test('other kinds are not listed; an empty list says so', async () => {
  stub([{ id: A, kind: 'document', access_level: 'public', sort_order: 1, hidden_reason: '', content: null, document: { document_id: 'd', title: 'D' } }])
  const html = await mount(null, h => h.includes('content-empty'))
  assert.ok(html.includes('No cards, FAQ or updates yet.'), html)
  assert.ok(!html.includes('data-trust-row'))
})

test('status text per state, the parse error, and the warnings', async () => {
  stub([
    row(A, 'card', 'c-draft', 'Draft', 1, {}, { served_version: null, newest_approved_version: null, status: 'cannot_publish', entry_count: 0 }),
    row(B, 'card', 'c-live', 'Live', 2, {}, { served_version: served('1.3') }),
    row(C, 'card', 'c-retired', 'Retired', 3, { hidden_reason: 'retired' }, { status: 'hidden', document_status: 'retired' }),
    row(F, 'faq', 'f-deleted', 'Deleted', 1, { hidden_reason: 'deleted' }, { status: 'hidden', document_status: '' }),
    row(U, 'update', 'u-err', 'Broken', 1, {}, { status: 'error', served_version: null }),
    row('66666666-6666-4666-8666-666666666666', 'card', 'c-bad', 'Bad newest', 4, {}, { served_version: served('1.2'), newest_approved_version: '1.3', parse_error: { version: '1.3', reason: 'no_bullets' } }),
    row('77777777-7777-4777-8777-777777777777', 'card', 'c-none', 'Never read', 5, {}, { served_version: null, newest_approved_version: '0.4', parse_error: { version: '0.4', reason: 'no_bullets' }, status: 'cannot_publish' }),
    row('88888888-8888-4888-8888-888888888888', 'card', 'c-warn', 'Warned', 6, {}, { warnings: [
      { code: 'faq_empty_answer', index: 3 }, { code: 'faq_empty_question', index: 4 }, { code: 'card_empty_item', index: 2 },
      { code: 'update_bad_heading', index: 5 }, { code: 'update_bad_date', index: 6 },
      { code: 'truncated', what: 'answer', index: 7, max: 3000 }, { code: 'too_many', what: 'items', count: 14, max: 12 },
      { code: 'table_too_large', what: 'answer', index: 8 },
    ] }),
  ])
  const st = {}
  await mount(async host => {
    for (const id of ['c-draft', 'c-live', 'c-retired', 'f-deleted', 'u-err', 'c-bad', 'c-none', 'c-warn']) {
      const r = rowEl(host, id)
      st[id] = { status: r.querySelector('[data-trust="status"]').textContent.trim(), pe: r.querySelector('[data-trust="parse-error"]')?.textContent.trim(), w: [...r.querySelectorAll('[data-trust="warning"]')].map(e => e.textContent.trim()) }
    }
  })
  assert.equal(st['c-draft'].status, 'Draft: not shown to visitors yet')
  assert.equal(st['c-live'].status, 'Showing v1.3')
  assert.equal(st['c-retired'].status, 'Hidden: document retired')
  assert.equal(st['f-deleted'].status, 'Hidden: document deleted')
  assert.equal(st['u-err'].status, 'Could not read this document')
  assert.equal(st['c-live'].pe, undefined)
  assert.equal(st['c-bad'].pe, 'v1.3 could not be read: it has no bullet list; visitors still see v1.2')
  assert.equal(st['c-bad'].status, 'Showing v1.2')
  assert.equal(st['c-none'].pe, 'v0.4 could not be read: it has no bullet list; nothing can be shown yet')
  assert.deepEqual(st['c-warn'].w, [
    'Question #3 has no answer and is skipped',
    'Heading #4 has no question text and is skipped',
    'Bullet #2 is empty and is skipped',
    'Heading #5 is not written as YYYY-MM-DD Title and is skipped',
    'Heading #6 has a date that does not exist and is skipped',
    'The answer of entry #7 is too long and was shortened',
    'Too many items: kept 12 of 14',
    'A table in the answer of entry #8 is too large and is not shown',
  ])
})

test('the title links to the document', async () => {
  stub([row(A, 'card', 'card-a', 'Alpha', 1)])
  const html = await mount()
  assert.ok(/(to|href)="[^"]*\/documents\/card-a"/.test(html), html)
})

const needsConfirm = { message: 'confirm', code: 'trust_classification_confirm', params: { value: 'confidential' } }

test('changing the level offers public and gated only, and asks the classification confirm', async () => {
  let n = 0
  const calls = stub([row(A, 'card', 'card-a', 'Alpha', 1)], (m) => {
    if (m === 'PATCH') return ++n === 1 ? json(409, needsConfirm) : json(200, row(A, 'card', 'card-a', 'Alpha', 1, { access_level: 'public' }))
  })
  let opts, dialog, after
  await mount(async (host, settle) => {
    opts = [...rowEl(host, 'card-a').querySelectorAll('[data-trust="level"] option')].map(o => o.value)
    setValue(host, '[data-trust="level"]', 'public', 'change')
    await settle(h => h.includes('classification-dialog'))
    dialog = host.querySelector('[data-trust="classification-dialog"]').textContent
    click(host, '[data-trust="classification-confirm"]')
    await settle(() => calls.filter(c => c.method === 'PATCH').length === 2)
    await flush()
    after = rowEl(host, 'card-a').querySelector('[data-trust="level"]').value
  })
  assert.deepEqual(opts, ['public', 'gated'])
  assert.ok(dialog.includes('confidential'), dialog)
  assert.deepEqual(calls.filter(c => c.method === 'PATCH').map(c => [c.path, c.body]), [
    [`/trust-center/items/${A}`, { access_level: 'public' }],
    [`/trust-center/items/${A}`, { access_level: 'public', confirm_classification: true }],
  ])
  assert.equal(after, 'public')
})

test('declining the confirm changes nothing and sends no second request', async () => {
  const calls = stub([row(A, 'card', 'card-a', 'Alpha', 1)], (m) => (m === 'PATCH' ? json(409, needsConfirm) : undefined))
  let level
  await mount(async (host, settle) => {
    setValue(host, '[data-trust="level"]', 'public', 'change')
    await settle(h => h.includes('classification-dialog'))
    click(host, '[data-trust="classification-cancel"]')
    await flush()
    level = rowEl(host, 'card-a').querySelector('[data-trust="level"]').value
  })
  assert.equal(calls.filter(c => c.method === 'PATCH').length, 1)
  assert.equal(level, 'gated')
})

test('Remove asks in the app first, then sends DELETE and reloads; the text says the document stays', async () => {
  let removed = false
  const calls = stub([row(A, 'card', 'card-a', 'Alpha', 1), row(B, 'card', 'card-b', 'Beta', 2)], (m, p, b, st) => {
    if (m === 'DELETE') { removed = true; st.list = st.list.filter(r => r.id !== A); return new Response(null, { status: 204 }) }
  })
  let dialog, rest
  globalThis.confirm = () => { throw new Error('browser confirm used') }
  globalThis.alert = () => { throw new Error('browser alert used') }
  await mount(async (host, settle) => {
    click(rowEl(host, 'card-a'), '[data-trust="remove"]')
    await settle(h => h.includes('data-trust="confirm-dialog"'))
    dialog = host.querySelector('[data-trust="confirm-dialog"]').textContent
    assert.equal(calls.filter(c => c.method === 'DELETE').length, 0, 'nothing is sent before the confirm')
    click(host, '[data-trust="confirm-yes"]')
    await settle(() => removed)
    await flush()
    rest = [...host.querySelectorAll('[data-trust-row]')].map(r => r.getAttribute('data-trust-row'))
  })
  assert.ok(dialog.includes('Remove from the trust center?') && dialog.includes('The document stays, but it cannot be added back here.'), dialog)
  assert.deepEqual(calls.filter(c => c.method === 'DELETE').map(c => c.path), [`/trust-center/items/${A}`])
  assert.deepEqual(rest, ['card-b'])
})

test('cancelling the Remove dialog sends nothing', async () => {
  const calls = stub([row(A, 'card', 'card-a', 'Alpha', 1)])
  await mount(async (host, settle) => {
    click(rowEl(host, 'card-a'), '[data-trust="remove"]')
    await settle(h => h.includes('data-trust="confirm-dialog"'))
    const btns = [...host.querySelectorAll('[data-trust="confirm-dialog"] button')]
    btns[0].click()
    await flush()
    assert.equal(host.querySelector('[data-trust="confirm-dialog"]'), null)
  })
  assert.equal(calls.filter(c => c.method === 'DELETE').length, 0)
})

test('card order: up/down disabled at the ends; down sends the card ids swapped; only cards have arrows', async () => {
  const list = [row(A, 'card', 'card-a', 'Alpha', 1), row(B, 'card', 'card-b', 'Beta', 2), row(C, 'card', 'card-c', 'Gamma', 3), row(F, 'faq', 'faq', 'FAQ', 1)]
  const calls = stub(list, (m) => {
    if (m === 'PUT') return json(200, [row(B, 'card', 'card-b', 'Beta', 1), row(A, 'card', 'card-a', 'Alpha', 2), row(C, 'card', 'card-c', 'Gamma', 3), row(F, 'faq', 'faq', 'FAQ', 1)])
  })
  let ends, faqArrows, after
  await mount(async (host, settle) => {
    ends = [rowEl(host, 'card-a').querySelector('[data-trust="up"]').disabled, rowEl(host, 'card-c').querySelector('[data-trust="down"]').disabled, rowEl(host, 'card-b').querySelector('[data-trust="up"]').disabled]
    faqArrows = !!rowEl(host, 'faq').querySelector('[data-trust="up"]')
    click(rowEl(host, 'card-a'), '[data-trust="down"]')
    await settle(() => calls.some(c => c.method === 'PUT'))
    await flush()
    after = [...host.querySelectorAll('[data-trust-kind="card"] [data-trust="title"]')].map(e => e.textContent.trim())
  })
  assert.deepEqual(ends, [true, true, false])
  assert.equal(faqArrows, false)
  assert.deepEqual(calls.find(c => c.method === 'PUT').body, { kind: 'card', ids: [B, A, C] })
  assert.deepEqual(after, ['Beta', 'Alpha', 'Gamma'])
})

test('a stale order (409) reloads the list and shows the localized error', async () => {
  const calls = stub([row(A, 'card', 'card-a', 'Alpha', 1), row(B, 'card', 'card-b', 'Beta', 2)], (m, p, b, st) => {
    if (m === 'PUT') { st.list = [row(B, 'card', 'card-b', 'Beta', 1), row(C, 'card', 'card-c', 'Gamma', 2), row(A, 'card', 'card-a', 'Alpha', 3)]; return json(409, { message: 'raw', code: 'trust_order_stale' }) }
  })
  let text, titles
  await mount(async (host, settle) => {
    click(rowEl(host, 'card-a'), '[data-trust="down"]')
    await settle(h => h.includes('action-error'))
    await flush()
    text = host.querySelector('[data-trust="action-error"]').textContent
    titles = [...host.querySelectorAll('[data-trust="title"]')].map(e => e.textContent.trim())
  })
  assert.ok(text.includes('reload and try again'), text)
  assert.deepEqual(titles, ['Beta', 'Gamma', 'Alpha'])
  assert.equal(calls.filter(c => c.method === 'GET' && c.path === '/trust-center/items').length, 2)
})

test('Add buttons: FAQ and updates are disabled when one exists, cards at 50, each with a hint', async () => {
  stub([row(F, 'faq', 'faq', 'FAQ', 1), row(U, 'update', 'upd', 'News', 1), row(A, 'card', 'card-a', 'Alpha', 1)])
  let st
  await mount(async host => {
    const d = k => host.querySelector(`[data-trust="add-${k}"]`).disabled
    const hint = k => host.querySelector(`[data-trust="add-hint-${k}"]`)
    st = { card: d('card'), faq: d('faq'), update: d('update'), faqHint: hint('faq').textContent.trim(), updHint: hint('update').textContent.trim(), cardHint: hint('card').style.display }
  })
  assert.deepEqual(st, { card: false, faq: true, update: true, faqHint: 'There is already a FAQ. Edit its document instead.', updHint: 'There is already an updates list. Edit its document instead.', cardHint: 'none' })

  const fifty = Array.from({ length: 50 }, (_, i) => row(`00000000-0000-4000-8000-${String(i).padStart(12, '0')}`, 'card', `c${i}`, `Card ${i}`, i))
  stub(fifty)
  await mount(async host => {
    assert.equal(host.querySelector('[data-trust="add-card"]').disabled, true)
    assert.equal(host.querySelector('[data-trust="add-faq"]').disabled, false)
    assert.ok(host.querySelector('[data-trust="add-hint-card"]').textContent.includes('at most 50 cards'))
  })
})

test('the Add dialog lists the folders, defaults the title per kind and the level from the settings (restricted becomes gated)', async () => {
  for (const [def, want] of [['public', 'public'], ['gated', 'gated'], ['restricted', 'gated']]) {
    stub([row(A, 'card', 'card-a', 'Alpha', 1)], () => undefined, { default_access_level: def })
    let seen
    await mount(async (host, settle) => {
      click(host, '[data-trust="add-faq"]')
      await settle(() => host.querySelector('[data-trust="add-dialog"]') && host.querySelectorAll('[data-trust="add-folder"] option').length)
      await flush()
      seen = {
        folders: [...host.querySelectorAll('[data-trust="add-folder"] option')].map(o => o.value),
        folder: host.querySelector('[data-trust="add-folder"]').value,
        title: host.querySelector('[data-trust="add-title"]').value,
        level: host.querySelector('[data-trust="add-level"]').value,
        levels: [...host.querySelectorAll('[data-trust="add-level"] option')].map(o => o.value),
      }
    })
    assert.deepEqual(seen.folders, ['policies', 'policies/it', 'trust'])
    assert.equal(seen.folder, 'policies')
    assert.equal(seen.title, 'Frequently asked questions')
    assert.equal(seen.level, want, def)
    assert.deepEqual(seen.levels, ['public', 'gated'])
  }
  stub([])
  let title
  await mount(async (host, settle) => {
    click(host, '[data-trust="add-card"]')
    await settle(() => host.querySelector('[data-trust="add-dialog"]'))
    title = host.querySelector('[data-trust="add-title"]').value
  }, h => h.includes('content-empty'))
  assert.equal(title, '')
})

test('create: POST with the picked folder, title and level; on 201 the row is added with the success text and a link', async () => {
  const created = row(C, 'card', 'our-promises', 'Our promises', 9, { access_level: 'public' }, { served_version: null, status: 'cannot_publish', entry_count: 0 })
  const calls = stub([row(A, 'card', 'card-a', 'Alpha', 1)], (m) => { if (m === 'POST') return json(201, created) })
  let done, link, rows, disabledEmpty
  await mount(async (host, settle) => {
    click(host, '[data-trust="add-card"]')
    await settle(() => host.querySelectorAll('[data-trust="add-folder"] option').length)
    await flush()
    disabledEmpty = host.querySelector('[data-trust="add-submit"]').disabled
    setValue(host, '[data-trust="add-folder"]', 'trust', 'change')
    setValue(host, '[data-trust="add-title"]', 'Our promises')
    setValue(host, '[data-trust="add-level"]', 'public', 'change')
    await flush()
    click(host, '[data-trust="add-submit"]')
    await settle(h => h.includes('data-trust="add-done"'))
    done = host.querySelector('[data-trust="add-done"]').textContent.trim()
    link = host.querySelector('[data-trust="add-open"]')?.outerHTML
    rows = [...host.querySelectorAll('[data-trust-row]')].map(r => r.getAttribute('data-trust-row'))
  })
  assert.equal(disabledEmpty, true, 'an empty title cannot be submitted')
  assert.deepEqual(calls.find(c => c.method === 'POST').body, { kind: 'card', folder: 'trust', title: 'Our promises', access_level: 'public' })
  assert.equal(calls.find(c => c.method === 'POST').path, '/trust-center/content')
  assert.equal(done, 'Created. Write it, send it for review: visitors see it once approved.')
  assert.ok(link && link.includes('our-promises'), link)
  assert.deepEqual(rows, ['card-a', 'our-promises'])
})

test('create errors show inline in the dialog: the 409 codes, an existing id and a bad request', async () => {
  const cases = [
    [{ message: 'x', code: 'trust_content_exists' }, 409, 'already has an item of this kind'],
    [{ message: 'x', code: 'trust_card_limit', params: { count: '50' } }, 409, 'already has 50 cards'],
    [{ message: 'document_id "our-promises" already exists' }, 409, 'document_id "our-promises" already exists'],
    [{ message: 'raw', code: 'invalid_request' }, 400, ''],
  ]
  for (const [body, status, want] of cases) {
    stub([row(A, 'card', 'card-a', 'Alpha', 1)], (m) => { if (m === 'POST') return json(status, body) })
    let err, still
    await mount(async (host, settle) => {
      click(host, '[data-trust="add-card"]')
      await settle(() => host.querySelectorAll('[data-trust="add-folder"] option').length)
      await flush()
      setValue(host, '[data-trust="add-title"]', 'Our promises')
      await flush()
      click(host, '[data-trust="add-submit"]')
      await settle(h => h.includes('data-trust="add-error"'))
      err = host.querySelector('[data-trust="add-error"]').textContent.trim()
      still = !!host.querySelector('[data-trust="add-dialog"]')
    })
    assert.ok(err.includes(want) && err.length > 0, `${JSON.stringify(body)}: ${err}`)
    assert.ok(still, 'the dialog stays open')
  }
})

test('a hidden row has Show again: it POSTs republish and the row shows the item again', async () => {
  const hidden = row(A, 'card', 'card-a', 'Alpha', 1, { hidden_reason: 'retired' }, { status: 'hidden', document_status: 'retired' })
  const back = row(A, 'card', 'card-a', 'Alpha', 1)
  const calls = stub([hidden, row(B, 'card', 'card-b', 'Beta', 2)], (m, p) => { if (m === 'POST' && p.endsWith('/republish')) return json(200, back) })
  let before, after, visibleHas
  await mount(async (host, settle) => {
    visibleHas = !!rowEl(host, 'card-b').querySelector('[data-trust="show-again"]')
    before = rowEl(host, 'card-a').querySelector('[data-trust="status"]').textContent.trim()
    click(rowEl(host, 'card-a'), '[data-trust="show-again"]')
    await settle(() => calls.some(c => c.method === 'POST'))
    await flush()
    after = rowEl(host, 'card-a').querySelector('[data-trust="status"]').textContent.trim()
    assert.equal(rowEl(host, 'card-a').querySelector('[data-trust="show-again"]'), null)
  })
  assert.equal(visibleHas, false, 'only hidden rows have it')
  assert.equal(before, 'Hidden: document retired')
  assert.equal(after, 'Showing v1.0')
  assert.deepEqual(calls.filter(c => c.method === 'POST').map(c => c.path), [`/trust-center/items/${A}/republish`])
})

test('Show again while the document is still retired shows the server error on the row', async () => {
  const hidden = row(A, 'card', 'card-a', 'Alpha', 1, { hidden_reason: 'deleted' }, { status: 'hidden', document_status: '' })
  stub([hidden], (m, p) => { if (m === 'POST') return json(409, { message: 'raw', code: 'trust_document_retired' }) })
  let err, status
  await mount(async (host, settle) => {
    click(rowEl(host, 'card-a'), '[data-trust="show-again"]')
    await settle(h => h.includes('data-trust="row-error"'))
    err = rowEl(host, 'card-a').querySelector('[data-trust="row-error"]').textContent.trim()
    status = rowEl(host, 'card-a').querySelector('[data-trust="status"]').textContent.trim()
  })
  assert.ok(err.includes('retired document cannot be published') && !err.includes('raw'), err)
  assert.equal(status, 'Hidden: document deleted')
})

test('Show again asks the classification confirm and resends with the flag; declining sends nothing more', async () => {
  const hidden = row(A, 'card', 'card-a', 'Alpha', 1, { access_level: 'public', hidden_reason: 'retired' }, { status: 'hidden', document_status: 'approved' })
  let n = 0
  const calls = stub([hidden], (m, p) => {
    if (m === 'POST' && p.endsWith('/republish')) return ++n === 1 ? json(409, needsConfirm) : json(200, row(A, 'card', 'card-a', 'Alpha', 1, { access_level: 'public' }))
  })
  let status
  await mount(async (host, settle) => {
    click(rowEl(host, 'card-a'), '[data-trust="show-again"]')
    await settle(h => h.includes('classification-dialog'))
    click(host, '[data-trust="classification-confirm"]')
    await settle(() => calls.filter(c => c.method === 'POST').length === 2)
    await flush()
    status = rowEl(host, 'card-a').querySelector('[data-trust="status"]').textContent.trim()
  })
  assert.deepEqual(calls.filter(c => c.method === 'POST').map(c => c.body), [{}, { confirm_classification: true }])
  assert.equal(status, 'Showing v1.0')

  const c2 = stub([hidden], (m) => (m === 'POST' ? json(409, needsConfirm) : undefined))
  await mount(async (host, settle) => {
    click(rowEl(host, 'card-a'), '[data-trust="show-again"]')
    await settle(h => h.includes('classification-dialog'))
    click(host, '[data-trust="classification-cancel"]')
    await flush()
  })
  assert.equal(c2.filter(c => c.method === 'POST').length, 1)
})
