// The export path of useMermaid: a PNG per diagram, drawn with the neutral
// theme, serialised with every other use of Mermaid's global configuration.
import test from 'node:test'
import assert from 'node:assert/strict'
import { JSDOM } from 'jsdom'

const dom = new JSDOM('<!doctype html><html><body></body></html>')
globalThis.window = dom.window
globalThis.document = dom.window.document
globalThis.Node = dom.window.Node
globalThis.Element = dom.window.Element
globalThis.HTMLElement = dom.window.HTMLElement
globalThis.SVGElement = dom.window.SVGElement

const { mermaidConfig, exportMermaidConfig, renderMermaidDiagrams, renderMermaidPng, pngSize } =
  await import('../src/composables/useMermaid.js')

// A fake renderer that logs initialize/render calls; a render waits for
// release() when `hold` is set.
function fakeRenderer({ hold = false, failOn } = {}) {
  const log = []
  let release
  const gate = new Promise(r => { release = r })
  return {
    log,
    release,
    initialize: cfg => log.push(['init', cfg === mermaidConfig ? 'dark' : cfg === exportMermaidConfig ? 'export' : 'other']),
    render: async (id, source) => {
      log.push(['render-start', source])
      if (hold) await gate
      log.push(['render-end', source])
      if (source === failOn) throw new Error('syntax')
      return { svg: `<svg viewBox="0 0 10 10"><text>${source}</text><script>alert(1)</script></svg>` }
    },
  }
}

const tick = () => new Promise(r => setTimeout(r, 5))

function pendingRoot(source) {
  const root = document.createElement('div')
  root.innerHTML = `<div class="mermaid-diagram" data-mermaid-pending="true">${source}</div>`
  document.body.append(root)
  return root
}

test('exportMermaidConfig is the safe, light, neutral configuration', () => {
  assert.equal(exportMermaidConfig.theme, 'neutral')
  assert.equal(exportMermaidConfig.htmlLabels, false)
  assert.equal(exportMermaidConfig.securityLevel, 'strict')
  assert.equal(exportMermaidConfig.startOnLoad, false)
  assert.equal(exportMermaidConfig.suppressErrorRendering, true)
  assert.equal('themeVariables' in exportMermaidConfig, false)
  assert.equal(mermaidConfig.theme, 'base', 'the on-screen configuration is untouched')
})

test('an export render waits for a pending on-screen render', async () => {
  const r = fakeRenderer({ hold: true })
  const root = pendingRoot('screen')
  const onScreen = renderMermaidDiagrams(root, async () => r)
  await tick()
  const png = renderMermaidPng('export', { loadRenderer: async () => r, rasterize: async () => 'PNG' })
  await tick()
  assert.deepEqual(r.log, [['render-start', 'screen']], 'the export did not start')
  r.release()
  await onScreen
  assert.equal(await png, 'PNG')
  assert.deepEqual(r.log.map(e => e.join(':')), [
    'render-start:screen', 'render-end:screen',
    'init:export', 'render-start:export', 'render-end:export', 'init:dark',
  ])
  root.remove()
})

test('an on-screen render waits for a pending export render, and its restore', async () => {
  const r = fakeRenderer({ hold: true })
  const png = renderMermaidPng('export', { loadRenderer: async () => r, rasterize: async () => 'PNG' })
  await tick()
  const root = pendingRoot('screen')
  const onScreen = renderMermaidDiagrams(root, async () => r)
  await tick()
  assert.deepEqual(r.log.map(e => e.join(':')), ['init:export', 'render-start:export'])
  r.release()
  await png
  await onScreen
  assert.deepEqual(r.log.map(e => e.join(':')), [
    'init:export', 'render-start:export', 'render-end:export', 'init:dark',
    'render-start:screen', 'render-end:screen',
  ])
  root.remove()
})

test('the dark configuration is restored after a successful export render', async () => {
  const r = fakeRenderer()
  await renderMermaidPng('ok', { loadRenderer: async () => r, rasterize: async () => 'PNG' })
  assert.deepEqual(r.log.filter(e => e[0] === 'init').pop(), ['init', 'dark'])
})

test('the dark configuration is restored after a failed export render, which rejects', async () => {
  const r = fakeRenderer({ failOn: 'bad' })
  await assert.rejects(renderMermaidPng('bad', { loadRenderer: async () => r, rasterize: async () => 'PNG' }), /syntax/)
  assert.deepEqual(r.log.filter(e => e[0] === 'init').pop(), ['init', 'dark'])
  // The queue is not stuck: the next render works.
  assert.equal(await renderMermaidPng('ok', { loadRenderer: async () => r, rasterize: async () => 'PNG' }), 'PNG')
})

test('a renderer that cannot load rejects', async () => {
  await assert.rejects(renderMermaidPng('x', { loadRenderer: async () => { throw new Error('no mermaid') } }), /no mermaid/)
})

test('the rasterizer gets the sanitized SVG', async () => {
  const r = fakeRenderer()
  let seen
  await renderMermaidPng('hello', { loadRenderer: async () => r, rasterize: async svg => { seen = svg; return 'PNG' } })
  assert.match(seen, /<text>hello<\/text>/)
  assert.doesNotMatch(seen, /script/)
})

test('a rasterizer failure rejects', async () => {
  const r = fakeRenderer()
  await assert.rejects(renderMermaidPng('x', { loadRenderer: async () => r, rasterize: async () => { throw new Error('canvas') } }), /canvas/)
})

test('pngSize draws at 2x and caps a side at 4000 pixels', () => {
  assert.deepEqual(pngSize(497, 279), [994, 558])
  assert.deepEqual(pngSize(3000, 100), [4000, 134])
  assert.deepEqual(pngSize(100, 9000), [45, 4000])
  assert.deepEqual(pngSize(0.3, 0.3), [1, 1])
})
