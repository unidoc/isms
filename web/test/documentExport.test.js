// runExport: one browser export of a document, with its Mermaid diagrams drawn
// as pictures, and its cancellation. The API and the renderer are fakes.
import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

const { runExport } = await import('../src/composables/documentExport.js')

const FILE = { blob: 'BLOB', filename: 'pol-1.pdf', unprintable: 0, missingDiagrams: 0 }
const list = (...sources) => sources.map((source, i) => ({ hash: String(i).repeat(64), source }))
const png = (n = 10) => ({ size: n })

// fakeApi records the calls; `diagrams` is the list (or an Error to throw),
// `refuse` makes the multipart POST answer export_diagram_invalid.
function fakeApi({ diagrams = [], refuse = false, onExport } = {}) {
  const calls = []
  return {
    calls,
    getExportDiagrams: async (docId, opts) => {
      calls.push(['list', docId, opts])
      if (diagrams instanceof Error) throw diagrams
      return diagrams
    },
    exportDocument: async (docId, opts) => {
      calls.push(['export', docId, opts])
      await onExport?.(opts)
      if (refuse && opts.diagrams?.length) {
        const e = new Error('refused')
        e.code = 'export_diagram_invalid'
        throw e
      }
      return FILE
    },
  }
}

test('draws each diagram and sends the pictures, with the signal, after onPrepared', async () => {
  const api = fakeApi({ diagrams: list('graph A', 'graph B') })
  const ctrl = new AbortController()
  const order = []
  const out = await runExport({
    api, docId: 'pol-1', format: 'pdf', versionId: '7', signal: ctrl.signal,
    onPrepared: () => order.push('prepared'),
    render: async src => { order.push('draw ' + src); return png() },
  })
  assert.deepEqual(out, FILE)
  assert.deepEqual(order, ['draw graph A', 'draw graph B', 'prepared'])
  const [, , listOpts] = api.calls[0]
  assert.deepEqual(listOpts, { versionId: '7', signal: ctrl.signal })
  const [, docId, opts] = api.calls[1]
  assert.equal(docId, 'pol-1')
  assert.equal(opts.signal, ctrl.signal)
  assert.equal(opts.format, 'pdf')
  assert.equal(opts.versionId, '7')
  assert.deepEqual(opts.diagrams.map(d => d.hash), ['0'.repeat(64), '1'.repeat(64)])
})

test('a diagram that cannot be drawn is left out; an unreadable list exports without pictures', async () => {
  let api = fakeApi({ diagrams: list('bad', 'good') })
  await runExport({ api, docId: 'd', format: 'pdf', render: async s => { if (s === 'bad') throw new Error('syntax'); return png() } })
  assert.deepEqual(api.calls[1][2].diagrams.map(d => d.hash), ['1'.repeat(64)])

  api = fakeApi({ diagrams: new Error('500') })
  const out = await runExport({ api, docId: 'd', format: 'pdf', render: async () => assert.fail('nothing to draw') })
  assert.deepEqual(out, FILE)
  assert.deepEqual(api.calls[1][2].diagrams, [])
})

test('a picture over the server limits is not sent', async () => {
  const api = fakeApi({ diagrams: list('small', 'huge') })
  await runExport({ api, docId: 'd', format: 'pdf', render: async s => png(s === 'huge' ? 3 << 20 : 10) })
  assert.deepEqual(api.calls[1][2].diagrams.map(d => d.hash), ['0'.repeat(64)])
})

test('a refused set of pictures is sent again as a plain export', async () => {
  const api = fakeApi({ diagrams: list('graph A'), refuse: true })
  const out = await runExport({ api, docId: 'd', format: 'docx', render: async () => png() })
  assert.deepEqual(out, FILE)
  assert.equal(api.calls.length, 3)
  assert.equal(api.calls[2][2].diagrams, undefined)
  assert.equal(api.calls[2][2].format, 'docx')
})

test('cancelled while drawing: no more diagrams are drawn and nothing is sent', async () => {
  const api = fakeApi({ diagrams: list('a', 'b', 'c') })
  const ctrl = new AbortController()
  const drawn = []
  let prepared = false
  await assert.rejects(
    runExport({
      api, docId: 'd', format: 'pdf', signal: ctrl.signal, onPrepared: () => { prepared = true },
      render: async s => { drawn.push(s); ctrl.abort(); return png() },
    }),
    e => e.name === 'AbortError',
  )
  assert.deepEqual(drawn, ['a'])
  assert.equal(prepared, false)
  assert.deepEqual(api.calls.map(c => c[0]), ['list'])
})

test('cancelled while the list loads: nothing is drawn or sent', async () => {
  const ctrl = new AbortController()
  const api = fakeApi({ diagrams: new Error('aborted') })
  api.getExportDiagrams = async () => { ctrl.abort(); throw new Error('aborted') }
  await assert.rejects(runExport({ api, docId: 'd', format: 'pdf', signal: ctrl.signal, render: async () => assert.fail('drew') }))
  assert.deepEqual(api.calls, [])
})

test('cancelled while the server refuses the pictures: no second request', async () => {
  const ctrl = new AbortController()
  const api = fakeApi({ diagrams: list('graph A'), refuse: true, onExport: () => ctrl.abort() })
  await assert.rejects(runExport({ api, docId: 'd', format: 'pdf', signal: ctrl.signal, render: async () => png() }), e => e.name === 'AbortError')
  assert.deepEqual(api.calls.map(c => c[0]), ['list', 'export'])
})

// The dialog wiring in Documents.vue is only checked as source.
const DOCUMENTS = readFileSync(new URL('../src/views/Documents.vue', import.meta.url), 'utf8')

test('Esc, the backdrop and Cancel all go through closeExport, which stops the run', () => {
  assert.match(DOCUMENTS, /useModalEscape\(showExportModal, closeExport\)/)
  assert.doesNotMatch(DOCUMENTS, /useModalEscape\(showExportModal\)/)
  const close = DOCUMENTS.match(/function closeExport\(\) \{[\s\S]*?\n\}/)
  assert.ok(close, 'closeExport not found')
  assert.match(close[0], /stopExportRun\(\)/)
  const stop = DOCUMENTS.match(/function stopExportRun\(\) \{[\s\S]*?\n\}/)
  assert.ok(stop, 'stopExportRun not found')
  for (const part of [/exportAbort\?\.abort\(\)/, /exportBusy\.value = false/, /exportPreparing\.value = false/]) {
    assert.match(stop[0], part)
  }
  assert.match(DOCUMENTS, /signal: run\.signal/)
  // Only the run that still owns the dialog clears its busy state.
  assert.match(DOCUMENTS, /finally \{\n\s*if \(mine\(\)\) \{/)
})

test('a busy server (export_busy) is rethrown with its code and is not retried without pictures', async () => {
  const api = fakeApi({ diagrams: list('graph A') })
  const inner = api.exportDocument
  api.exportDocument = async (docId, opts) => {
    await inner(docId, opts)
    const e = new Error('busy')
    e.code = 'export_busy'
    throw e
  }
  await assert.rejects(
    runExport({ api, docId: 'pol-1', format: 'pdf', render: async () => png() }),
    e => e.code === 'export_busy',
  )
  assert.equal(api.calls.filter(c => c[0] === 'export').length, 1)
})
