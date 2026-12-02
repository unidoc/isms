// The "Overdue Reviews" panel and its Create Tasks button used to render only
// when the org had a risk (#516), because they shared a v-if with the heat map.
// An org without risks saw "Overdue: N" on the stat card and no list. The panel
// now always renders, and the card scrolls to it instead of opening the Inbox.
// The real Dashboard is mounted with its children stubbed (each stub pushes its
// $attrs onto globalThis.__sfcStubAttrs; HeatMap gets `items`, OverdueItems
// gets `isAdmin`).
import test from 'node:test'
import assert from 'node:assert/strict'
// FIRST, before any import that reaches vue: see support/renderSfc.js.
import { compileSfc } from './support/renderSfc.js'

const DASHBOARD = new URL('../src/views/Dashboard.vue', import.meta.url).pathname
const Dashboard = await compileSfc(DASHBOARD, { stubChildren: true })

globalThis.history ??= window.history
const store = new Map()
globalThis.localStorage = {
  getItem: k => (store.has(k) ? store.get(k) : null),
  setItem: (k, v) => store.set(k, String(v)),
  removeItem: k => store.delete(k),
}

const json = (status, body) => new Response(JSON.stringify(body), {
  status, headers: { 'Content-Type': 'application/json' },
})

async function withDashboard({ risks }, check) {
  const { createApp, h } = await import('vue')
  const { createRouter, createMemoryHistory } = await import('vue-router')
  const { i18n } = await import('../src/i18n.js')
  let overdueAnswered = false
  globalThis.__sfcStubAttrs = []
  globalThis.fetch = async (url) => {
    const u = String(url)
    if (u.endsWith('/me')) return json(200, { organization_id: 1, role: 'admin', email: 'a@b.c' })
    if (u.endsWith('/overdue')) { overdueAnswered = true; return json(200, { total_count: 3 }) }
    if (u.includes('/tasks')) return json(200, [])
    if (u.endsWith('/risks')) return json(200, risks)
    return json(200, [])
  }
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/:pathMatch(.*)*', component: { render: () => null } }],
  })
  const app = createApp({ render: () => h(Dashboard) })
  app.use(router)
  app.use(i18n)
  const host = document.createElement('div')
  document.body.appendChild(host)
  app.mount(host)
  for (let i = 0; i < 150; i++) {
    await new Promise(r => setTimeout(r, 10))
    if (overdueAnswered && host.innerHTML.includes('Overdue')) break
  }
  await new Promise(r => setTimeout(r, 50))
  try {
    await check(host)
  } finally {
    app.unmount()
    host.remove()
  }
}

const panelMounted = () => globalThis.__sfcStubAttrs.some(a => 'isAdmin' in a || 'is-admin' in a)
const heatMapMounted = () => globalThis.__sfcStubAttrs.some(a => 'items' in a)

test('an org with no risks still gets the overdue panel, without a heat map', async () => {
  await withDashboard({ risks: [] }, async () => {
    assert.ok(panelMounted(), 'OverdueItems was not mounted without risks')
    assert.ok(!heatMapMounted(), 'the heat map was mounted without risks')
  })
})

test('control: with risks the heat map and the panel both render', async () => {
  await withDashboard({ risks: [{ id: 1, title: 'r' }] }, async () => {
    assert.ok(panelMounted(), 'OverdueItems missing')
    assert.ok(heatMapMounted(), 'HeatMap missing')
  })
})

for (const [name, risks] of [['no risks', []], ['risks', [{ id: 1, title: 'r' }]]]) {
  test(`the Overdue card scrolls to the panel instead of opening the Inbox (${name})`, async () => {
    await withDashboard({ risks }, async (host) => {
      assert.ok(host.querySelector('#overdue-items'), 'no element with id overdue-items')
      const card = [...host.querySelectorAll('a, button')]
        .find(e => e.textContent.includes('Overdue') && e.textContent.length < 80)
      assert.ok(card, 'overdue card not found')
      assert.ok(!card.getAttribute('href'), `the card is still a link: ${card.getAttribute('href')}`)
      assert.equal(card.tagName, 'BUTTON', 'the card should be a button')

      const calls = []
      host.querySelector('#overdue-items').scrollIntoView = (opts) => calls.push(opts)
      card.click()
      assert.equal(calls.length, 1, 'scrollIntoView was not called on the panel')
      assert.deepEqual(calls[0], { behavior: 'smooth', block: 'start' })
    })
  })
}
