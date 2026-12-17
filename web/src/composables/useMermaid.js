import DOMPurify from 'dompurify'

/**
 * Client-side Mermaid rendering for sanitized Markdown display roots.
 *
 * Invariants:
 * - source is read only from inert text placeholders;
 * - every SVG is sanitized before insertion;
 * - pending nodes are claimed synchronously to avoid overlapping renders;
 * - a failure is isolated to its own accessible placeholder.
 *
 * See docs/markdown-rendering.md for the complete display and editor pipelines.
 */

let sequence = 0
let rendererPromise

export const mermaidConfig = {
  startOnLoad: false,
  securityLevel: 'strict',
  suppressErrorRendering: true,
  // The base theme is the only Mermaid theme whose full palette can be
  // controlled through themeVariables. The dark theme overwrites most of
  // these values after initialization.
  theme: 'base',
  htmlLabels: false,
  fontFamily: 'ui-sans-serif, system-ui, sans-serif',
  themeVariables: {
    background: '#020617',
    primaryColor: '#1e293b',
    primaryTextColor: '#e2e8f0',
    primaryBorderColor: '#475569',
    lineColor: '#64748b',
    secondaryColor: '#0f172a',
    tertiaryColor: '#172554',
    textColor: '#e2e8f0',
    titleColor: '#e2e8f0',
  },
}

// What a diagram printed in a PDF or DOCX is drawn with: a light, colourless
// theme on a white page, unlike the dark on-screen configuration above.
export const exportMermaidConfig = {
  startOnLoad: false,
  securityLevel: 'strict',
  suppressErrorRendering: true,
  theme: 'neutral',
  htmlLabels: false,
  fontFamily: 'Arial, Helvetica, sans-serif',
  // A Gantt chart otherwise takes the width of the element it is drawn in, here
  // the browser window, so the same document would print a different chart for
  // each reader, its labels shrunk to about 2 pt from a wide window. 1000 px
  // prints them at about 5 pt; narrower runs the date labels together.
  gantt: { useWidth: 1000 },
  // Keys a diagram cannot set for itself (Mermaid drops them from %%{init}%%
  // directives and frontmatter config). The first six are Mermaid's defaults;
  // the colour keys keep a diagram's own theme (say `dark`, light text) off the
  // white page, where its picture, being transparent, would be unreadable. Each
  // initialize starts again from Mermaid's defaults, so the on-screen
  // configuration keeps the default list.
  secure: ['secure', 'securityLevel', 'startOnLoad', 'maxTextSize', 'suppressErrorRendering', 'maxEdges',
    'theme', 'themeVariables', 'themeCSS', 'darkMode'],
}

// Mermaid's initialize() is global, so every use of the renderer goes through
// this one queue: an export render, which switches the configuration, never
// overlaps an on-screen render or another export render.
let queue = Promise.resolve()

function enqueue(task) {
  const run = queue.then(task)
  queue = run.catch(() => {})
  return run
}

async function loadDefaultRenderer() {
  if (!rendererPromise) {
    rendererPromise = import('mermaid').then(({ default: mermaid }) => {
      mermaid.initialize(mermaidConfig)
      return mermaid
    })
  }
  return rendererPromise
}

function showError(target, source) {
  target.replaceChildren()
  target.removeAttribute('data-mermaid-pending')
  target.dataset.mermaidState = 'error'
  target.setAttribute('role', 'alert')

  const message = document.createElement('span')
  message.className = 'mermaid-error-message'
  message.textContent = 'Diagram could not be rendered'

  const sourceBlock = document.createElement('pre')
  sourceBlock.className = 'mermaid-error-source'
  sourceBlock.textContent = source
  target.append(message, sourceBlock)
}

function removeTemporaryElements(id) {
  for (const temporaryId of [id, `d${id}`, `i${id}`]) {
    document.getElementById(temporaryId)?.remove()
  }
}

export async function renderMermaidDiagrams(root, loadRenderer = loadDefaultRenderer) {
  const targets = Array.from(
    root?.querySelectorAll?.('.mermaid-diagram[data-mermaid-pending="true"]') || [],
  )
  if (targets.length === 0) return

  // Claim placeholders synchronously. Vue can call the directive's updated
  // hook while the lazy Mermaid import is still pending; removing the marker
  // here prevents the same DOM node from being queued a second time.
  const jobs = targets.map(target => {
    const job = {
      target,
      source: target.textContent || '',
      id: `isms-mermaid-${++sequence}`,
    }
    target.removeAttribute('data-mermaid-pending')
    target.dataset.mermaidState = 'rendering'
    return job
  })

  let renderer
  try {
    renderer = await loadRenderer()
  } catch {
    jobs.forEach(({ target, source }) => {
      if (root.contains(target)) showError(target, source)
    })
    return
  }

  for (const { target, source, id } of jobs) {
    if (!root.contains(target)) continue

    try {
      const { svg, bindFunctions } = await enqueue(() => renderer.render(id, source))
      if (!root.contains(target)) continue

      target.innerHTML = DOMPurify.sanitize(svg, {
        USE_PROFILES: { svg: true, svgFilters: true },
      })
      target.dataset.mermaidState = 'rendered'
      bindFunctions?.(target)
    } catch {
      removeTemporaryElements(id)
      if (root.contains(target)) showError(target, source)
    }
  }
}

const svgProfile = { USE_PROFILES: { svg: true, svgFilters: true } }

// pngSize is the pixel size of the picture of a diagram w x h (CSS pixels):
// twice as many pixels for a sharp print, and no side beyond 4000, the most the
// server takes.
export function pngSize(w, h) {
  const scale = Math.min(2, 4000 / w, 4000 / h)
  // ceil of a float product can land one above the cap (w = 2141), so clamp.
  const side = v => Math.min(4000, Math.max(1, Math.ceil(v * scale)))
  return [side(w), side(h)]
}

// The limits of the server's export POST (internal/isms/api/api_export.go,
// maxDiagramParts, maxDiagramBytes and maxDiagramTotal). A set over them is
// refused whole, which would turn every diagram into a placeholder; a body over
// 10 MiB is not even answered with a 400.
export const EXPORT_MAX_PICTURES = 50
export const EXPORT_MAX_PICTURE_BYTES = 2 << 20
export const EXPORT_MAX_TOTAL_BYTES = 8 << 20

// pickExportPictures keeps, in order, the pictures ({hash, blob}) the server
// will take: at most 50, none over 2 MiB, 8 MiB in all. A picture that would
// break a limit is skipped and listed, so it can be counted as missing.
export function pickExportPictures(pictures) {
  const chosen = []
  const skipped = []
  let total = 0
  for (const p of pictures) {
    const size = p.blob.size
    if (chosen.length >= EXPORT_MAX_PICTURES || size > EXPORT_MAX_PICTURE_BYTES || total + size > EXPORT_MAX_TOTAL_BYTES) {
      skipped.push(p)
      continue
    }
    chosen.push(p)
    total += size
  }
  return { chosen, skipped }
}

// svgForImage turns Mermaid's SVG text into the XML an <img> can load: it is
// sanitized with the on-screen profile, taken as a DOM, and written by
// XMLSerializer, which declares every namespace (xlink on a C4 diagram's
// images) and writes a non-breaking space as the character, not as the
// HTML-only entity &nbsp;. Throws when there is no <svg>.
export function svgForImage(svgText) {
  const body = DOMPurify.sanitize(svgText, { ...svgProfile, RETURN_DOM: true })
  const svg = body?.querySelector?.('svg')
  if (!svg) throw new Error('diagram SVG is not valid')
  return new XMLSerializer().serializeToString(svg)
}

// rasterizeSvg draws an SVG string (from svgForImage) on a transparent canvas and returns
// it as a PNG Blob: no background of its own, so a DRAFT watermark and the page
// colour show through the empty space. The SVG gets explicit width and height
// from its viewBox, as an image has no size to draw at otherwise.
export async function rasterizeSvg(svgText) {
  const doc = new DOMParser().parseFromString(svgText, 'image/svg+xml')
  const svg = doc.documentElement
  if (!svg || svg.localName !== 'svg' || doc.querySelector('parsererror')) throw new Error('diagram SVG is not valid')
  const vb = (svg.getAttribute('viewBox') || '').trim().split(/[\s,]+/).map(Number)
  let w = vb.length === 4 ? vb[2] : parseFloat(svg.getAttribute('width'))
  let h = vb.length === 4 ? vb[3] : parseFloat(svg.getAttribute('height'))
  if (!(w > 0) || !(h > 0)) throw new Error('diagram SVG has no size')
  svg.setAttribute('width', String(w))
  svg.setAttribute('height', String(h))
  svg.style.removeProperty('max-width')
  const [pw, ph] = pngSize(w, h)
  const url = 'data:image/svg+xml;charset=utf-8,' + encodeURIComponent(new XMLSerializer().serializeToString(svg))
  const img = new Image()
  img.src = url
  await img.decode()
  const canvas = document.createElement('canvas')
  canvas.width = pw
  canvas.height = ph
  const ctx = canvas.getContext('2d')
  ctx.drawImage(img, 0, 0, pw, ph)
  const blob = await new Promise(resolve => canvas.toBlob(resolve, 'image/png'))
  if (!blob) throw new Error('diagram PNG could not be made')
  return blob
}

// renderMermaidPng draws one diagram with exportMermaidConfig and returns a PNG
// Blob. It throws when the source cannot be drawn; the caller decides what a
// missing picture means. The dark on-screen configuration is put back whether
// or not the render worked.
export async function renderMermaidPng(source, { loadRenderer = loadDefaultRenderer, rasterize = rasterizeSvg } = {}) {
  const renderer = await loadRenderer()
  const id = `isms-mermaid-${++sequence}`
  const { svg } = await enqueue(async () => {
    try {
      renderer.initialize(exportMermaidConfig)
      return await renderer.render(id, source)
    } catch (e) {
      removeTemporaryElements(id)
      throw e
    } finally {
      renderer.initialize(mermaidConfig)
    }
  })
  return rasterize(svgForImage(svg))
}
