// renderSfcSettled with a real (memory) router, for components that read or write
// the route query. `query` is the initial query; `interact(host, settle, router)`
// may click and then await `settle(predicate)`. Import test/support/renderSfc.js
// first: it installs the DOM vue needs.
export async function renderRouted(component, { props = {}, query = {}, ready = () => true, interact = null } = {}) {
  const { createApp, h } = await import('vue')
  globalThis.history ??= window.history
  const { createRouter, createMemoryHistory } = await import('vue-router')
  const { i18n } = await import('../../src/i18n.js')
  const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/', component: { render: () => null } }] })
  await router.push({ path: '/', query })
  await router.isReady()
  const app = createApp({ render: () => h(component, props) })
  app.use(router).use(i18n)
  const host = document.createElement('div')
  document.body.appendChild(host)
  app.mount(host)
  const settle = async (isReady) => {
    for (let i = 0; i < 100; i++) {
      await new Promise((resolve) => setTimeout(resolve, 10))
      if (isReady(host.innerHTML)) break
    }
  }
  await settle(ready)
  if (interact) await interact(host, settle, router)
  const html = host.innerHTML
  app.unmount()
  host.remove()
  return html
}
