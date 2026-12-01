import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

const assets = readFileSync(new URL('../src/views/Assets.vue', import.meta.url), 'utf8')
const server = readFileSync(new URL('../../internal/isms/api/server.go', import.meta.url), 'utf8')

test('the Assets register sends its selected type under the list handler’s query key', () => {
  const client = assets.slice(assets.indexOf('async function loadAssets()'), assets.indexOf('async function loadStats()'))
  const handler = server.slice(server.indexOf('func (s *Server) handleListAssets('), server.indexOf('func (s *Server) handleAssetStats('))
  assert.match(client, /fetchRaw\(`\/api\/v1\/assets\?\$/)
  const requested = client.match(/params\.set\('([^']+)', filterType\.value\)/)?.[1]
  const accepted = handler.match(/Type:\s+c\.QueryParam\("([^"]+)"\)/)?.[1]
  assert.ok(requested && accepted, 'find both the request and handler type parameters')
  assert.equal(requested, accepted, 'the selected type must reach the API filter')
})
