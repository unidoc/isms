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

// Some markdown only works alone on its line, or first on it, so a tag there
// turned it into text, or left a code block open over what follows.
const blocks = box => [...box.querySelectorAll('.doc-prose')].flatMap(e => [...e.querySelectorAll('h1, h2, h3, p, li, hr, pre code')])
  .map(e => `${e.localName}: ${squash(e.textContent)}`)
const placeholder = 'Then \\<company name> signs.'
for (const [name, before, after, shown] of [
  ['ends in a code block', 'Run the script. Then check the log.', 'Run the script:\n\n```sh\n./x.sh\n```\nThen check the log.',
    ['p: Run the script. script:', 'code: ./x.sh', 'p: Then check the log.']],
  ['ends in a code block before a placeholder', `Run it. ${placeholder}`, `Run it:\n\n~~~\nx\n~~~\n${placeholder}`,
    ['p: Run it. it:', 'code: x', 'p: Then <company name> signs.']],
  ['is a code block to the end', 'Run it.', 'Run it:\n\n```\nx\n```', ['p: Run it.it:', 'code: x']],
  ['ends in indented code', 'a one', 'a one\n\n    x', ['p: a one', 'code: x']],
  ['ends in a rule', 'a one two', 'a b\n\n---\ntwo', ['p: a one b', 'hr: ', 'p: two']],
  ['ends in a heading underline', 'a one two', 'a b\n\nTitle\n===\ntwo', ['p: a one b', 'h1: Title', 'p: two']],
  ['starts with a list', '## Scope\nTODO', '## Scope\n\n- item one\n- item two', ['h2: Scope', 'p: TODO', 'li: item one', 'li: item two']],
  ['starts with a heading', '## Scope\nTODO', '## Scope\n\n### Part\n\ntext', ['h2: Scope', 'p: TODO', 'h3: Part', 'p: text']],
  ['starts with a code block', 'Run it now. Then check.', 'Run it now.\n\n```sh\nx\n```\n\nThen check.', ['p: Run it now.', 'code: x', 'p: Then check.']],
  ['starts with a rule', 'a one. Then check.', 'a one.\n\n---\nNow. Then check.', ['p: a one.', 'hr: ', 'p: Now. Then check.']],
  ['turns words into a code block', 'TODO', '```sh\nx\n```', ['p: TODO', 'code: x']],
]) {
  test(`Track Changes keeps the blocks of a change that ${name}`, async () => {
    const added = await render(before, after)
    assert.deepEqual(blocks(added), shown)
    assert.doesNotMatch(added.textContent, /<\/?(?:ins|del)/)
    // The other way round the same blocks are there, as deleted text.
    const kinds = list => list.map(b => b.split(':')[0]).filter(kind => kind !== 'p')
    const removed = await render(after, before)
    assert.deepEqual(kinds(blocks(removed)), kinds(shown))
    assert.doesNotMatch(removed.textContent, /<\/?(?:ins|del)|```|~~~/)
  })
}

test('Track Changes shows every checkbox of a new task list (#621)', async () => {
  for (const [first, second] of [['- [ ]', '- [x]'], ['1. [X]', '2. [ ]']]) {
    const list = `## Scope\n\n${first} Sign NDA\n${second} Send`
    for (const [from, to, tag] of [['## Scope\nTODO', list, 'ins'], [list, '## Scope\nTODO', 'del']]) {
      const box = await render(from, to)
      assert.deepEqual([...box.querySelectorAll('li')].map(li => [li.querySelector('input')?.checked, squash(li.textContent).replace('TODO', '')]),
        [[!first.includes('[ ]'), 'Sign NDA'], [second.includes('[x]'), 'Send']])
      assert.equal(box.querySelector(`li ${tag}`).textContent.split('\n')[0], 'Sign NDA')
    }
  }
  // A box on its own is marked: nothing else would show that it changed.
  for (const box of ['[x]', '[ ]']) {
    const list = `Tasks:\n\n- ${box} Sign NDA`
    assert.deepEqual(await changedWords('Tasks:\nSign NDA', list), { del: [], ins: [`${box} `] })
    assert.deepEqual(await changedWords(list, 'Tasks:\nSign NDA'), { del: [`${box} `], ins: [] })
  }
  // Not a task: a heading that starts with "[x]".
  assert.equal(markRunInMarkdown('\n\n# [x] a', 'ins', 'c'), '\n\n# <ins class="c">[x] a</ins>')
})

test('Track Changes keeps a backslash at the end of a changed run', async () => {
  // A line break: "a b", then "two".
  const box = await render('a one two', 'a b\\\ntwo')
  assert.equal(squash(box.querySelector('p').textContent), 'a one btwo')
  assert.equal(box.querySelectorAll('br').length, 1)
  // Plain text: the last line has nothing to break before.
  assert.deepEqual(await changedWords('a x', 'a b\\'), { del: ['x'], ins: ['b\\'] })
})

test('a changed run with a lot of blank space is marked quickly', () => {
  const start = performance.now()
  for (const space of [' ', '\n']) markRunInMarkdown(`a${space.repeat(50000)}b${space.repeat(50000)}`, 'ins', 'c')
  assert.ok(performance.now() - start < 1000)
})
