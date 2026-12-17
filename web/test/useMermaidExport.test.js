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
globalThis.XMLSerializer = dom.window.XMLSerializer

const { mermaidConfig, exportMermaidConfig, renderMermaidDiagrams, renderMermaidPng, pngSize, svgForImage, pickExportPictures } =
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
  assert.equal(exportMermaidConfig.gantt.useWidth, 1000, 'a Gantt chart does not take the window width')
  assert.equal('gantt' in mermaidConfig, false, 'on screen a Gantt chart still fits its container')
  assert.equal(mermaidConfig.theme, 'base', 'the on-screen configuration is untouched')
  assert.equal('secure' in mermaidConfig, false, 'on screen a diagram may still pick its own theme')
})

// A diagram's own theme (%%{init}%% or frontmatter) would put light text on the
// white page: the export configuration locks the colour keys, and keeps every
// key Mermaid locks by default.
test('exportMermaidConfig locks the theme keys and keeps Mermaid\'s secure defaults', () => {
  // Mermaid 11's default `secure` list (defaultConfig in its bundle).
  const builtIn = ['secure', 'securityLevel', 'startOnLoad', 'maxTextSize', 'suppressErrorRendering', 'maxEdges']
  for (const key of [...builtIn, 'theme', 'themeVariables', 'themeCSS', 'darkMode']) {
    assert.ok(exportMermaidConfig.secure.includes(key), `secure misses ${key}`)
  }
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

test('pngSize never returns a side over 4000, whatever the float rounding', () => {
  for (const [w, h] of [[2141, 100], [2169, 100], [7777.375, 40], [100, 2141], [100, 7777.375], [4000.0001, 4000.0001], [12249, 10]]) {
    const [pw, ph] = pngSize(w, h)
    assert.ok(pw >= 1 && pw <= 4000 && ph >= 1 && ph <= 4000, `${w}x${h} -> ${pw}x${ph}`)
  }
  assert.deepEqual(pngSize(2141, 100), [4000, 187])
})

test('svgForImage gives XML a picture can load: namespaces declared, no HTML entities', () => {
  // The shape of Mermaid's C4 and sequence output: an xlink:href with no xmlns:xlink
  // on the root, and a non-breaking space.
  const svg = '<svg viewBox="0 0 10 10"><image xlink:href="data:image/png;base64,AAAA" width="4" height="4"></image>' +
    '<text>a\u00a0b &nbsp;c</text><script>alert(1)</script></svg>'
  const xml = svgForImage(svg)
  const doc = new dom.window.DOMParser().parseFromString(xml, 'image/svg+xml')
  assert.equal(doc.querySelector('parsererror'), null, xml)
  const image = doc.querySelector('image')
  assert.equal(image.getAttributeNS('http://www.w3.org/1999/xlink', 'href'), 'data:image/png;base64,AAAA')
  assert.equal(doc.querySelector('text').textContent, 'a\u00a0b \u00a0c')
  assert.doesNotMatch(xml, /script|&nbsp;/)
  assert.throws(() => svgForImage('<p>not an svg</p>'), /not valid/)
})

test('pickExportPictures keeps to the server limits and lists what it skips', () => {
  const pic = (n, bytes) => ({ hash: String(n), blob: { size: bytes } })
  const MiB = 1 << 20
  // More than 50.
  const many = Array.from({ length: 53 }, (_, i) => pic(i, 10))
  let r = pickExportPictures(many)
  assert.equal(r.chosen.length, 50)
  assert.deepEqual(r.skipped.map(p => p.hash), ['50', '51', '52'])
  // One over 2 MiB is skipped, the rest kept.
  r = pickExportPictures([pic(1, 100), pic(2, 2 * MiB + 1), pic(3, 2 * MiB)])
  assert.deepEqual(r.chosen.map(p => p.hash), ['1', '3'])
  assert.deepEqual(r.skipped.map(p => p.hash), ['2'])
  // 8 MiB in all: the fifth 2 MiB picture does not fit, nor does a later small one.
  r = pickExportPictures([1, 2, 3, 4, 5].map(i => pic(i, 2 * MiB)).concat([pic(6, 100)]))
  assert.deepEqual(r.chosen.map(p => p.hash), ['1', '2', '3', '4'])
  assert.deepEqual(r.skipped.map(p => p.hash), ['5', '6'])
})
