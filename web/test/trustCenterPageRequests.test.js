// Access requests for restricted items on the public trust center page (#527):
// the Request access action against the contact fallback, the request panel, each
// outcome of sending, the banner after the emailed link, the state of every item
// for a signed-in visitor, and a granted item reading like a gated one.
process.env.TZ = 'UTC'
import test from 'node:test'
import assert from 'node:assert/strict'
// FIRST, before any import that reaches vue: see support/renderSfc.js.
import { compileSfc, renderSfcSettled } from './support/renderSfc.js'

const Page = await compileSfc(new URL('../src/components/TrustCenterPage.vue', import.meta.url).pathname, { stubChildren: true })
const { setTrustRequestNotice } = await import('../src/utils/trustRequestNotice.js')

const store = new Map()
globalThis.localStorage = {
  getItem: k => (store.has(k) ? store.get(k) : null),
  setItem: (k, v) => store.set(k, String(v)),
  removeItem: k => store.delete(k),
}
const json = (status, body) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
const NF = { message: 'item not found', code: 'not_found' }

const PUB = '11111111-1111-4111-8111-111111111111'
const RD = '33333333-3333-4333-8333-333333333333' // restricted document
const RD2 = '44444444-4444-4444-8444-444444444444' // a second restricted document
const RC = '55555555-5555-4555-8555-555555555555' // restricted certification file
const hash = c => c.repeat(64)
const DAY = 86400
// 14 Jan 2027 as the public page writes a calendar day (the page's own locale, UTC).
const DAY14 = new Intl.DateTimeFormat('en', { dateStyle: 'medium', timeZone: 'UTC' }).format(new Date(Date.UTC(2027, 0, 14)))
const VISITOR = { email: 'ada@auditco.test', name: 'Ada', company: 'Audit Co' }

const overview = (extra = {}) => ({
  title: '', security_contact: 'security@acme.example', branding_name: 'Acme Inc', branding_color: '#0e7490',
  default_locale: 'en', show_powered_by: false, overview: null, visitor_sign_in: true, privacy_notice_url: '', nda_required: false, ...extra,
})
const doc = (id, level, title) => ({ id, kind: 'document', section: '', sort_order: 0, access_level: level, title, version: '1.0', approved_at: 1760000000, content_hash: hash('a') })

// A stateful stand-in: `requests` is what GET /requests answers, `post` answers
// POST /requests, `granted` is the set of public ids whose files/bodies are served.
function stub({ ov = overview(), signedIn = false, requests = [], post = () => json(201, { status: 'created', request: {} }), ndaStatus = 'none', granted = [] } = {}) {
  const st = { calls: [], signedIn, requests, ndaStatus, granted }
  globalThis.fetch = async (url, opts = {}) => {
    const u = String(url)
    const method = opts.method || 'GET'
    st.calls.push({ url: u, method, body: opts.body ? JSON.parse(opts.body) : undefined })
    if (u.endsWith('/api/v1/config')) return json(200, { locales: [{ tag: 'en', name: 'English' }] })
    if (u.endsWith('/api/v1/trust/acme')) return json(200, ov)
    if (u.endsWith('/api/v1/trust/acme/items')) {
      const cert = { id: RC, kind: 'certification', section: '', sort_order: 1, access_level: 'restricted', title: 'SOC 2 report', link_type: 'audit_report', issuer: 'X', source: 'file', state: 'current' }
      if (st.signedIn && st.granted.includes(RC)) Object.assign(cert, { file_name: 'soc2.pdf', file_size: 10 })
      return json(200, [doc(PUB, 'public', 'Public Policy'), doc(RD, 'restricted', 'Pen test'), doc(RD2, 'restricted', 'Architecture'), cert])
    }
    if (u.endsWith('/api/v1/trust/acme/visitor')) return json(200, st.signedIn ? { visitor: VISITOR, nda: { status: st.ndaStatus } } : { visitor: null, nda: null })
    if (u.endsWith('/api/v1/trust/acme/requests')) {
      if (method === 'POST') return post(st.calls.at(-1).body, st)
      return st.signedIn ? json(200, st.requests) : json(404, NF)
    }
    const m = u.match(/\/api\/v1\/trust\/acme\/documents\/(.+)$/)
    if (m) {
      if (m[1] === PUB || (st.signedIn && st.granted.includes(m[1]))) return json(200, { id: m[1], title: 'Doc', version: '1.0', approved_at: 1760000000, content_hash: hash('a'), html: '<p>BODY</p>' })
      return json(404, NF)
    }
    return json(404, {})
  }
  return st
}

const props = (extra = {}) => ({ slug: 'acme', basePath: '/acme/trust', ...extra })
const ready = h => h.includes('data-trust="page"') || h.includes('data-trust="error"')
const mount = (p, interact) => renderSfcSettled(Page, p, ready, interact)
const norm = h => h.replaceAll(/<!--[\s\S]*?-->/g, '').replaceAll(/\s+/g, ' ')
const dom = html => { const d = document.createElement('div'); d.innerHTML = html; return d }
const type = (el, value) => { el.value = value; el.dispatchEvent(new window.Event('input', { bubbles: true })) }
const choose = (el, value) => { el.value = value; el.dispatchEvent(new window.Event('change', { bubbles: true })) }
const tick = (el, on) => { el.checked = on; el.dispatchEvent(new window.Event('change', { bubbles: true })) }
const flush = () => new Promise(r => setTimeout(r, 40))
const row = (host, title) => [...host.querySelectorAll('[data-trust="row"], [data-trust="cert-row"]')].find(r => r.textContent.includes(title))
const posts = st => st.calls.filter(c => c.method === 'POST' && c.url.endsWith('/requests'))
const rq = (id, items, extra = {}) => ({ id, created_at: 1760000000, reason: 'auditor', message: '', status: 'pending', items, ...extra })
const ri = (item_id, title, status, extra = {}) => ({ item_id, kind: 'document', title, status, expires_at: null, decided_at: null, ...extra })

// Opens the panel from the Request access button of a row and returns the host.
async function openPanel(host, settle, title = 'Pen test') {
  row(host, title).querySelector('[data-trust="request-access"]').click()
  await settle(h => h.includes('data-trust="request-panel"'))
}

test('sign-in on: a restricted document and certification offer Request access and no contact; public rows are untouched', async () => {
  stub()
  const host = dom(await mount(props()))
  for (const title of ['Pen test', 'Architecture', 'SOC 2 report']) {
    const r = row(host, title)
    assert.ok(r.querySelector('[data-trust="request-access"]'), title)
    assert.equal(r.querySelector('[data-trust="request-access"]').textContent.trim(), 'Request access')
    assert.ok(!r.textContent.includes('Contact security@acme.example'), `${title}: ${r.textContent}`)
  }
  assert.ok(row(host, 'Public Policy').querySelector('[data-trust="view"]'))
})

test('sign-in off, or the manager preview: the contact text stays and there is no request action', async () => {
  stub({ ov: overview({ visitor_sign_in: false }) })
  const off = norm(await mount(props()))
  assert.ok(!off.includes('request-access') && off.includes('Contact security@acme.example'), off)
  // The preview passes a data source: sign-in shows but inert, no requests.
  stub()
  const html = norm(await mount(props({ source: { overview: async () => overview(), items: async () => [doc(RD, 'restricted', 'Pen test')] } })))
  assert.ok(!html.includes('request-access') && html.includes('Contact security@acme.example'), html)
})

test('the panel: the clicked item is pre-checked, every restricted item is listed, public ones are not', async () => {
  stub()
  let host
  await mount(props(), async (h, settle) => {
    host = h
    await openPanel(h, settle, 'Architecture')
    const boxes = [...h.querySelectorAll('[data-trust="request-item"] input')]
    assert.deepEqual(boxes.map(b => b.getAttribute('data-trust-item')).sort(), [RD, RD2, RC].sort())
    assert.deepEqual(boxes.filter(b => b.checked).map(b => b.getAttribute('data-trust-item')), [RD2])
    assert.equal(h.querySelector('[role="dialog"]').getAttribute('aria-modal'), 'true')
  })
  assert.ok(host)
})

test('not signed in: the panel asks for email, name and company; a signed-in visitor is not asked', async () => {
  stub()
  const anon = dom(await mount(props(), async (h, settle) => {
    await openPanel(h, settle)
    for (const f of ['request-email', 'request-name', 'request-company', 'request-reason', 'request-message']) assert.ok(h.querySelector(`[data-trust="${f}"]`), f)
    assert.equal(h.querySelector('[data-trust="request-email"]').getAttribute('type'), 'email')
    assert.equal(h.querySelector('[data-trust="request-message"]').getAttribute('maxlength'), '2000')
    assert.deepEqual([...h.querySelectorAll('[data-trust="request-reason"] option')].map(o => o.value), ['', 'existing_customer', 'prospective_customer', 'auditor', 'other'])
  }))
  assert.ok(anon)
  stub({ signedIn: true })
  await mount(props(), async (h, settle) => {
    await openPanel(h, settle)
    for (const f of ['request-email', 'request-name', 'request-company']) assert.equal(h.querySelector(`[data-trust="${f}"]`), null, f)
    assert.ok(h.querySelector('[data-trust="request-reason"]') && h.querySelector('[data-trust="request-message"]'))
  })
})

test('the message counter follows what is typed', async () => {
  stub()
  await mount(props(), async (h, settle) => {
    await openPanel(h, settle)
    assert.equal(h.querySelector('[data-trust="request-count"]').textContent.trim(), '0 / 2000')
    type(h.querySelector('[data-trust="request-message"]'), 'hello')
    await flush()
    assert.equal(h.querySelector('[data-trust="request-count"]').textContent.trim(), '5 / 2000')
  })
})

test('submitting with nothing chosen, no reason or empty fields shows an inline error and sends nothing', async () => {
  const st = stub()
  await mount(props(), async (h, settle) => {
    await openPanel(h, settle)
    const err = () => (h.querySelector('[data-trust="request-error"]') || { textContent: '' }).textContent.trim()
    h.querySelector('[data-trust="request-submit"]').click(); await flush()
    assert.equal(err(), 'Choose a reason.')
    choose(h.querySelector('[data-trust="request-reason"]'), 'auditor'); await flush()
    h.querySelector('[data-trust="request-submit"]').click(); await flush()
    assert.equal(err(), 'Enter your work email, name and company.')
    tick(h.querySelector(`[data-trust-item="${RD}"]`), false); await flush()
    h.querySelector('[data-trust="request-submit"]').click(); await flush()
    assert.equal(err(), 'Select at least one item.')
  })
  assert.equal(posts(st).length, 0)
})

test('not signed in: 202 sends the whole form, says to check the email, and never says whether the address is known', async () => {
  const st = stub({ post: () => json(202, { status: 'sent' }) })
  let html
  await mount(props(), async (h, settle) => {
    await openPanel(h, settle)
    tick(h.querySelector(`[data-trust-item="${RC}"]`), true)
    choose(h.querySelector('[data-trust="request-reason"]'), 'prospective_customer')
    type(h.querySelector('[data-trust="request-message"]'), 'We are doing due diligence.')
    type(h.querySelector('[data-trust="request-email"]'), '  ada@auditco.test ')
    type(h.querySelector('[data-trust="request-name"]'), ' Ada ')
    type(h.querySelector('[data-trust="request-company"]'), 'Audit Co')
    await flush()
    h.querySelector('[data-trust="request-submit"]').click()
    await settle(x => x.includes('data-trust="request-sent"'))
    html = h.querySelector('[data-trust="request-sent"]').textContent.trim()
  })
  assert.equal(html, 'Check your email: open the link we sent to ada@auditco.test to confirm your request.')
  const body = posts(st)[0].body
  assert.deepEqual({ ...body, items: [...body.items].sort() }, {
    reason: 'prospective_customer', message: 'We are doing due diligence.', email: 'ada@auditco.test', name: 'Ada', company: 'Audit Co', items: [RD, RC].sort(),
  })
})

test('not signed in: a blocked domain, a rate limit and the 400 are shown in the panel; 503 falls back to the contact text', async () => {
  const cases = [
    [() => json(400, { message: 'x', code: 'trust_email_domain_blocked', params: { value: 'gmail.com' } }), t => t.includes('gmail.com') && t.includes('work email')],
    [() => json(429, { message: 'slow down' }), t => t === 'Too many requests. Please try again later.'],
    [() => json(400, { message: 'x', code: 'invalid_request' }), t => t === 'Check the fields and try again.'],
    [() => json(500, { message: 'x' }), t => t === 'The request could not be sent. Please try again.'],
  ]
  for (const [post, ok] of cases) {
    stub({ post })
    await mount(props(), async (h, settle) => {
      await openPanel(h, settle)
      choose(h.querySelector('[data-trust="request-reason"]'), 'other')
      type(h.querySelector('[data-trust="request-email"]'), 'a@gmail.com')
      type(h.querySelector('[data-trust="request-name"]'), 'A')
      type(h.querySelector('[data-trust="request-company"]'), 'B')
      await flush()
      h.querySelector('[data-trust="request-submit"]').click()
      await settle(x => x.includes('data-trust="request-error"'))
      const text = h.querySelector('[data-trust="request-error"]').textContent.trim()
      assert.ok(ok(text), text)
      assert.equal(h.querySelector('[data-trust="request-sent"]'), null)
    })
  }
  stub({ post: () => json(503, { message: 'x', code: 'trust_sign_in_unavailable' }) })
  await mount(props(), async (h, settle) => {
    await openPanel(h, settle)
    choose(h.querySelector('[data-trust="request-reason"]'), 'other')
    type(h.querySelector('[data-trust="request-email"]'), 'a@b.test'); type(h.querySelector('[data-trust="request-name"]'), 'A'); type(h.querySelector('[data-trust="request-company"]'), 'B')
    await flush()
    h.querySelector('[data-trust="request-submit"]').click()
    await settle(x => x.includes('data-trust="request-contact"'))
    assert.equal(h.querySelector('[data-trust="request-error"]').textContent.trim(), 'Requests cannot be sent from this page right now.')
    assert.equal(h.querySelector('[data-trust="request-contact"]').textContent.trim(), 'Contact security@acme.example')
  })
})

// Fills the signed-in panel and submits.
async function submitSignedIn(h, settle, { reason = 'auditor', message = ' please ' } = {}) {
  await openPanel(h, settle)
  choose(h.querySelector('[data-trust="request-reason"]'), reason)
  type(h.querySelector('[data-trust="request-message"]'), message)
  await flush()
  h.querySelector('[data-trust="request-submit"]').click()
}

test('signed in: created sends reason, trimmed message and items only, closes the panel, shows a note and the item as requested', async () => {
  const st = stub({
    signedIn: true,
    post: (body, s) => { s.requests = [rq(1, [ri(RD, 'Pen test', 'pending')])]; return json(201, { status: 'created', request: s.requests[0] }) },
  })
  let html
  await mount(props(), async (h, settle) => {
    await submitSignedIn(h, settle)
    await settle(x => x.includes('data-trust="request-notice"') && x.includes('Requested'))
    assert.equal(h.querySelector('[data-trust="request-panel"]'), null, 'panel closed')
    assert.equal(h.querySelector('[data-trust="request-notice"]').textContent.replace('×', '').trim(), 'Your request was sent. We will email you when it has been decided.')
    assert.equal(row(h, 'Pen test').querySelector('[data-trust="request-state"]').textContent.trim(), 'Requested — waiting for a decision')
    assert.equal(row(h, 'Pen test').querySelector('[data-trust="request-access"]'), null, 'no second request while pending')
    assert.ok(row(h, 'Architecture').querySelector('[data-trust="request-access"]'))
    html = h.innerHTML
  })
  assert.deepEqual(posts(st)[0].body, { reason: 'auditor', message: 'please', items: [RD] })
  assert.ok(html)
})

test('signed in: merged, already_granted, the limit and a no longer requestable item each say so', async () => {
  for (const [status, text] of [['merged', 'You already asked for this; it is waiting for a decision.'], ['already_granted', 'You already have access.']]) {
    stub({ signedIn: true, post: () => json(200, { status, requests: [] }) })
    await mount(props(), async (h, settle) => {
      await submitSignedIn(h, settle)
      await settle(x => x.includes('data-trust="request-notice"'))
      assert.equal(h.querySelector('[data-trust="request-notice"]').getAttribute('data-trust-notice'), status)
      assert.equal(h.querySelector('[data-trust="request-notice"]').textContent.replace('×', '').trim(), text)
    })
  }
  stub({ signedIn: true, post: () => json(409, { message: 'x', code: 'trust_request_limit', params: { count: 5 } }) })
  await mount(props(), async (h, settle) => {
    await submitSignedIn(h, settle)
    await settle(x => x.includes('data-trust="request-error"'))
    assert.equal(h.querySelector('[data-trust="request-error"]').textContent.trim(), 'You have 5 open requests. Wait for a decision before asking again.')
    assert.ok(h.querySelector('[data-trust="request-panel"]'), 'the panel stays open')
  })
  const st = stub({ signedIn: true, post: () => json(400, { message: 'x', code: 'trust_request_item_not_requestable' }) })
  await mount(props(), async (h, settle) => {
    await submitSignedIn(h, settle)
    await settle(x => x.includes('data-trust="request-error"'))
    assert.equal(h.querySelector('[data-trust="request-error"]').textContent.trim(), 'One of these items can no longer be requested.')
    await flush()
  })
  assert.ok(st.calls.filter(c => c.url.endsWith('/items')).length >= 2, 'the items are read again')
})

test('the banner after the emailed link: one per outcome, said once', async () => {
  const want = {
    created: 'Your request was sent. We will email you when it has been decided.',
    merged: 'You already asked for this; it is waiting for a decision.',
    already_granted: 'You already have access.',
    limit: 'You have too many open requests. Wait for a decision before asking again.',
    not_requestable: 'One of the items you asked for can no longer be requested.',
  }
  for (const [status, text] of Object.entries(want)) {
    stub({ signedIn: true })
    setTrustRequestNotice('acme', status)
    const host = dom(await mount(props()))
    const n = host.querySelector('[data-trust="request-notice"]')
    assert.ok(n, status)
    assert.equal(n.textContent.replace('×', '').trim(), text)
    // Said once: the next visit to the page has no banner.
    stub({ signedIn: true })
    assert.equal(dom(await mount(props())).querySelector('[data-trust="request-notice"]'), null, `${status} twice`)
  }
  // A notice meant for another organization is not shown here.
  stub({ signedIn: true })
  setTrustRequestNotice('other', 'created')
  assert.equal(dom(await mount(props())).querySelector('[data-trust="request-notice"]'), null)
})

test('every state of a restricted item for a signed-in visitor', async () => {
  const end = Math.floor(Date.now() / 1000) + 5 * DAY
  stub({
    signedIn: true,
    requests: [
      rq(4, [ri(RD2, 'Architecture', 'revoked')]),
      rq(3, [ri(RD, 'Pen test', 'denied')]),
      rq(2, [ri(RC, 'SOC 2 report', 'unavailable', { kind: 'certification' })]),
    ],
  })
  const host = dom(await mount(props()))
  const state = t => row(host, t).querySelector('[data-trust="request-state"]').textContent.trim()
  assert.equal(state('Pen test'), 'Your request was not approved')
  assert.equal(state('Architecture'), 'Not available')
  assert.equal(state('SOC 2 report'), 'Not available')
  for (const t of ['Pen test', 'Architecture', 'SOC 2 report']) assert.equal(row(host, t).querySelector('[data-trust="request-access"]').textContent.trim(), 'Request again', t)
  assert.ok(end)
})

test('an approved item reads like a gated one with "Access until <last day>" (the end instant minus one day, UTC)', async () => {
  // The end instant is 00:00 UTC of 15 Jan 2027, so the last day is the 14th.
  const endInstant = Date.UTC(2027, 0, 15) / 1000
  stub({
    signedIn: true, granted: [RD, RC],
    requests: [rq(1, [ri(RD, 'Pen test', 'approved', { expires_at: endInstant }), ri(RC, 'SOC 2 report', 'approved', { kind: 'certification', expires_at: null })])],
  })
  const host = dom(await mount(props()))
  const pen = row(host, 'Pen test')
  assert.equal(pen.querySelector('[data-trust="view"]').getAttribute('href'), `/acme/trust/documents/${RD}`)
  assert.equal(pen.querySelector('[data-trust="grant-note"]').textContent.trim(), `Access until ${DAY14}`)
  assert.equal(pen.querySelector('[data-trust="request-access"]'), null)
  const cert = row(host, 'SOC 2 report')
  assert.ok(cert.querySelector('[data-trust="cert-download"]'))
  assert.equal(cert.querySelector('[data-trust="grant-note"]').textContent.trim(), 'No end date')
  assert.ok(row(host, 'Architecture').querySelector('[data-trust="request-access"]'), 'an item with no request still offers one')
})

test('an approved grant whose end instant has passed reads as ended, not readable', async () => {
  stub({ signedIn: true, granted: [RD], requests: [rq(1, [ri(RD, 'Pen test', 'approved', { expires_at: Math.floor(Date.now() / 1000) - 10 })])] })
  const host = dom(await mount(props()))
  assert.equal(row(host, 'Pen test').querySelector('[data-trust="view"]'), null)
  assert.equal(row(host, 'Pen test').querySelector('[data-trust="request-state"]').textContent.trim(), 'Not available')
})

test('a granted item still needs the NDA: required asks to accept, unavailable is inert, accepted reads', async () => {
  const requests = [rq(1, [ri(RD, 'Pen test', 'approved')])]
  stub({ signedIn: true, ndaStatus: 'required', requests, granted: [RD], ov: overview({ nda_required: true }) })
  const req = dom(await mount(props()))
  assert.equal(row(req, 'Pen test').querySelector('[data-trust="view"]'), null)
  assert.ok(row(req, 'Pen test').querySelector('[data-trust="accept-nda"]'))
  stub({ signedIn: true, ndaStatus: 'unavailable', requests, granted: [RD], ov: overview({ nda_required: true }) })
  const un = dom(await mount(props()))
  assert.equal(row(un, 'Pen test').querySelector('[data-trust="view"]'), null)
  assert.ok(row(un, 'Pen test').querySelector('[data-trust="nda-unavailable"]'))
  stub({ signedIn: true, ndaStatus: 'accepted', requests, granted: [RD], ov: overview({ nda_required: true }) })
  assert.ok(row(dom(await mount(props())), 'Pen test').querySelector('[data-trust="view"]'))
})

test('the document page of a granted restricted document loads; without a grant it is the locked page with a request action', async () => {
  const st = stub({ signedIn: true, granted: [RD], requests: [rq(1, [ri(RD, 'Pen test', 'approved')])] })
  const ok = norm(await renderSfcSettled(Page, props({ docId: RD }), h => h.includes('BODY') || h.includes('data-trust="locked"'), null))
  assert.ok(ok.includes('BODY'), ok)
  assert.ok(st.calls.some(c => c.url.includes(`/documents/${RD}`)))
  stub({ signedIn: true })
  const locked = dom(await renderSfcSettled(Page, props({ docId: RD2 }), h => h.includes('data-trust="locked"'), null))
  assert.ok(locked.querySelector('[data-trust="doc-request"] [data-trust="request-access"]'))
  stub({ ov: overview({ visitor_sign_in: false }) })
  const off = dom(await renderSfcSettled(Page, props({ docId: RD2 }), h => h.includes('data-trust="locked"'), null))
  assert.equal(off.querySelector('[data-trust="request-access"]'), null)
  assert.ok(off.textContent.includes('Contact security@acme.example'))
})

test('Your requests lists each request with its items and their states, only for a signed-in visitor with requests', async () => {
  const endInstant = Date.UTC(2027, 0, 15) / 1000
  stub({
    signedIn: true,
    requests: [
      rq(2, [ri(RD, 'Pen test', 'approved', { expires_at: endInstant }), ri(RD2, 'Architecture', 'denied')], { reason: 'existing_customer' }),
      rq(1, [ri(null, 'Removed item', 'unavailable')]),
    ],
  })
  const host = dom(await mount(props()))
  const sec = host.querySelector('[data-trust="my-requests"]')
  assert.ok(sec)
  assert.equal(sec.querySelectorAll('[data-trust="my-request"]').length, 2)
  const texts = [...sec.querySelectorAll('[data-trust="my-request-item"]')].map(li => [...li.querySelectorAll('span')].map(x => x.textContent.trim()).join(' | '))
  assert.deepEqual(texts, [`Pen test | Access until ${DAY14}`, 'Architecture | Not approved', 'Removed item | Not available'])
  assert.ok(sec.querySelector('[data-trust="my-request-date"]').textContent.includes('Sent'))
  stub({ signedIn: true, requests: [] })
  assert.equal(dom(await mount(props())).querySelector('[data-trust="my-requests"]'), null)
  stub({ signedIn: false })
  assert.equal(dom(await mount(props())).querySelector('[data-trust="my-requests"]'), null)
})

test('names and titles are text, never markup', async () => {
  stub({ signedIn: true, requests: [rq(1, [ri(RD, '<img src=x onerror=alert(1)>', 'pending')])] })
  const host = dom(await mount(props()))
  assert.equal(host.querySelector('[data-trust="my-requests"] img'), null)
  assert.ok(host.querySelector('[data-trust="my-requests"]').textContent.includes('<img src=x'))
})

test('a restricted Download checks the grant first: revoked meanwhile, no download and the row asks to request again', async () => {
  const st = stub({ signedIn: true, granted: [RC], requests: [rq(1, [ri(RC, 'SOC 2 report', 'approved', { kind: 'certification' })])] })
  let clicked = false
  const html = await mount(props(), async (h, settle) => {
    const a = h.querySelector('[data-trust="cert-download"]')
    assert.ok(a, 'granted: download offered')
    // The manager revokes while the page is open.
    st.requests = [rq(1, [ri(RC, 'SOC 2 report', 'revoked', { kind: 'certification' })])]
    st.granted = []
    clicked = a.dispatchEvent(new window.MouseEvent('click', { bubbles: true, cancelable: true, button: 0 }))
    await settle(x => x.includes('Request again'))
  })
  assert.equal(clicked, false, 'the click was cancelled (no browser download)')
  assert.ok(norm(html).includes('Request again'), norm(html))
  assert.ok(st.calls.filter(c => c.url.endsWith('/requests')).length >= 2, 'the requests were read again')
})
