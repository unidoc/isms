import test from 'node:test'
import assert from 'node:assert/strict'
import { compileSfc, jsdomInstance, renderSfc } from './support/renderSfc.js'

globalThis.DOMParser = jsdomInstance.window.DOMParser

const { htmlToMarkdown } = await import('../src/composables/useMarkdownConvert.js')
const { markRunInMarkdown } = await import('../src/composables/useWordDiff.js')
const trackChanges = await compileSfc(new URL('../src/components/TrackChanges.vue', import.meta.url).pathname, { stubChildren: true })

async function render(oldBody, newBody) {
  const box = document.createElement('div')
  box.innerHTML = await renderSfc(trackChanges, { oldBody, newBody, readonly: true })
  assert.equal(box.querySelector('img, script'), null)
  return box
}

async function changedWords(oldBody, newBody) {
  const box = await render(oldBody, newBody)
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

// A <del> or <ins> alone on its line starts a raw HTML block, where markdown
// reads no escapes: the "\\<" opened a real tag and the text vanished.
const squash = text => text.replace(/\s+/g, ' ').trim()
for (const [name, before, after, tag, words] of [
  ['starts with a blank line', '# Scope\nApplies to X.', '# Scope\n\nSend to \\<company name>. Applies to X.', 'ins', 'Send to <company name>.'],
  ['ends with a blank line', 'one two', '**\\<company** name>\n\ntwo', 'ins', '<company name>'],
  ['holds formatting', '# Scope\nApplies.', '# Scope\n\nAsk **someone**. Applies.', 'ins', 'Ask someone.'],
]) {
  test(`Track Changes shows a changed run that ${name}`, async () => {
    for (const [from, to, kind] of [[before, after, tag], [after, before, 'del']]) {
      const box = await render(from, to)
      const shown = [...box.querySelectorAll('.doc-prose')].map(e => e.textContent).join(' ')
      assert.equal(squash([...box.querySelectorAll(kind)].map(e => e.textContent).join(' ')), words)
      assert.doesNotMatch(shown, /\*\*|\\/)
      assert.equal(box.querySelectorAll('strong').length > 0, after.includes('**'))
    }
  })
}

test('a changed run keeps its outer line breaks outside the tag', () => {
  const mark = text => markRunInMarkdown(text, 'ins', 'c')
  assert.equal(mark('\n\na\n\nb\n'), '\n\n<ins class="c">a\n\nb</ins>\n')
  assert.equal(mark('\n  a '), '\n<ins class="c">  a </ins>')
  assert.equal(mark(' '), '<ins class="c"> </ins>')
  assert.equal(mark(' \n\n '), ' \n\n<ins class="c"> </ins>')
  assert.equal(mark('\n'), '\n')
})

test('Track Changes keeps paragraphs apart when only the line break changed', async () => {
  const box = await render('one\ntwo', 'one\n\ntwo')
  assert.deepEqual([...box.querySelectorAll('.doc-prose p')].map(e => e.textContent), ['one', 'two'])
})
