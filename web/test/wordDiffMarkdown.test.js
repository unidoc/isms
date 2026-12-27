import test from 'node:test'
import assert from 'node:assert/strict'
import { compileSfc, jsdomInstance, renderSfc } from './support/renderSfc.js'

globalThis.DOMParser = jsdomInstance.window.DOMParser

const { htmlToMarkdown } = await import('../src/composables/useMarkdownConvert.js')
const trackChanges = await compileSfc(new URL('../src/components/TrackChanges.vue', import.meta.url).pathname, { stubChildren: true })

async function changedWords(oldBody, newBody) {
  const box = document.createElement('div')
  box.innerHTML = await renderSfc(trackChanges, { oldBody, newBody, readonly: true })
  assert.equal(box.querySelector('img, script'), null)
  const words = selector => [...box.querySelectorAll(selector)].map(e => e.textContent)
  return { del: words('del'), ins: words('ins') }
}

// The editor stores a typed "<" as "\<" (#609).
test('Track Changes shows a changed word as the page does', async () => {
  const saved = htmlToMarkdown('<p>use List&lt;String&gt; today</p>')
  assert.equal(saved, 'use List\\<String> today')
  assert.deepEqual(await changedWords('use it today', saved), { del: ['it'], ins: ['List<String>'] })

  for (const [before, after, del, ins] of [
    ['to \\<company name>', 'to \\<client name>', '<company', '<client'],
    // Stored before "<" was escaped.
    ['to <company name>', 'to \\<company name>', '<company', '<company'],
    ['a x', 'a \\\\\\<b>', 'x', '\\<b>'],
    ['a x', 'a \\\\<b>', 'x', '\\<b>'],
    ['a x', 'a R\\&D', 'x', 'R&D'],
    ['a x', 'a https://a.example/\\<id>', 'x', 'https://a.example/<id>'],
    ['a x', 'a \\<img/src=x/onerror=alert(1)>', 'x', '<img/src=x/onerror=alert(1)>'],
    ['a x', 'a <img/src=x/onerror=alert(1)>', 'x', '<img/src=x/onerror=alert(1)>'],
  ]) {
    assert.deepEqual(await changedWords(before, after), { del: [del], ins: [ins] }, after)
  }
  assert.deepEqual(await changedWords('\\> 5 days', '\\>= 5 days'), { del: ['>'], ins: ['>='] })
})
