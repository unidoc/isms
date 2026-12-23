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

// Text in angle brackets typed in the editor used to be stored as an HTML tag:
// hidden on the page, and deleted from the file by the next save (#609).
async function editorFor() {
  const { Editor } = await import('@tiptap/core')
  const { default: StarterKit } = await import('@tiptap/starter-kit')
  const { default: CodeBlock } = await import('@tiptap/extension-code-block')
  const { Table, TableRow, TableHeader, TableCell } = await import('@tiptap/extension-table')
  const { default: Highlight } = await import('@tiptap/extension-highlight')
  const { TextStyle } = await import('@tiptap/extension-text-style')
  const { default: Color } = await import('@tiptap/extension-color')
  const { default: Link } = await import('@tiptap/extension-link')
  return content => new Editor({
    extensions: [
      StarterKit.configure({ heading: { levels: [1, 2, 3, 4] }, codeBlock: false }),
      CodeBlock, Table, TableRow, TableHeader, TableCell,
      Highlight.configure({ multicolor: true }), TextStyle, Color,
      Link.configure({ openOnClick: false }),
    ],
    content,
  })
}

// Saves what an editor holds, reopens it and saves again, twice. The text the
// editor shows and the stored markdown must not move after the first save.
// `settles` is how many reloads may still change the markdown (never the text):
// a bare email or address becomes a link on reload, turndown escapes a ">" that
// starts a text node, and a link's address is encoded on the reload after.
async function roundTrip(content, { settles = 0 } = {}) {
  const make = await editorFor()
  const snapshot = editor => ({
    text: editor.state.doc.textBetween(0, editor.state.doc.content.size, '\n'),
    md: htmlToMarkdown(editor.getHTML()),
    html: editor.getHTML(),
  })
  let editor = make(content)
  const first = snapshot(editor)
  editor.destroy()
  let saved = first.md
  for (let i = 0; i < settles + 2; i++) {
    editor = make(markdownToHtml(saved))
    const next = snapshot(editor)
    editor.destroy()
    assert.equal(next.text, first.text, `text after save ${i + 1}: ${saved}`)
    if (i >= settles) assert.equal(next.md, saved, `markdown after save ${i + 1}`)
    saved = next.md
  }
  return first
}

const typed = s => s.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')

for (const text of [
  'Send to <company name> today',
  'use List<String> and Map<K, V>',
  'a </b> c',
  '<!-- c -->',
  '<company>',
  'x < 5 and y > 3',
  'a<b',
  'ends with <',
  'path \\<x>',
  'a <?php x ?> <!DOCTYPE html> b',
  '<img src=x onerror=alert(1)>',
  '<script>alert(1)</script>',
  'see <a href="https://a.example/x">y</a>',
  '<mailto:a@b.example> <tel:123> <javascript:alert(1)> <data:text/html,x>',
  'write <a@b.example> now',
]) {
  test(`keeps typed text: ${text}`, async () => {
    const saved = await roundTrip(`<p>${typed(text)}</p>`, { settles: text.includes('@') ? 1 : text.includes('://') ? 2 : 0 })
    assert.equal(saved.text, text)
    const box = document.createElement('template')
    box.innerHTML = markdownToHtml(saved.md)
    assert.equal(box.content.querySelector('img, script, company, string'), null)
  })
}

for (const [name, content, text] of [
  ['link text', '<p><a href="https://a.example/x">&lt;company&gt;</a></p>', '<company>'],
  ['a heading', '<h2>About &lt;company&gt;</h2>', 'About <company>'],
  ['a list item', '<ul><li><p>&lt;company&gt;</p></li></ul>', '<company>'],
  ['a blockquote', '<blockquote><p>&lt;company&gt;</p></blockquote>', '<company>'],
  ['a table cell', '<table><tbody><tr><td><p>&lt;company&gt;</p></td></tr></tbody></table>', '<company>'],
  // Colour, highlight and underline are dropped on save, splitting "<" from the word.
  ['a highlighted word', '<p>&lt;<mark>company</mark>&gt;</p>', '<company>'],
  ['a coloured word', '<p>&lt;<span style="color: red">company</span>&gt;</p>', '<company>'],
  ['an underlined word', '<p>&lt;<u>company</u>&gt;</p>', '<company>'],
  ['a bold word', '<p>&lt;<strong>company</strong>&gt;</p>', '<company>'],
  // The closing ">" is in the same run as the word, so "<" alone must be escaped.
  // An element name, so that only the escape keeps it from being read as one.
  ['a highlighted word and its bracket', '<p>&lt;<mark>address&gt;</mark></p>', '<address>'],
]) {
  test(`keeps angle brackets around ${name}`, async () => {
    const saved = await roundTrip(content, { settles: name.includes('word') ? 1 : 0 })
    assert.ok(saved.text.includes(text), `${saved.text} / ${saved.md}`)
  })
}

test('keeps a web address in angle brackets as a link', () => {
  for (const address of ['http://a.example/x', 'https://a.example/x', 'ftp://a.example/x', 'HTTPS://A.EXAMPLE']) {
    const md = htmlToMarkdown(`<p>see &lt;${address}&gt; now</p>`)
    assert.equal(md, `see <${address}> now`)
    assert.match(markdownToHtml(md), new RegExp(`<a href="${address}">${address}</a> now`))
  }
})

test('keeps an address that formatting splits from its brackets', async () => {
  const saved = await roundTrip('<p>&lt;<a href="https://a.example/x">https://a.example/x</a>&gt;</p>')
  assert.equal(saved.text, '<https://a.example/x>')
})

// marked's bare-address rule runs up to the next "<" and would take the
// backslash of "\<" with it, so the parsers end the address there instead.
for (const text of [
  'GET https://a.example/users/<user_id>/orders now',
  'www.a.example/<user_id> x',
  'write a@b.example<x> now',
  'https://a.example/a<b<c>',
  'www.a.example/<br>',
  'https://a.example/<[x]*y> and https://a.example/<a\\b>',
]) {
  for (const [name, content] of [
    ['plain', `<p>${typed(text)}</p>`],
    ['link-marked', `<p>${typed(text).replace(/(https:\/\/a\.example\/(users\/)?)/, '<a href="$1">$1</a>')}</p>`],
  ]) {
    test(`keeps brackets that follow a bare address, ${name}: ${text}`, async () => {
      const saved = await roundTrip(content, { settles: 1 })
      assert.equal(saved.text, text)
      assert.match(saved.md, /\\</)
      assert.doesNotMatch(saved.md, /&lt;/)
    })
  }
}

test('keeps typed entity text as the brackets it shows', async () => {
  const make = await editorFor()
  let editor = make(markdownToHtml(htmlToMarkdown('<p>&amp;lt;x&amp;gt;</p>')))
  const md = htmlToMarkdown(editor.getHTML())
  editor.destroy()
  assert.equal(md, '\\<x>')
  assert.equal((await roundTrip(markdownToHtml(md))).text, '<x>')
})

test('leaves code, Mermaid and text without tags unchanged', () => {
  for (const md of [
    'Use `List<String>` here',
    '```\n<company> \\<x>\n```',
    '```mermaid\nflowchart LR\n  A["<br/>"] --> B\n```',
    'x < 5 and y > 3, a < = b < - c',
  ]) {
    assert.equal(htmlToMarkdown(markdownToHtml(md)), md)
  }
})

test('sameMarkdown keeps an untouched field with angle brackets unchanged', () => {
  for (const stored of ['Send to <company name>', 'Send to \\<company name>', '<company>\nmore', 'List<String>']) {
    assert.equal(sameMarkdown(htmlToMarkdown(markdownToHtml(stored)), stored), true, stored)
  }
})

// marked hides "<(?! )[^<>]*?>" from its search for closing marks, so a raw "<5"
// paired with a later ">" took the formatting around it with it.
// Each visible character with its marks. Spaces are left out, as turndown moves
// those at the edge of a formatted run outside it.
function marked_(editor) {
  const chars = []
  editor.state.doc.descendants(node => {
    if (!node.isText) return
    const marks = node.marks.map(mark => mark.type.name).sort().join('+')
    for (const c of node.text) if (c !== ' ') chars.push(marks ? `${c}(${marks})` : c)
  })
  return chars.join('')
}

// Saves, reopens and saves three times; returns what differs from what was typed.
function cycles(make, content) {
  let editor = make(content)
  const typedAs = marked_(editor)
  let md = htmlToMarkdown(editor.getHTML())
  editor.destroy()
  const stored = md
  for (let i = 1; i <= 3; i++) {
    editor = make(markdownToHtml(md))
    const now = marked_(editor)
    md = htmlToMarkdown(editor.getHTML())
    editor.destroy()
    if (now !== typedAs) return { stored, typedAs, now, save: i }
  }
  return null
}

const tags = { bold: 'strong', italic: 'em', strike: 's', code: 'code', link: 'a href="https://a.example/x"' }
const wrap = (mark, html) => `<${tags[mark]}>${html}</${tags[mark].split(' ')[0]}>`

for (const mark of Object.keys(tags)) {
  for (const content of [
    `<p>Reply in ${wrap(mark, '&lt;5 minutes')} to &lt;company name&gt;</p>`,
    `<p>${wrap(mark, '&lt;3')} for &lt;user_id&gt;</p>`,
    `<p>${wrap(mark, '&lt;24h')} now List&lt;String&gt;</p>`,
    `<p>a &lt;5 and ${wrap(mark, 'b')} &lt;x&gt;</p>`,
    `<p>${wrap(mark, 'x')} then &lt;=5 and ${wrap(mark, '&lt;- y')} z&gt;</p>`,
    `<p>to &lt;name&gt; in ${wrap(mark, '&lt;$x')} or ${wrap(mark, '&lt;日本')} a&gt;</p>`,
    `<p>${wrap(mark, 'a &lt; ')}then &lt;x&gt;</p>`,
  ]) {
    test(`keeps text and formatting: ${content}`, async () => {
      assert.equal(cycles(await editorFor(), content), null)
    })
  }
}

test('keeps text and formatting of random paragraphs holding "<"', async () => {
  const make = await editorFor()
  let seed = 609
  const random = n => (seed = (seed * 48271) % 2147483647) % n
  const pick = list => list[random(list.length)]
  const pieces = ['<', '<', '<', '>', '5', '24h', '=', '-', '$', '%', '!', '?', '/', ':', '.', '(', ')', '"', '\'', '*', '_', '#', '+', '[', ']', '`', '\\', '日本', 'x', 'name', ' ', ' ']
  // Some formatting does not survive whatever it holds, such as italic text
  // ending in "*". A paragraph counts when it round-trips with "{" for "<".
  let checked = 0
  for (let i = 0; i < 600; i++) {
    const parts = []
    for (let n = 2 + random(4); n > 0; n--) {
      let text = ''
      for (let m = 1 + random(5); m > 0; m--) text += pick(pieces)
      text = text.trim() || '<5'
      const mark = pick(['bold', 'italic', 'strike', 'link', 'code', '', ''])
      // Code is stored as typed, and marked's mask does not see a code span that
      // holds a backtick, so a "<" in one can still pair with a later ">".
      if (mark === 'code') text = text.replaceAll('`', "'")
      parts.push(mark ? wrap(mark, typed(text)) : typed(text))
    }
    const content = `<p>see ${parts.join(' ')} to &lt;x&gt; end</p>`
    if (cycles(make, content.replaceAll('&lt;', '{'))) continue
    checked++
    assert.equal(cycles(make, content), null, content)
  }
  assert.ok(checked > 300, `${checked}`)
})

test('escapes "<" unless a space and more text follow it', () => {
  assert.equal(htmlToMarkdown('<p>x &lt;5, x&lt;=5, a &lt;- b, x &lt; 5 and y &lt;  2</p>'), 'x \\<5, x\\<=5, a \\<- b, x < 5 and y < 2')
  assert.equal(htmlToMarkdown('<p>ends &lt; </p>'), 'ends \\<')
})

test('sameMarkdown keeps an untouched field with "<5" unchanged', () => {
  for (const stored of ['Reply in <5 minutes', 'Reply in \\<5 minutes', 'x<=5 and **<3**']) {
    assert.equal(sameMarkdown(htmlToMarkdown(markdownToHtml(stored)), stored), true, stored)
  }
})
