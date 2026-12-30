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

const { parseMd, renderMarkdown } = await import('../src/composables/useRenderMd.js')
const { default: DOMPurify } = await import('dompurify')
const { markdownToHtml, htmlToMarkdown, sameMarkdown } = await import('../src/composables/useMarkdownConvert.js')
const { buildContentBlocks } = await import('../src/utils/contentBlocks.js')
const { removeCommentNodes } = await import('../src/utils/removeCommentNodes.js')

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
    '<!-- <company> -->\n**b**',
    'a <!-- <company> --> b',
    '<b>b</b><br><u>u</u> <span style="color: red">c</span> <BR/> <Details>',
    '<details><summary>s</summary>\n\nin **x**\n\n</details>',
    '<div class="diff-block-removed">\n\nold **x**\n\n</div>',
    '<svg viewBox="0 0 10 10"><defs><linearGradient id="g"><stop offset="0"/></linearGradient></defs><foreignObject><math><mfrac><mi>x</mi><mn>2</mn></mfrac></math></foreignObject></svg>',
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

  test(`${parser}: leaves a tag broken by another "<" as it was`, () => {
    for (const md of [
      '<table><tbody><tr><td>if a <b and <x> then kept</td><td>second</td></tr></tbody></table>',
      '<div>\n<company <name> important text\n</div>\n\nNext',
      '<div>\n<a < t="<x "><b u="><img src=q onerror=alert(1)>">\n</div>',
      '<div>\n</ x <y> kept\n</div>',
      '<div>\n<?x <y> kept\n</div>',
    ]) {
      assert.equal(parse(md), new Marked({ breaks: true }).parse(md))
    }
  })

  test(`${parser}: ends CDATA where the HTML parser does`, () => {
    // Outside SVG, CDATA ends at its first ">", so `t="` opens a real value.
    const md = '<div>\n<![CDATA[><a t="]]><y ">kept</a>\n</div>'
    assert.match(dom_(parse(md)).textContent, /kept/, parse(md))
  })

  // The HTML parser reads SVG and MathML by other rules than the scan.
  test(`${parser}: leaves a raw HTML block holding SVG or MathML as it was`, () => {
    for (const md of ['<div>\n<x><svg></x><td>a</td>\n</div>', '<div>\n<math><![CDATA[<x>]]> <company>\n</div>']) {
      assert.equal(parse(md), new Marked({ breaks: true }).parse(md))
    }
  })

  test(`${parser}: adds no element and loses no text in raw HTML`, () => {
    const parts = ['<b ', '<x>', '<company', '<y name', '</x>', 'text', ' ', '"', "'", '=', '>', '<', '</', '<a t="', '<!-- ', '-->', '<!', '<?',
      '<td>', '<table>', '\n', 'img src=q', '<img src=q>', ' u="', '<title>', '</title>', '<style>', '<noscript>', '<plaintext>', '/',
      '<svg>', '</svg>', '<math>', '<![CDATA[', ']]>']
    let seed = 609
    const random = n => (seed = (seed * 48271) % 2147483647) % n
    const counts = root => [...root.querySelectorAll('*')].reduce((all, el) => all.set(el.localName, (all.get(el.localName) || 0) + 1), new Map())
    // Counted, not ordered: text moved out of a table changes place.
    const lost = (before, after) => {
      const left = [...after]
      return [...before.replace(/\s/g, '')].some(c => !left.splice(left.indexOf(c) >>> 0, 1).length)
    }
    for (let i = 0; i < 20000; i++) {
      let body = ''
      for (let n = 1 + random(12); n > 0; n--) body += parts[random(parts.length)]
      // A blank line would end the HTML block, so none is left in it.
      const md = `<div>\n${body.replace(/\n[ \n]*/g, '\n').replace(/^[ \n]*\n|\n$/g, '')}\n</div>`
      const before = dom_(new Marked({ breaks: true }).parse(md))
      const after = dom_(parse(md))
      const had = counts(before)
      // Text may make the parser open a formatting element again around it.
      for (const [name, n] of counts(after)) assert.ok(had.has(name) && (n <= had.get(name) || 'ab'.includes(name)), `more <${name}>: ${JSON.stringify(md)}`)
      assert.ok(!lost(before.textContent, after.textContent.replace(/\s/g, '')), `lost text: ${JSON.stringify(md)}`)
    }
  })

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

// DOMPurify removes an element with no element children whose text and markup
// both look like tags, so a comment beside a shown tag took the whole block.
for (const md of [
  'Send to <company name> <!-- reviewed --> today',
  'Send to \\<company name> <!-- c --> today',
  '# Head <company name> <!-- c -->',
  '- item <company name> <!-- TODO -->',
  'Send to <company name> <?php x ?> today',
  '<div>\n<company name> <!-- c -->\n</div>',
]) {
  test(`a comment does not take a shown tag off the page: ${JSON.stringify(md)}`, () => {
    assert.match(dom_(renderMarkdown(md)).textContent, /<company name>/, renderMarkdown(md))
    const blocks = buildContentBlocks(md)
    assert.equal(blocks.length, 1)
    assert.match(dom_(DOMPurify.sanitize(blocks[0].html)).textContent, /<company name>/, blocks[0].html)
  })
}

const visible = html => dom_(html).textContent.replace(/\s+/g, ' ').trim()
const onPage = md => visible(buildContentBlocks(md).map(b => DOMPurify.sanitize(b.html)).join(' '))

// Comments stay in the parsed HTML: a comment left open in one part is closed by
// a later one, so they can only be told apart once the whole page is parsed.
// `text` is what the page showed before unknown tags were shown, or more.
for (const [md, text] of [
  ['<!-- one --> <!-- two\nlines -->\n\nFirst\n\n<!-- three -->\n\nSecond\n\nThird', 'Second Third'],
  ['<div>\n<!-- draft\n</div>\n\nFirst\n\nSee <!-- note --> this\n\nSecond', 'this Second'],
  ['<div title="\n\n<!-- " -->\n\nkept', 'kept'],
  ['Send to <company name> <![CDATA[x]]> today', 'Send to <company name> today'],
  ['<div>\n<company name> kept <!-- open\n</div>', '<company name> kept'],
]) {
  test(`comments hide what they hid and no more: ${JSON.stringify(md)}`, () => {
    assert.equal(onPage(md), text)
    assert.equal(visible(renderMarkdown(md)), text)
    assert.equal(visible(markdownToHtml(md)), text)
  })
}

test('documents with comments and no unknown tags parse as before', () => {
  const parts = ['<!-- a -->', '<!-- b', 'c -->', '<!-->', '<?x ?>', '<![CDATA[y]]>', '<div>', '</div>', '<div title="', '">', 'text', '**bold**', '- item', '# head', 'x ', '\n', '\n\n']
  let seed = 609
  const random = n => (seed = (seed * 48271) % 2147483647) % n
  for (let i = 0; i < 3000; i++) {
    let md = ''
    for (let n = 1 + random(14); n > 0; n--) md += parts[random(parts.length)]
    assert.equal(parseMd(md), new Marked({ breaks: true }).parse(md), JSON.stringify(md))
  }
})

test('comment nodes are removed before the check that deletes a whole element', () => {
  const clean = DOMPurify.sanitize('<p>&lt;company&gt; <!-- c --></p><svg><style><![CDATA[a<b]]></style></svg>')
  assert.equal(dom_(clean).querySelector('p')?.textContent, '<company> ')
  assert.doesNotMatch(clean, /<!--/)
  assert.equal(dom_(clean).querySelector('style')?.textContent, 'a<b')
  // A form field named "childNodes" shadows the property.
  const form = document.createElement('form')
  form.innerHTML = '<!-- c -->'
  Object.defineProperty(form, 'childNodes', { value: null })
  removeCommentNodes(form)
  assert.equal(form.innerHTML, '')
})

test('removing comments first lets nothing more through', () => {
  const bare = DOMPurify(window)
  const count = html => [...dom_(html).querySelectorAll('*')].map(e => `${e.localName} ${[...e.attributes].map(a => `${a.name}=${a.value}`)}`)
  for (const html of [
    '<style><!--</style><img src=x onerror=alert(1)>-->',
    '<svg><style><!--</style><img src=x onerror=1>--></style></svg>',
    '<noscript><!--</noscript><img src=x onerror=1>-->',
    '<template><!--<img src=x onerror=1>--></template>',
    '<svg><!-- c --><![CDATA[<img src=x onerror=1>]]></svg>',
    '<math><mtext><!--</mtext><img src=x onerror=1>--></mtext></math>',
    '<math><mtext><table><mglyph><style><!--</style><img title="--&gt;&lt;img src=1 onerror=alert(1)&gt;">',
    '<!--<!--><img src=x onerror=1>-->',
    '<p>&lt;a&gt;<!--<!-->&lt;img src=x onerror=1&gt;</p>',
    '<div><!-- <img src=x onerror=1> -->&lt;script&gt;</div>',
  ]) {
    const out = DOMPurify.sanitize(html)
    assert.ok(!dom_(out).querySelector('script, iframe, [onerror]'), `${html} -> ${out}`)
    assert.deepEqual(count(DOMPurify.sanitize(out)), count(out), html)
    // Nothing that was not there without the hook, except an element it kept.
    for (const element of count(out)) assert.ok(count(html).includes(element) || count(bare.sanitize(html)).includes(element), `${element}: ${html}`)
  }
})

test('a line starting with an unknown tag does not stall the parser', () => {
  const start = performance.now()
  for (const part of ['<x>\n# h\n', '<x>\n- a\n']) {
    const md = part.repeat(200000 / part.length)
    parseMd(md)
    markdownToHtml(md)
  }
  assert.ok(performance.now() - start < 5000, `${performance.now() - start} ms`)
})

// marked's bare-address rule runs up to the next "<" and would take the
// backslash of "\\<" with it, leaving a real tag.
for (const [parser, parse] of parsers) {
  test(`${parser}: a bare address ends before "\\<"`, () => {
    for (const [md, text, href] of [
      ['https://a.example/users/\\<user\\_id>/orders', 'https://a.example/users/<user_id>/orders', 'https://a.example/users/'],
      ['www.a.example/\\<user\\_id> x', 'www.a.example/<user_id> x', 'http://www.a.example/'],
      ['a@b.example\\<x>', 'a@b.example<x>', 'mailto:a@b.example'],
      ['https://a.example/x)\\<br>', 'https://a.example/x)<br>', 'https://a.example/x'],
      ['see https://a.example/\\<\\[x\\]\\*\\\\y>', 'see https://a.example/<[x]*\\y>', 'https://a.example/'],
    ]) {
      const box = dom_(parse(md))
      assert.equal(box.textContent.trim(), text, parse(md))
      assert.equal(box.querySelector('a').getAttribute('href'), href)
    }
  })

  test(`${parser}: leaves other addresses as marked reads them`, () => {
    for (const md of ['https://a.example/x\\\\<br> y', 'https://a.example/a\\_b\\ c', 'www.a.example/x<br>', '<https://a.example> \\<x>']) {
      const plain = new Marked({ breaks: true }).parse(md)
      assert.equal(parse(md), plain)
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

// A tag shown as text in a raw HTML block leaves bare text beside the elements
// of that block, which has to reach the page too.
const { compileSfc, renderSfc } = await import('./support/renderSfc.js')
const viewer = await compileSfc(new URL('../src/components/DocumentViewer.vue', import.meta.url).pathname, { stubChildren: true })
for (const [md, texts] of [
  ['<br>\n<company name> must sign here\n\nNext.', ['', '<company name> must sign here', 'Next.']],
  ['<div>\na\n</div>\n<company name> must sign here\n\nNext.', ['a', '<company name> must sign here', 'Next.']],
  ['<br>\n<company name> must <b>sign</b> here', ['', '<company name> must sign here']],
  ['<br>\n<b>Note</b> <company name> must sign', ['', 'Note <company name> must sign']],
  ['<br>\n<br>\n<company name> must sign', ['', '', '<company name> must sign']],
  ['<br>\nplain text\n\nNext.', ['', 'plain text', 'Next.']],
  ['<br>\n<company name> signs\n<div>b</div>\nand <x>', ['', '<company name> signs', 'b', 'and <x>']],
  ['> <br>\n> <company name> must sign here\n>\n> Next.', ['', '<company name> must sign here', 'Next.']],
  ['<br>\n<company name> &lt;img src=x onerror=alert(1)&gt;', ['', '<company name> <img src=x onerror=alert(1)>']],
]) {
  test(`text beside raw HTML stays on the page: ${JSON.stringify(md)}`, async () => {
    const blocks = buildContentBlocks(md).map(b => DOMPurify.sanitize(b.html))
    assert.deepEqual(blocks.map(visible), texts)
    assert.ok(blocks.every(html => !dom_(html).querySelector('img')))
    const page = dom_(await renderSfc(viewer, { content: md, showComments: false }))
    const shown = [...page.querySelectorAll('.comment-block')].map(e => e.textContent.replace(/\s+/g, ' ').trim())
    assert.equal(shown.length, texts.length)
    texts.forEach((text, i) => assert.ok(shown[i].includes(text), `${shown[i]} / ${text}`))
  })
}

test('bare text gets its own block only where there is some', () => {
  assert.deepEqual(buildContentBlocks('<br>\n<b>a</b>\n<i>b</i>\n<!-- c -->').map(b => b.html), ['<br>', '<b>a</b>', '<i>b</i>'])
  // The block that swallowed the text before keeps its comments.
  const blocks = buildContentBlocks('<br>\n<company name> must sign here')
  assert.equal(blocks[1].raw, '<company name=""> must sign here</company>')
})

test('comments stay anchored to a block that gained the bare text beside it', () => {
  const blocks = buildContentBlocks('<br>\n<b>Note</b> must sign here\n\nNext.')
  assert.equal(blocks[1].html, '<p><b>Note</b> must sign here\n\n</p>')
  assert.deepEqual(blocks.map(b => b.raw ?? b.html), ['<br>', '<b>Note</b>', '<p>Next.</p>'])
  // The same number of blocks, but not the same ones: no comment may move.
  const other = buildContentBlocks('<div>x</div>\n<b>a</b> b <i>c</i>\n<div>d</div>\ne')
  assert.deepEqual(other.map(b => b.text.trim()), ['x', 'a b c', 'd', 'e'])
  assert.ok(other.every(b => b.raw === undefined))
  // Nor in a document that also shows a tag as text.
  const both = buildContentBlocks('<div>x</div>\n<b>a</b> b <i>c</i>\n<div>d</div>\ne\n\nSend to <company name>')
  assert.deepEqual(both.map(b => b.text.trim()), ['x', 'a b c', 'd', 'e', 'Send to <company name>'])
  assert.ok(both.every(b => b.raw === undefined))
  // Blocks that do line up keep them, also where markdown is rendered now.
  assert.deepEqual(buildContentBlocks('Send to <company name> now.\n\n<x>\nsee **this**').map(b => b.raw),
    ['<p>Send to <company name=""> now.</company></p>', '<x>\nsee **this**</x>'])
})

// Such a tag is left alone; its closing tag was shown as text, so the element
// stayed open and the next save stored "\\</city>" (#621).
test('the closing tag of an unknown tag with an attribute is left alone', () => {
  const inline = 'In <city code="RVK">Reykjavik</city> now'
  assert.equal(visible(renderMarkdown(inline)), 'In Reykjavik now')
  assert.equal(htmlToMarkdown(markdownToHtml(inline)), 'In Reykjavik now')

  const lines = '<my-note type="info">\ntext\n</my-note>\n\nPara one.\n\nPara two.'
  assert.deepEqual(buildContentBlocks(lines).map(b => b.text.trim()), ['text', 'Para one.', 'Para two.'])
  assert.equal(htmlToMarkdown(markdownToHtml(lines)), 'text\n\nPara one.\n\nPara two.')

  // The closing tag in a paragraph of its own, in another case.
  const apart = buildContentBlocks('<My-note a="1">\n\npara\n\n</my-NOTE>\n\nNext')
  assert.deepEqual(apart.map(b => b.text.trim()), ['para', 'Next'])

  // Markup in code before it does not hide the opening tag.
  assert.equal(visible(renderMarkdown('`<title>` ' + inline)), '<title> In Reykjavik now')

  // One that comes first closes nothing.
  assert.equal(visible(renderMarkdown('see </city>\n\n<city code="1">')), 'see </city>')

  // Not carried over to the next text, nor to other names.
  for (const parse of [parseMd, markdownToHtml]) {
    parse(inline)
    assert.equal(visible(parse('typed </city> alone')), 'typed </city> alone')
    assert.equal(visible(parse('<city code="1">a</city> </town>')), 'a </town>')
  }
})

// Pairs by nesting, and only by tags that are tags: not in code, not escaped.
for (const [md, text, saved] of [
  ['<city>Oslo</city> and <city code="RVK">Reykjavik</city> now', '<city>Oslo</city> and Reykjavik now', '\\<city>Oslo\\</city> and Reykjavik now'],
  ['<city code="RVK">Reykjavik</city> and <city>Oslo</city> now', 'Reykjavik and <city>Oslo</city> now', 'Reykjavik and \\<city>Oslo\\</city> now'],
  ['<city code="1">a <city>b</city> c</city> d', 'a <city>b</city> c d', 'a \\<city>b\\</city> c d'],
  ['`</city>` <city code="RVK">Reykjavik</city> now', '</city> Reykjavik now', '`</city>` Reykjavik now'],
  ['Use `<city code="RVK">`. Write <city>Oslo</city> now', 'Use <city code="RVK">. Write <city>Oslo</city> now', 'Use `<city code="RVK">`. Write \\<city>Oslo\\</city> now'],
  ['\\<city code="x"> <city>Oslo</city> now', '<city code="x"> <city>Oslo</city> now', '\\<city code="x"> \\<city>Oslo\\</city> now'],
]) {
  test(`a closing tag goes with its own opening tag: ${md}`, () => {
    assert.equal(visible(renderMarkdown(md)), text)
    assert.equal(htmlToMarkdown(markdownToHtml(md)), saved)
  })
}

test('a closing tag on its own line goes with its own opening tag', () => {
  const texts = md => buildContentBlocks(md).map(b => b.text.replace(/\s+/g, ' ').trim())
  const fence = '```\n<my-note type="info">\n```\n\n'
  assert.deepEqual(texts(`${fence}<my-note>\ntext\n\n</my-note>\n\nNext`).slice(1), ['<my-note>text', '</my-note>', 'Next'])
  assert.deepEqual(texts('<my-note>\n\na\n\n</my-note>\n\n<my-note type="info">\n\nb\n\n</my-note>\n\nNext'),
    ['<my-note>', 'a', '</my-note>', 'b', 'Next'])
})

// An element ends with the paragraph, cell or item it was opened in.
for (const [md, texts, saved] of [
  ['Start with <city code="RVK"> here.\n\nEnd with </city> there.', ['Start with here.', 'End with </city> there.'], 'Start with here.\n\nEnd with \\</city> there.'],
  ['- a <city code="RVK"> b\n- c </city> d', ['a b', 'c </city> d'], '-   a b\n-   c \\</city> d'],
  ['# A <city code="RVK">\n\nEnd </city>', ['A', 'End </city>'], '# A\n\nEnd \\</city>'],
  ['> <city code="RVK">\n> a\n\n</city>\n\nb', ['a', '</city>', 'b']],
  // A tag inside the element does not take its closing tag.
  ['<note type="x">\n\nUse <note> here\n\n</note>\n\nP1\n\nP2', ['Use <note> here', 'P1', 'P2'], 'Use \\<note> here\n\nP1\n\nP2'],
  // The line after a closing tag is markdown.
  ['<my-note type="a">\n\ntext</my-note>\n\nUse <my-note> here.\n\n</my-note>\nmore **bold**', ['text Use <my-note> here. </my-note> more bold']],
  ['<my-note type="info">\n<svg viewBox="0 0 10 10"></svg>\n\ntext\n\n</my-note>\nmore **bold**', ['text', 'more bold'], 'text\n\nmore **bold**'],
]) {
  test(`unknown tags are paired where they are open: ${JSON.stringify(md)}`, () => {
    assert.deepEqual(buildContentBlocks(md).map(b => b.text.replace(/\s+/g, ' ').trim()), texts)
    const stored = htmlToMarkdown(markdownToHtml(md))
    if (saved) assert.equal(stored, saved)
    if (md.includes('**')) assert.match(stored, /more \*\*bold\*\*$/)
  })
}

// Without a blank line before it, the closing tag is read as part of the last
// paragraph, item or quote.
for (const [md, text, saved] of [
  ['First.\n\nSecond.\n</note>\n\nNext.', 'First. Second. Next.', 'First.\n\nSecond.\n\nNext.'],
  ['\nFirst.\n\nSecond.</note>\n\nNext.', 'First. Second. Next.', 'First.\n\nSecond.\n\nNext.'],
  ['\n- a\n</note>\n\nNext.', 'a Next.', '-   a\n\nNext.'],
  ['\n> a\n</note>\n\nNext.', 'a Next.', '> a\n\nNext.'],
  ['\n> - a\n</note>\n\nNext.', 'a Next.', '> -   a\n\nNext.'],
  ['\n## H\n</note>\n\nNext.', 'H Next.', '## H\n\nNext.'],
  // It closes one element only: the next one is text.
  ['First.\n\nSecond.\n</note>\n\nThird </note> x', 'First. Second. Third </note> x', 'First.\n\nSecond.\n\nThird \\</note> x'],
  ['First.\n\nSecond.\n</note>\n\n</note>\n\nNext.', 'First. Second. </note> Next.', 'First.\n\nSecond.\n\n\\</note>\n\nNext.'],
  // An element opened in a quote ends with it.
  ['\n> <note a="1">\n> q\n\nSecond.\n</note>\n\nThird </note> x', 'q Second. Third </note> x'],
]) {
  test(`a closing tag right after text closes the element around it: ${JSON.stringify(md)}`, () => {
    const doc = '<note type="x">\n' + md
    const flat = buildContentBlocks(doc).map(b => b.text).join(' ').replace(/\s+/g, ' ').trim()
    assert.equal(flat, text)
    if (saved) assert.equal(htmlToMarkdown(markdownToHtml(doc)).replace(/\s*\n(?:>\s*)?\n\s*/g, '\n\n'), saved)
  })
}

test('a cell does not take the closing tag of another one', () => {
  const html = renderMarkdown('| a | b |\n|---|---|\n| x <city code="1"> | y </city> |')
  assert.deepEqual([...dom_(html).querySelectorAll('td')].map(td => td.textContent.trim()), ['x', 'y </city>'])
})

test('a block that only held an image gives its comments to no other block', () => {
  const blocks = buildContentBlocks('<div>x</div>\n<b>a</b> b <i>![c](c.png)</i>\n<div>![d](d.png)</div>\ne')
  assert.equal(blocks.at(-1).text.trim(), 'e')
  assert.ok(blocks.every(b => b.raw === undefined))
})

test('an image keeps its comments when the caption beside it is shown', () => {
  const blocks = buildContentBlocks('<img src="logo.png">\nCaption text\n\nNext.')
  assert.deepEqual(blocks.map(b => b.text.trim()), ['Caption text', 'Next.'])
  assert.equal(blocks[0].raw, '<img src="logo.png">')
})

test('an image in a quote keeps its comments when the caption beside it is shown', () => {
  const image = '<blockquote><img src="logo.png"></blockquote>'
  const blocks = buildContentBlocks('> Intro\n>\n> <img src="logo.png">\n> Caption text')
  assert.deepEqual(blocks.map(b => [b.text.trim(), b.raw]), [['Intro', undefined], ['Caption text', image]])
  // Not when another block takes its place.
  const moved = buildContentBlocks('> Intro\n>\n> <div>x</div>\n> <b>a</b> b <i>![c](c.png)</i>\n> <div>![d](d.png)</div>\n> e')
  assert.equal(moved.at(-1).text.trim(), 'e')
  assert.ok(moved.every(b => b.raw === undefined))
})

test('deeply nested quotes and lists still open', () => {
  const depth = 400
  const lines = (count, line) => Array.from({ length: count }, (_, i) => line(i)).join('\n')
  for (const [name, md] of [
    ['quote', '>'.repeat(depth) + ' <city code="1">x</city>'],
    ['list', '- '.repeat(depth) + '<city code="1">x</city>'],
    ['indented list', lines(depth, i => '  '.repeat(i) + '- x')],
    ['quotes and lists', '> - '.repeat(depth / 2) + 'x'],
    ['quote with a line after it', '>'.repeat(depth) + ' x\ny'],
    ['list with a line after it', '> ' + '- '.repeat(depth) + 'x\ny'],
    // Few levels: marked itself is slow on this one.
    ['quote that loses a level per line', lines(16, i => '>'.repeat(16 - i) + ' x')],
  ]) {
    for (const parse of [parseMd, markdownToHtml, buildContentBlocks]) assert.doesNotThrow(() => parse(md), name)
  }
})

test('a tag that is left open ends with the item, cell or element it is in', () => {
  for (const [md, text, saved] of [
    ['- <city code="RVK">\n- </city>', '</city>', /\\<\/city>/],
    ['- a\n\n  <city code="RVK">\n\n- b </city> c', 'a b </city> c', /b \\<\/city> c/],
    ['<table><tr><td>Start <city code="RVK"> here</td><td>End </city> there</td></tr></table>', 'Start hereEnd </city> there', /End (?:&lt;|\\<)\/city/],
    ['<div>Start <city code="RVK"> here</div>\n<div>End </city> there</div>', 'Start here End </city> there', /End \\<\/city> there/],
    ['<div>\n\n<city code="RVK">\n\n</div>\n\nEnd </city> there', 'End </city> there', /End \\<\/city> there/],
    ['a <span><city code="RVK"> b</span> </city> c', 'a b </city> c', /b \\<\/city> c/],
    // Still closed inside it.
    ['<div><city code="RVK">Reykjavik</city> now</div>', 'Reykjavik now', /^Reykjavik now$/],
    ['<div>\n<city code="RVK"><b>Reykjavik</b> x</city> now\n</div>', 'Reykjavik x now', /^\*\*Reykjavik\*\* x now$/],
  ]) {
    assert.equal(visible(renderMarkdown(md)).replace(/\s+/g, ' ').trim(), text, md)
    assert.match(htmlToMarkdown(markdownToHtml(md)), saved, md)
  }
})

test('an indented line after a closing tag is no code', () => {
  for (const indent of ['    ', '\t', '      ']) {
    const md = `<my-note type="info">\n\ntext\n\n</my-note>\n${indent}Signed by HR`
    assert.equal(htmlToMarkdown(markdownToHtml(md)), 'text\n\nSigned by HR')
  }
  // After a blank line it is.
  assert.match(renderMarkdown('<my-note type="info">\n\ntext\n\n</my-note>\n\n    code'), /<pre>/)
})

test('many closing tags on their own lines do not stall the parser', () => {
  const start = performance.now()
  parseMd('<x a="1">\n'.repeat(30000) + '\n' + '</x>\n'.repeat(30000))
  assert.ok(performance.now() - start < 1500)
})

test('a long run of unclosed images does not stall the page', () => {
  const start = performance.now()
  for (const part of ['![', '](', '![![![]']) buildContentBlocks(`a <x> b\n\n${part.repeat(16000)}`)
  assert.ok(performance.now() - start < 1500)
})

test('comments stay anchored where an unknown tag holds a link or an image', () => {
  for (const link of ['[policy](https://a.example/p)', '[policy](https://a.example/p "Title") ![alt](i.png)']) {
    const note = `<note>\nSee ${link}\n</note>`
    const blocks = buildContentBlocks(`Send to <company name> now.\n\n${note}\n\nNext.`)
    assert.deepEqual(blocks.map(b => b.raw ?? b.html), ['<p>Send to <company name=""> now.</company></p>', note, '<p>Next.</p>'])
  }
})
