import test from 'node:test'
import assert from 'node:assert/strict'
import { JSDOM } from 'jsdom'

const dom = new JSDOM('<!doctype html><html><body></body></html>')
globalThis.window = dom.window
globalThis.document = dom.window.document
globalThis.Node = dom.window.Node
globalThis.Element = dom.window.Element
globalThis.HTMLElement = dom.window.HTMLElement
globalThis.getComputedStyle = dom.window.getComputedStyle

const { markdownToHtml, htmlToMarkdown, sameMarkdown } = await import('../src/composables/useMarkdownConvert.js')

test('round-trips a Mermaid fence without changing its source', () => {
  const source = '```mermaid\nflowchart TD\n  Draft --> Review --> Approved\n```'

  const html = markdownToHtml(source)

  assert.match(html, /class="language-mermaid"/)
  assert.equal(htmlToMarkdown(html).trim(), source)
})

test('preserves Mermaid info tokens and trailing blank source lines', () => {
  const source = '```mermaid custom-option\nflowchart TD\n  Draft --> Review\n\n```'

  const html = markdownToHtml(source)

  assert.match(html, /data-info-string="mermaid custom-option"/)
  assert.equal(htmlToMarkdown(html).trim(), source)
})

test('keeps custom info tokens when editor controls change language and wrapping', () => {
  const container = document.createElement('div')
  container.innerHTML = markdownToHtml('```mermaid custom-option\nflowchart TD\n  A --> B\n```')
  const pre = container.querySelector('pre')
  pre.setAttribute('data-wrapped', 'true')
  pre.querySelector('code').className = 'language-javascript'

  const markdown = htmlToMarkdown(container.innerHTML).trim()

  assert.match(markdown, /^```javascript custom-option wrap$/m)
})

test('round-trips quotes in a Mermaid fence info string without injecting attributes', () => {
  const source = '```mermaid" data-wrapped="true\nflowchart LR\n  A --> B\n```'

  const html = markdownToHtml(source)

  assert.match(html, /data-info-string="mermaid&quot; data-wrapped=&quot;true"/)
  assert.match(html, /class="language-mermaid&quot;"/)
  assert.equal(htmlToMarkdown(html).trim(), source)
})

test('sameMarkdown ignores editor re-serialisation of an unedited field', () => {
  const stored = '- step one\n- step two\n\n**Bold** note'
  const reserialised = '-   step one\n    \n-   step two\n    \n\n**Bold** note'
  assert.notEqual(stored, reserialised)
  assert.equal(sameMarkdown(reserialised, stored), true)
})

test('sameMarkdown detects a real word change', () => {
  assert.equal(sameMarkdown('- step one\n- step two', '- step one\n- step three'), false)
})

test('sameMarkdown treats empty and undefined alike', () => {
  assert.equal(sameMarkdown('', undefined), true)
  assert.equal(sameMarkdown(null, ''), true)
})

test('htmlToMarkdown(markdownToHtml(x)) is idempotent on its own output', () => {
  for (const x of ['- step one\n- step two\n\n**Bold** note', '-   step one\n    \n-   step two\n    \n\n**Bold** note']) {
    const once = htmlToMarkdown(markdownToHtml(x))
    assert.equal(htmlToMarkdown(markdownToHtml(once)), once)
  }
})

// A table is stored as one HTML block, and markdown ends an HTML block at the
// first blank line. A code block in a cell with an empty line used to split
// the stored table, so on reload the code was cut at the empty line.
function tableWithCode(code) {
  return '<p>before</p><table><tbody><tr><td><pre><code>' + code +
    '</code></pre></td><td><p>x</p></td></tr></tbody></table><p>after</p>'
}

function blankLines(md) {
  const start = md.indexOf('<table')
  const end = md.indexOf('</table>') + '</table>'.length
  return md.slice(start, end).split('\n').filter(line => /^[ \t]*$/.test(line)).length
}

for (const [name, code, text = code] of [
  ['an empty line', 'a\n\nb'],
  ['a line of blanks', 'a\n  \t\nb'],
  ['several empty lines', 'a\n\n\n\nb'],
  ['Windows line endings', 'a\r\n\r\nb', 'a\n\nb'],
]) {
  test(`keeps a table whole when a code block in a cell has ${name}`, () => {
    const md = htmlToMarkdown(tableWithCode(code))
    assert.equal(blankLines(md), 0, md)

    const box = document.createElement('div')
    box.innerHTML = markdownToHtml(md)
    assert.equal(box.querySelectorAll('table').length, 1, box.innerHTML)
    assert.equal(box.querySelector('table code').textContent, text)
    assert.equal(box.querySelectorAll('table td').length, 2)
    assert.equal(box.querySelector('table').nextElementSibling?.textContent, 'after')

    // Saving the reloaded table again stores the same markdown.
    assert.equal(htmlToMarkdown(box.innerHTML), md)
  })
}

test('stores a table without blank lines exactly as before', () => {
  const box = document.createElement('div')
  box.innerHTML = tableWithCode('line one\n  line two\nline three')
  const table = box.querySelector('table').outerHTML
  assert.ok(htmlToMarkdown(box.innerHTML).includes('\n\n' + table + '\n\n'))
})

test('the editor keeps a table whole when a code block in a cell has an empty line', async () => {
  const { Editor } = await import('@tiptap/core')
  const { default: StarterKit } = await import('@tiptap/starter-kit')
  const { Table, TableRow, TableHeader, TableCell } = await import('@tiptap/extension-table')
  const make = content => new Editor({
    extensions: [StarterKit, Table, TableRow, TableHeader, TableCell],
    content,
  })

  const first = make(tableWithCode('a\n\nb'))
  const md = htmlToMarkdown(first.getHTML())
  first.destroy()

  const reloaded = make(markdownToHtml(md))
  const tables = [], codes = []
  reloaded.state.doc.descendants(node => {
    if (node.type.name === 'table') tables.push(node)
    if (node.type.name === 'codeBlock') codes.push(node.textContent)
  })
  assert.equal(tables.length, 1)
  assert.equal(tables[0].firstChild.childCount, 2)
  assert.deepEqual(codes, ['a\n\nb'])
  assert.equal(htmlToMarkdown(reloaded.getHTML()), md)
  reloaded.destroy()
})
