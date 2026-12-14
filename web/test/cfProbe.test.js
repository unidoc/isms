// The Cloudflare Access probe runs once per page load, and again after a 401
// cleared the session token (reported live: behind CF Access the login form
// showed up after a session expired, and F5 signed the user straight in).
// This imports the real util router.js uses.
import test from 'node:test'
import assert from 'node:assert/strict'
import { createCfProbe } from '../src/utils/cfProbe.js'

function probe(opts = {}) {
  const clock = { t: 1_000_000 }
  let calls = 0
  const p = createCfProbe({
    cfSession: opts.cfSession ?? (async () => { calls++; return { token: 't' } }),
    timeoutMs: opts.timeoutMs ?? 20,
    cooldownMs: 30000,
    now: () => clock.t,
  })
  return { p, clock, calls: () => calls }
}

test('runs once per load', async () => {
  const { p, calls } = probe()
  assert.equal(p.shouldRun(), true)
  await p.run()
  assert.equal(p.shouldRun(), false)
  p.rearm() // inside the cooldown: stays spent
  assert.equal(p.shouldRun(), false)
  assert.equal(calls(), 1)
})

test('a 401 long after the probe re-arms it', async () => {
  const { p, clock } = probe()
  await p.run()
  clock.t += 60_000
  p.rearm()
  assert.equal(p.shouldRun(), true)
})

test('a 401 right after a probe does not loop', async () => {
  const { p, clock } = probe()
  await p.run()
  clock.t += 5_000
  p.rearm()
  assert.equal(p.shouldRun(), false)
})

test('rearm before the first probe changes nothing', () => {
  const { p } = probe()
  p.rearm()
  assert.equal(p.shouldRun(), true)
})

test('a hung probe times out as null and counts as run', async () => {
  const { p, clock } = probe({ cfSession: () => new Promise(() => {}), timeoutMs: 10 })
  assert.equal(await p.run(), null)
  assert.equal(p.shouldRun(), false)
  clock.t += 60_000
  p.rearm() // a later 401 (not the hang itself) is what re-arms it
  assert.equal(p.shouldRun(), true)
})

test('a guard that arrives while the probe is in flight joins it', async () => {
  let release
  let calls = 0
  const { p } = probe({
    cfSession: () => {
      calls++
      return new Promise((resolve) => { release = resolve })
    },
    timeoutMs: 1000,
  })
  const first = p.run()
  assert.equal(p.shouldRun(), true) // a second navigation must wait, not skip
  const second = p.run()
  release({ token: 'new' })
  assert.deepEqual(await first, { token: 'new' })
  assert.deepEqual(await second, { token: 'new' })
  assert.equal(calls, 1)
  assert.equal(p.shouldRun(), false)
})

test('rearm does nothing while a probe is in flight', async () => {
  let release
  const { p, clock } = probe({ cfSession: () => new Promise((resolve) => { release = resolve }), timeoutMs: 1000 })
  const run = p.run()
  clock.t += 60_000
  p.rearm()
  release(null)
  await run
  assert.equal(p.shouldRun(), false)
})
