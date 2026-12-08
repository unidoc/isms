// The Cloudflare Access probe (router.js): when the SPA has no session token it
// asks /auth/cf-session once, and behind CF Access the server mints one.
//
// "Once" is per page load, so a deployment that is not behind CF Access does not
// pay a failing request on every navigation. But a token can also be cleared
// while the page stays loaded: any API call that answers 401 (the session
// expired, the server restarted with a new secret) clears it and sends the user
// to /login without a reload. With the probe spent, the user saw the sign-in
// form although Cloudflare still had them signed in, and only F5 let them in.
// rearm() lets the probe run again after such a 401, at most once per cooldown,
// so a token the server keeps rejecting cannot make the page probe in a loop.
export function createCfProbe({ cfSession, timeoutMs = 3000, cooldownMs = 30000, now = Date.now }) {
  let tried = false
  let lastRun = 0
  let inflight = null
  return {
    // A guard that arrives while a probe is in flight waits for that probe
    // instead of skipping it: a second 401 pushes /login again while the first
    // navigation is still awaiting, and vue-router cancels the first one. Both
    // then store the same token.
    shouldRun: () => !tried || inflight !== null,
    // Bounded: a hung /auth/cf-session must not stall the first paint, so a
    // timeout reads as "not behind CF Access" (null), like every other failure.
    run() {
      if (inflight) return inflight
      tried = true
      lastRun = now()
      inflight = Promise.race([
        cfSession(),
        new Promise((resolve) => setTimeout(() => resolve(null), timeoutMs)),
      ]).finally(() => {
        inflight = null
      })
      return inflight
    },
    // Call when the session token was cleared by a 401. Not while a probe is in
    // flight: that probe is already about to store a token.
    rearm() {
      if (tried && inflight === null && now() - lastRun >= cooldownMs) tried = false
    },
  }
}
