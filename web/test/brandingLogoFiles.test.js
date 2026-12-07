// Admin > Branding logo block: one row per stored logo file (SVG, PNG) with a
// preview and a Remove button, a "Shown on the web" label on the variant the
// server serves, and a hint when exports have no PNG to print. An upload the
// server refuses shows its translated error and leaves the previews alone.
import test from 'node:test'
import assert from 'node:assert/strict'
// FIRST, before any import that reaches vue: see support/renderSfc.js.
import { compileSfc, renderSfcSettled } from './support/renderSfc.js'

const COMPONENT = new URL('../src/components/BrandingLogoFiles.vue', import.meta.url).pathname
const BrandingLogoFiles = await compileSfc(COMPONENT)
const { HIDDEN_SETTING_KEYS } = await import('../src/composables/settingKeys.js')

const store = new Map()
globalThis.localStorage = {
  getItem: k => (store.has(k) ? store.get(k) : null),
  setItem: (k, v) => store.set(k, String(v)),
  removeItem: k => store.delete(k),
}

const json = (status, body) => new Response(JSON.stringify(body), {
  status, headers: { 'Content-Type': 'application/json' },
})

// A fake server: the files list, plus a log of every call that is not a read.
function fakeServer(initial, { uploadAnswer } = {}) {
  const state = { files: [...initial.files], active: initial.active, calls: [], filesReads: 0 }
  globalThis.fetch = async (url, opts = {}) => {
    const u = String(url)
    const method = opts.method || 'GET'
    if (u.endsWith('/admin/branding/files')) {
      state.filesReads++
      return json(200, { files: state.files, active: state.active })
    }
    if (method === 'DELETE' && u.includes('/admin/branding/')) {
      state.calls.push({ method, url: u })
      const name = decodeURIComponent(u.split('/admin/branding/')[1])
      state.files = state.files.filter(f => f !== name)
      state.active = state.files.includes('logo.png') ? 'png' : state.files.includes('logo.svg') ? 'svg' : ''
      return json(200, { status: 'deleted' })
    }
    if (method === 'POST' && u.endsWith('/admin/branding/upload')) {
      state.calls.push({ method, url: u })
      return uploadAnswer ? uploadAnswer() : json(200, { status: 'uploaded', file: 'branding/logo.svg' })
    }
    return json(404, {})
  }
  return state
}

// Mounts the component once the fake server has answered the files request.
async function mount(state) {
  const html = await renderSfcSettled(BrandingLogoFiles, {}, h => state.filesReads > 0 && h.includes('logo-input'))
  const out = document.createElement('div')
  out.innerHTML = html
  return { out }
}

const row = (out, v) => out.querySelector(`[data-testid="logo-row-${v}"]`)

test('both rows render, the label is on the active variant only', async () => {
  const state = fakeServer({ files: ['logo.svg', 'logo.png'], active: 'png' })
  const { out } = await mount(state)
  assert.ok(row(out, 'svg') && row(out, 'png'), out.innerHTML)
  assert.equal(out.querySelectorAll('[data-testid="logo-active"]').length, 1)
  assert.ok(row(out, 'png').querySelector('[data-testid="logo-active"]'), 'label missing on the PNG row')
  assert.equal(row(out, 'svg').querySelector('[data-testid="logo-active"]'), null)
  assert.ok(row(out, 'png').textContent.includes('Shown on the web'), row(out, 'png').textContent)
  assert.ok(row(out, 'png').textContent.includes('PDF/DOCX'), row(out, 'png').textContent)
  // Each row previews its own variant at both sizes, with a cache-busting stamp.
  const srcs = [...row(out, 'svg').querySelectorAll('img')].map(i => i.getAttribute('src'))
  assert.equal(srcs.length, 2)
  for (const s of srcs) assert.match(s, /^\/branding\/logo\?variant=svg&t=\d+$/)
  const pngSrcs = [...row(out, 'png').querySelectorAll('img')].map(i => i.getAttribute('src'))
  for (const s of pngSrcs) assert.match(s, /^\/branding\/logo\?variant=png&t=\d+$/)
  assert.equal(out.querySelector('[data-testid="logo-export-hint"]'), null, 'a PNG is stored: no hint')
})

test('only an SVG stored shows the export hint and no PNG row', async () => {
  const state = fakeServer({ files: ['logo.svg'], active: 'svg' })
  const { out } = await mount(state)
  assert.ok(row(out, 'svg'))
  assert.equal(row(out, 'png'), null)
  const hint = out.querySelector('[data-testid="logo-export-hint"]')
  assert.ok(hint, out.innerHTML)
  assert.equal(hint.textContent.trim(), 'PDF and DOCX exports print the PNG logo. Upload a PNG to include your logo in exports.')
})

test('only a PNG stored: no hint', async () => {
  const state = fakeServer({ files: ['logo.png'], active: 'png' })
  const { out } = await mount(state)
  assert.equal(out.querySelector('[data-testid="logo-export-hint"]'), null)
})

test('no logo stored: no rows, no hint, the upload button is there', async () => {
  const state = fakeServer({ files: [], active: '' })
  const { out } = await mount(state)
  assert.equal(out.querySelectorAll('[data-testid^="logo-row-"]').length, 0)
  assert.equal(out.querySelector('[data-testid="logo-export-hint"]'), null)
  assert.ok(out.querySelector('input[type="file"][accept=".png,.svg"]'))
})

test('Remove sends DELETE for that file, reloads the list and tells the page', async () => {
  const state = fakeServer({ files: ['logo.svg', 'logo.png'], active: 'png' })
  const reads = state.filesReads
  let changed = 0
  const html = await renderSfcSettled(
    BrandingLogoFiles,
    { onChanged: () => { changed++ } },
    h => h.includes('logo-row-'),
    async (el, settle) => {
      el.querySelector('[data-testid="logo-remove-svg"]').click()
      await settle(h => !h.includes('logo-row-svg'))
    },
  )
  assert.deepEqual(state.calls, [{ method: 'DELETE', url: '/api/v1/admin/branding/logo.svg' }])
  assert.ok(state.filesReads > reads, 'the list was not reloaded')
  assert.ok(!html.includes('logo-row-svg'), 'the SVG row is still shown')
  assert.ok(html.includes('logo-row-png'))
  assert.equal(changed, 1)
})

test('an upload the server refuses shows the translated error and keeps both previews', async () => {
  const state = fakeServer({ files: ['logo.svg', 'logo.png'], active: 'png' }, {
    uploadAnswer: () => json(400, { message: 'the SVG file could not be read', code: 'branding_svg_invalid' }),
  })
  let changed = 0
  const html = await renderSfcSettled(
    BrandingLogoFiles,
    { onChanged: () => { changed++ } },
    h => h.includes('logo-row-'),
    async (el, settle) => {
      const input = el.querySelector('input[type="file"]')
      Object.defineProperty(input, 'files', { value: [new File(['<svg'], 'bad.svg', { type: 'image/svg+xml' })], configurable: true })
      input.dispatchEvent(new window.Event('change'))
      await settle(h => h.includes('export it again as plain SVG'))
    },
  )
  assert.equal(state.calls.length, 1)
  assert.ok(html.includes('the SVG file could not be read; export it again as plain SVG (no DTD) and upload it again'), html)
  assert.ok(html.includes('logo-row-svg') && html.includes('logo-row-png'), 'a row was removed after the error')
  assert.equal((html.match(/<img/g) || []).length, 4)
  assert.equal(changed, 0, 'nothing changed, so the page is not told')
})

test('an unrelated preview that fails to load does not blank the other row', async () => {
  fakeServer({ files: ['logo.svg', 'logo.png'], active: 'svg' })
  const html = await renderSfcSettled(
    BrandingLogoFiles, {}, h => h.includes('logo-row-'),
    async (el, settle) => {
      el.querySelector('[data-testid="logo-row-svg"] img').dispatchEvent(new window.Event('error'))
      await settle(h => !h.includes('variant=svg'))
    },
  )
  assert.ok(!html.includes('variant=svg'), 'the failed row still shows its image')
  assert.ok(html.includes('variant=png'), 'the other row was blanked')
  assert.ok(html.includes('logo-row-svg'), 'the failed row lost its Remove button')
})

test('branding_logo_active is hidden from the generic settings list', () => {
  assert.ok(HIDDEN_SETTING_KEYS.has('branding_logo_active'))
  assert.ok(HIDDEN_SETTING_KEYS.has('risk_categories'), 'the existing hidden keys stay')
})
