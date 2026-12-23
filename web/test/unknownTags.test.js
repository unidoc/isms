import test from 'node:test'
import assert from 'node:assert/strict'
import { JSDOM } from 'jsdom'
import { Marked } from 'marked'

const dom = new JSDOM('<!doctype html><html><body></body></html>')
globalThis.window = dom.window
globalThis.document = dom.window.document
globalThis.Node = dom.window.Node
globalThis.Element = dom.window.Element
globalThis.HTMLElement = dom.window.HTMLElement

const { parseMd } = await import('../src/composables/useRenderMd.js')
const { markdownToHtml, htmlToMarkdown, sameMarkdown } = await import('../src/composables/useMarkdownConvert.js')
const { buildContentBlocks } = await import('../src/utils/contentBlocks.js')

// Text in angle brackets already stored raw used to be read as an unknown HTML
// tag: hidden on the page and dropped by the editor (#609).
const parsers = [['display', parseMd], ['editor', markdownToHtml]]

function dom_(html) {
  const box = document.createElement('template')
  box.innerHTML = html
  return box.content
}

for (const [parser, parse] of parsers) {
  for (const [md, text] of [
    ['Send to <company name> today, use List<String>.', 'Send to <company name> today, use List<String>.'],
    ['<company>', '<company>'],
    ['a <o:p> b </o:p>', 'a <o:p> b </o:p>'],
    ['<my-tag>\n\ntext', '<my-tag>\ntext'],
    ['[<company>](https://a.example)', '<company>'],
    ['| <company> |\n|---|\n| x </y> |', '<company> x </y>'],
    ['<div>\n<company>\n</div>', '<company>'],
    ['<b>\n<company name>\n</b>', '<company name>'],
  ]) {
    test(`${parser}: shows an unknown tag as text: ${JSON.stringify(md)}`, () => {
      const html = parse(md)
      assert.equal(dom_(html).textContent.trim().replace(/\s+/g, ' '), text.replace(/\s+/g, ' '), html)
      assert.doesNotMatch(html, /&amp;lt;/)
    })
  }

  for (const md of ['<company>\nmore **bold**', '</company>\nmore **bold**', '  <company name>\nmore **bold**', '> <company>\n> more **bold**', '- <company>\n  **bold**']) {
    test(`${parser}: keeps the markdown after a tag on its own line: ${JSON.stringify(md)}`, () => {
      const box = dom_(parse(md))
      assert.equal(box.querySelector('strong')?.textContent, 'bold', parse(md))
      assert.match(box.textContent, /<\/?company/)
    })
  }

  // Nothing here has an unknown tag to show, so marked's own output stands.
  for (const md of [
    '<b>b</b><br><u>u</u> <span style="color: red">c</span> <BR/> <Details>',
    '<details><summary>s</summary>\n\nin **x**\n\n</details>',
    '<div class="diff-block-removed">\n\nold **x**\n\n</div>',
    '<svg viewBox="0 0 10 10"><defs><linearGradient id="g"><stop offset="0"/></linearGradient></defs><foreignObject><math><mfrac><mi>x</mi><mn>2</mn></mfrac></math></foreignObject></svg>',
    '<!-- <company> -->\n**b**',
    'a <!-- <company> --> b',
    '<div title="<company>">\nx\n</div>',
    '<company a=1>\nmore **bold**',
    'x <company data-a="1"> y',
    '<table><tbody><tr><td><p>&lt;company&gt;</p></td></tr></tbody></table>',
    'see <https://a.example> and <a@b.example>',
  ]) {
    test(`${parser}: leaves markup as it was: ${JSON.stringify(md)}`, () => {
      const plain = new Marked({ breaks: true }).parse(md)
      assert.equal(parse(md), plain)
    })
  }

  test(`${parser}: leaves script and style content alone`, () => {
    const md = '<style>\n.x::after{content:"<company>"}\n</style>\n\n<script>\nvar s = "<company>"\n</script>'
    assert.equal(parse(md), new Marked({ breaks: true }).parse(md))
  })

  test(`${parser}: does not turn the inside of an unknown tag into markup`, () => {
    for (const md of [
      '<div>\n<x \'<img src=y onerror=alert(1)>\'>\n</div>',
      '<div>\n<x "><img src=y>\n</div>',
      '<x\n<script>alert(1)</script>>',
      '<div>\n<x "<img>">\n</div>',
      '<div>\n<x <img>\n</div>',
    ]) {
      const before = dom_(new Marked({ breaks: true }).parse(md)).querySelectorAll('img, script').length
      assert.ok(dom_(parse(md)).querySelectorAll('img, script').length <= before, parse(md))
    }
  })
}

test('a long run of unclosed tags does not stall the parser', () => {
  const start = performance.now()
  for (const part of ['<a ', '<x', '<x = ', '<x a="']) parseMd('<div>\n' + part.repeat(20000))
  assert.ok(performance.now() - start < 2000)
})

test('the editor stores a loaded tag escaped, and it stays', () => {
  for (const [stored, saved] of [
    ['Send to <company name> today', 'Send to \\<company name> today'],
    ['<company>', '\\<company>'],
  ]) {
    const first = htmlToMarkdown(markdownToHtml(stored))
    assert.equal(first, saved)
    assert.equal(htmlToMarkdown(markdownToHtml(first)), saved)
    assert.equal(sameMarkdown(first, stored), true)
  }
})

// The hash useDocumentComments and DocumentViewer anchor a comment with.
function hash(block) {
  const s = block.raw || block.html || ''
  let h = 5381
  for (let i = 0; i < s.length; i++) h = ((h << 5) + h + s.charCodeAt(i)) & 0xffffffff
  return h.toString(36)
}

test('comments stay anchored to a block that now shows a tag as text', () => {
  const blocks = buildContentBlocks('Send to <company name> today.\n\n- item <x>\n- two\n\n| a |\n|---|\n| List<String> |\n\n> q <y>\n>\n> r\n\n<company>')
  // Hashes of the same blocks before unknown tags were shown as text.
  assert.deepEqual(blocks.map(hash), ['yjnbrr', '-iyseg7', '-wwzkrz', '-oc2z8s', 'e584fw', 'vinxqb', '-r1sb3l', '8lligm'])
  assert.match(blocks[0].html, /&lt;company name&gt;/)
  assert.match(blocks[7].html, /&lt;company&gt;/)
  assert.doesNotMatch(blocks[0].raw, /&lt;company/)
})

test('blocks an unknown tag used to swallow are anchored as they are now', () => {
  const blocks = buildContentBlocks('Intro\n\n<company>\n\nAfter')
  assert.deepEqual(blocks.map(b => b.tag), ['p', 'p', 'p'])
  assert.equal(hash(blocks[0]), '-c8yewc')
  assert.equal(blocks[1].raw, undefined)
})

test('text without unknown tags gets no extra anchor', () => {
  for (const block of buildContentBlocks('A <b>b</b> paragraph.\n\nAnother')) assert.equal(block.raw, undefined)
})
