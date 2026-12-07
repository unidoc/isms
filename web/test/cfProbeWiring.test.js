// The wiring around the Cloudflare Access probe: the guard, the router's
// isms:unauthorized listener and App.vue's listener, with the real vue-router,
// the real cfProbe util and the real api.js. The guard and the two listeners are
// copies of router.js and App.vue (those import .vue files, which node --test
// cannot load); the fake server follows AuthMiddleware: a request whose Bearer
// fails gets 401, one with no Bearer is authenticated by the CF Access JWT.
import test from 'node:test'
import assert from 'node:assert/strict'
import { JSDOM } from 'jsdom'
import { createRouter, createMemoryHistory } from 'vue-router'

const dom = new JSDOM('<!doctype html><html><body></body></html>', { url: 'https://isms.example/overview' })
globalThis.window = dom.window
globalThis.document = dom.window.document
globalThis.localStorage = dom.window.localStorage
globalThis.Event = dom.window.Event // api.js dispatches isms:unauthorized with the global Event

const { default: api, getApiToken, setApiToken } = await import('../src/api.js')
const { createCfProbe } = await import('../src/utils/cfProbe.js')

const C = (name) => ({ __marker: name, render: () => null })

// A harness per test: its own router, probe and listeners. `answers` holds the
// pending fake-server responses so a test chooses the order they arrive in.
function harness() {
  localStorage.clear()
  const pending = []
  let probes = 0
  globalThis.fetch = (url, opts) =>
    new Promise((resolve) => {
      const bearer = (opts?.headers?.Authorization || '').replace('Bearer ', '')
      const isProbe = String(url).endsWith('/auth/cf-session')
      if (isProbe) probes++
      pending.push({
        url: String(url), bearer, isProbe,
        answer: () => {
          if (isProbe) return resolve({ ok: true, status: 200, json: async () => ({ token: 'new' }) })
          if (bearer && bearer !== 'new') return resolve({ ok: false, status: 401, json: async () => ({}) })
          resolve({ ok: true, status: 200, json: async () => ({ email: 'a@b.c' }) })
        },
      })
    })

  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/login', component: C('Login'), meta: { public: true } },
      { path: '/overview', component: C('Dashboard') },
    ],
  })
  const cfProbe = createCfProbe({ cfSession: () => api.cfSession(), cooldownMs: 0 })
  // router.js
  const rearm = () => cfProbe.rearm()
  window.addEventListener('isms:unauthorized', rearm)
  router.beforeEach(async (to) => {
    if (!getApiToken() && cfProbe.shouldRun()) {
      const cf = await cfProbe.run()
      if (cf?.token) setApiToken(cf.token)
    }
    if (to.meta.public) return true
    if (!getApiToken()) return { path: '/login' }
    return true
  })
  // App.vue
  const push = () => {
    if (router.currentRoute.value.meta.public) return
    router.push('/login')
  }
  window.addEventListener('isms:unauthorized', push)
  const stop = () => {
    window.removeEventListener('isms:unauthorized', rearm)
    window.removeEventListener('isms:unauthorized', push)
  }
  const tick = () => new Promise((r) => setTimeout(r, 5))
  return { router, pending, probes: () => probes, stop, tick }
}

async function onOverviewWithExpiredToken(h) {
  setApiToken('old')
  await h.router.push('/overview')
  await h.router.isReady()
}

test('two calls with the expired token end signed in, not on the login form', async () => {
  const h = harness()
  await onOverviewWithExpiredToken(h)
  const a = api.getMe().catch((e) => e)
  const b = api.getUsers().catch((e) => e)
  await h.tick()
  // The first 401 clears the token and navigates to /login, whose guard starts the probe.
  h.pending.find((p) => p.bearer === 'old').answer()
  await h.tick()
  // A second event while that navigation waits (what a second 401 used to cause).
  window.dispatchEvent(new window.Event('isms:unauthorized'))
  await h.tick()
  h.pending.find((p) => p.isProbe).answer()
  await h.tick()
  h.pending.filter((p) => p.bearer === 'old').forEach((p) => p.answer())
  await Promise.all([a, b])
  await h.tick()
  assert.equal(getApiToken(), 'new')
  assert.equal(h.probes(), 1)
  h.stop()
})

test('a late 401 for the old token does not erase the token the probe stored', async () => {
  const h = harness()
  await onOverviewWithExpiredToken(h)
  const a = api.getMe().catch((e) => e)
  const b = api.getUsers().catch((e) => e)
  await h.tick()
  const [first, second] = h.pending.filter((p) => p.bearer === 'old')
  first.answer()
  await h.tick()
  h.pending.find((p) => p.isProbe).answer()
  await h.tick()
  assert.equal(getApiToken(), 'new')
  second.answer() // the old token's 401 arrives after the probe
  await Promise.all([a, b])
  assert.equal(getApiToken(), 'new')
  h.stop()
})
