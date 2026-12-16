// A register page sends its filters as query parameters, and the Go list handler
// silently ignores a key it does not read: the Clear button appears, but the list
// stays unfiltered. Check every key each page sends against the keys its handler reads.
import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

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
  const keys = [...block.matchAll(/params\.set\('([^']+)'/g)].map(m => m[1])
  // A key written any other way would be skipped by the pattern above.
  assert.equal(keys.length, block.match(/params\.(set|append)\(/g)?.length, `read every key ${view}.vue sends`)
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
