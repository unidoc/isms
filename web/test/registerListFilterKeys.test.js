// A register page sends its filters as query parameters, and the Go list handler
// silently ignores a key it does not read: the Clear button appears, but the list
// stays unfiltered. Check every key each page sends against the keys its handler reads.
import test from 'node:test'
import assert from 'node:assert/strict'
import { readdirSync, readFileSync } from 'node:fs'

const read = (path) => readFileSync(new URL(path, import.meta.url), 'utf8')

// View file, list endpoint, Go handler that serves it, and the handler's file.
const registers = [
  ['Assets', 'assets', 'handleListAssets', 'server.go'],
  ['Suppliers', 'suppliers', 'handleListSuppliers', 'server.go'],
  ['Systems', 'systems', 'handleListSystems', 'server.go'],
  ['Risks', 'risks', 'handleListRisks', 'server.go'],
  ['Tasks', 'tasks', 'handleListTasks', 'api_collab.go'],
  ['Changes', 'changes', 'handleListChanges', 'api_collab.go'],
  ['Legal', 'legal', 'handleListLegal', 'api_legal.go'],
  ['Incidents', 'incidents', 'handleListIncidents', 'api_incidents.go'],
  ['CorrectiveActions', 'corrective-actions', 'handleListCorrectiveActions', 'api_corrective.go'],
  ['Objectives', 'objectives', 'handleListObjectives', 'api_objectives.go'],
]

function sentKeys(view, endpoint) {
  const src = read(`../src/views/${view}.vue`)
  const end = src.indexOf(`fetchRaw(\`/api/v1/${endpoint}?\${params.toString()}\`)`)
  assert.ok(end >= 0, `find the ${endpoint} list request in ${view}.vue`)
  const start = src.lastIndexOf('new URLSearchParams()', end)
  assert.ok(start >= 0, `find where ${view}.vue builds the ${endpoint} query`)
  const block = src.slice(start, end)
  const keys = [...block.matchAll(/\bparams\.set\('([^']+)',/g)].map(m => m[1])
  // Any other use of params could send a key the pattern above does not see.
  assert.equal(keys.length, block.match(/\bparams\b/g)?.length, `read every key ${view}.vue sends`)
  return keys
}

function readKeys(handler, file) {
  const src = read(`../../internal/isms/api/${file}`)
  const start = src.indexOf(`func (s *Server) ${handler}(`)
  assert.ok(start >= 0, `find ${handler} in ${file}`)
  const body = src.slice(start, src.indexOf('\n}\n', start))
  return new Set([...body.matchAll(/QueryParam\("([^"]+)"\)/g)].map(m => m[1]))
}

for (const [view, endpoint, handler, file] of registers) {
  test(`${view}: ${handler} reads every filter key the page sends`, () => {
    const accepted = readKeys(handler, file)
    const ignored = sentKeys(view, endpoint).filter(key => !accepted.has(key))
    assert.deepEqual(ignored, [], `${view}.vue sends keys ${handler} ignores`)
  })
}

// A new register page is only checked once it has a row above, so fail when a view
// sends a list request as fetchRaw(`/api/v1/<x>?${params.toString()}`) and the table
// has no row for it. A request built any other way is not seen here.
test('every register list request in the views has a row in the table', () => {
  const views = new URL('../src/views/', import.meta.url)
  const found = readdirSync(views).filter(f => f.endsWith('.vue')).flatMap(f =>
    [...read(`../src/views/${f}`).matchAll(/fetchRaw\(`\/api\/v1\/([a-z-]+)\?\$\{params\.toString\(\)\}`\)/g)]
      .map(m => `${f.slice(0, -4)} ${m[1]}`))
  assert.deepEqual(found.sort(), registers.map(([view, endpoint]) => `${view} ${endpoint}`).sort())
})
