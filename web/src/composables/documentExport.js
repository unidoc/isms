import { renderMermaidPng, pickExportPictures } from './useMermaid.js'

// cancelled is the error a run stops with once its signal is aborted.
function cancelled() {
  const e = new Error('export cancelled')
  e.name = 'AbortError'
  return e
}

/**
 * runExport makes one PDF or DOCX export of a document from the browser: it
 * asks for the Mermaid diagrams of the chosen version, draws each as a PNG and
 * sends the pictures with the export, then answers what api.exportDocument
 * answers ({blob, filename, unprintable, missingDiagrams}).
 *
 * - A diagram that cannot be drawn is left out, and so is a picture over the
 *   server's limits (pickExportPictures). An unreadable diagram list exports
 *   with no pictures. Either way the server prints a placeholder and counts it
 *   in `missingDiagrams`, as it does for a picture sent under a hash that no
 *   longer matches (the diagram was edited meanwhile).
 * - A set of pictures the server refuses (export_diagram_invalid) is sent again
 *   as a plain export, every diagram a placeholder.
 * - `signal` cancels the run: no diagram is drawn after it is aborted, no
 *   request is sent, and a request on its way is aborted. The run then rejects.
 * - `onPrepared` is called once the drawing is done, before the request.
 */
export async function runExport({ api, docId, format, versionId, signal, onPrepared, render = renderMermaidPng }) {
  const check = () => {
    if (signal?.aborted) throw cancelled()
  }
  let list = []
  try {
    list = await api.getExportDiagrams(docId, { versionId, signal })
  } catch {
    check()
    // The list could not be read: export without pictures.
  }
  const drawn = []
  for (const d of list) {
    check()
    try {
      drawn.push({ hash: d.hash, blob: await render(d.source) })
    } catch {
      // Left out: the file prints a placeholder for it.
    }
  }
  check()
  onPrepared?.()
  const opts = { format, versionId, signal }
  try {
    return await api.exportDocument(docId, { ...opts, diagrams: pickExportPictures(drawn).chosen })
  } catch (e) {
    check()
    if (e?.code !== 'export_diagram_invalid') throw e
    return api.exportDocument(docId, opts)
  }
}
