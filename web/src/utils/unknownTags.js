// Text in angle brackets such as "<company name>", stored raw, is read by
// markdown as a tag: hidden on the page and dropped by the editor. A tag that
// is no HTML, SVG or MathML element and has no name=value attribute is shown as
// text instead. One marked extension, so the editor and the page agree.
import { Renderer, Tokenizer } from 'marked'
import { escapeHtml } from './html.js'

const ELEMENTS = new Set([
  // HTML, obsolete ones included
  'a abbr acronym address applet area article aside audio b base basefont bdi bdo bgsound big blink',
  'blockquote body br button canvas caption center cite code col colgroup data datalist dd del details',
  'dfn dialog dir div dl dt em embed fieldset figcaption figure font footer form frame frameset h1 h2',
  'h3 h4 h5 h6 head header hgroup hr html i iframe image img input ins isindex kbd keygen label legend',
  'li link listing main map mark marquee menu menuitem meta meter multicol nav nextid nobr noembed',
  'noframes noscript object ol optgroup option output p param picture plaintext pre progress q rb rp rt',
  'rtc ruby s samp script search section select selectedcontent slot small source spacer span strike',
  'strong style sub summary sup table tbody td template textarea tfoot th thead time title tr track tt',
  'u ul var video wbr xmp',
  // SVG
  'altGlyph altGlyphDef altGlyphItem animate animateColor animateMotion animateTransform circle',
  'clipPath color-profile cursor defs desc discard ellipse feBlend feColorMatrix feComponentTransfer',
  'feComposite feConvolveMatrix feDiffuseLighting feDisplacementMap feDistantLight feDropShadow feFlood',
  'feFuncA feFuncB feFuncG feFuncR feGaussianBlur feImage feMerge feMergeNode feMorphology feOffset',
  'fePointLight feSpecularLighting feSpotLight feTile feTurbulence filter font-face font-face-format',
  'font-face-name font-face-src font-face-uri foreignObject g glyph glyphRef hatch hatchpath hkern line',
  'linearGradient marker mask metadata missing-glyph mpath path pattern polygon polyline radialGradient',
  'rect set solidcolor stop svg switch symbol text textPath tref tspan use view vkern',
  // MathML (presentation)
  'annotation annotation-xml maction maligngroup malignmark math menclose merror mfenced mfrac mglyph mi',
  'mlabeledtr mlongdiv mmultiscripts mn mo mover mpadded mphantom mprescripts mroot mrow ms mscarries',
  'mscarry msgroup msline mspace msqrt msrow mstack mstyle msub msubsup msup mtable mtd mtext mtr munder',
  'munderover none semantics',
].join(' ').toLowerCase().split(' '))

// What the HTML parser would not read as a tag, or reads as one, in its order:
//  1. a comment, closed or not;
//  2. "<!...>", "<?...>", "</ ...>" and CDATA, which ends at the first ">"
//     outside SVG;
//  3. a script-like element with its content, left alone;
//  4. a tag: name, attributes as the parser splits them, and ">" or the end.
// No branch can fail once it has started, so the scan stays linear.
const MARKUP = /<!--(?:-?>|[\s\S]*?(?:--!?>|$))|<(?:!|\?|\/(?![a-z]))[^>]*>?|<(script|style|textarea|title|xmp|iframe|noembed|noframes|noscript|plaintext)(?=[\s/>])[\s\S]*?(?:<\/\1(?=[\s/>])[^<>]*>|$)|<\/?([a-z][^\s/>]*)((?:[\s/]|[^\s/>][^\s/>=]*(?:\s*=\s*(?:"[^"]*(?:"|$)|'[^']*(?:'|$)|[^\s>]*))?)*)(>|$)/gi

// Inside SVG and MathML the parser reads tags and CDATA by other rules, so a
// raw HTML block that holds either is left as it is.
const FOREIGN = /<(?:svg|math)(?=[\s/>])/i

// An unknown tag alone on its line: what starts marked's last kind of HTML
// block, without a value attribute. Bounded by the line, unlike marked's rule.
const TAG_LINE = /^ {0,3}<\/?([a-z][^\s/<>]*)(?:[ \t/][^\n<>=]*)?>[ \t]*(?:\n|$)/i

// A bare address that runs into a backslash before "<". A bare email needs no
// such care, as marked's email pattern holds no backslash.
const ADDRESS = /^(?:(?:https?|ftp):\/\/|www\.)[a-z0-9-][^\s<]*\\(?=<)/i

function isUnknown(name) {
  return !ELEMENTS.has(name.toLowerCase())
}

// The unknown tags open at a point in the document. As in the HTML parser, they
// end with the known element they were opened in ("</td>", "</div>"). A closing
// tag without a match here may belong to a tag open around this part.
function openTags(around) {
  const tags = new Map()
  const elements = []
  const elementCount = new Map()
  return {
    element(tag, key) {
      const count = elementCount.get(key) ?? 0
      if (!tag.startsWith('</')) {
        elements.push({ key, inside: [] })
        elementCount.set(key, count + 1)
        return
      }
      for (let ended = count > 0 ? null : key; ended !== key;) {
        const element = elements.pop()
        ended = element.key
        elementCount.set(ended, elementCount.get(ended) - 1)
        for (const opened of element.inside) opened.ended = true
      }
    },
    open(key, asText) {
      const opened = { asText, ended: false }
      if (!tags.has(key)) tags.set(key, [])
      tags.get(key).push(opened)
      elements.at(-1)?.inside.push(opened)
    },
    // The tag it closes, if any.
    close(key) {
      const opened = tags.get(key) ?? []
      while (opened.at(-1)?.ended) opened.pop()
      return opened.pop() ?? around?.close(key)
    },
  }
}

// Decides tag by tag, in document order, whether an unknown one is shown as text.
// A tag holding "<" or "=" is left as it is: the first is one tag with a stray
// "<" inside, the second has a value attribute. A closing tag goes with the
// nearest open tag of its name: shown on its own, it would leave the element open.
function tagPairs(around) {
  const open = openTags(around)
  return function shows(tag, name, attributes, end) {
    const key = name.toLowerCase()
    if (!isUnknown(name)) {
      open.element(tag, key)
      return false
    }
    const asText = Boolean(end) && !/[<=]/.test(name + attributes)
    if (tag.startsWith('</')) return (open.close(key)?.asText ?? true) && asText
    open.open(key, asText)
    return asText
  }
}

// onShown is called when the parse differs from plain marked.
export function unknownTagsAsText(onShown = () => {}) {
  // The HTML parser ends an element with the paragraph, heading, cell, list item
  // or quote it was opened in, so tags are only paired inside one. Tags that start
  // a block are paired by the lexer, the others by the renderer. Text in code gets
  // to neither. A closing tag right after the last line of a paragraph, item or
  // quote is read as part of it, so one without a match there may close an element
  // around it: openBlocks holds those that are left alone.
  let blockShows, inlineShows, openBlocks
  const show = (text, shows) => {
    const shown = text.replace(MARKUP, (match, rawText, name, attributes, end) =>
      name && shows(match, name, attributes, end) ? escapeHtml(match) : match)
    if (shown !== text) onShown()
    return shown
  }
  const startInline = () => {
    inlineShows = tagPairs(openBlocks)
    return false // run marked's own renderer
  }
  // The lexer reads each list item and quote with a call of its own.
  const inOwnScope = rule => function (src) {
    const { lexer } = this
    const blockTokens = lexer.blockTokens
    // Off while it runs: a nested item or quote would wrap this wrapper again, and
    // the stack would grow with the square of the depth.
    const scoped = function (...args) {
      const outer = blockShows
      blockShows = tagPairs()
      lexer.blockTokens = blockTokens
      const tokens = blockTokens.apply(this, args)
      lexer.blockTokens = scoped
      blockShows = outer
      return tokens
    }
    lexer.blockTokens = scoped
    const token = Tokenizer.prototype[rule].call(this, src)
    lexer.blockTokens = blockTokens
    return token
  }
  const inOwnBlock = rule => function (token) {
    const outer = openBlocks
    openBlocks = openTags(outer)
    const html = Renderer.prototype[rule].call(this, token)
    openBlocks = outer
    return html
  }
  // The lexer has escaped the tags that are shown. What it could not see is that
  // an element was closed inside a paragraph, so its next closing tag is text.
  const renderBlock = text => {
    const foreign = FOREIGN.test(text)
    const shown = text.replace(MARKUP, (match, rawText, name) => {
      if (!name) return match
      const key = name.toLowerCase()
      if (!isUnknown(name)) openBlocks.element(match, key)
      else if (!match.startsWith('</')) openBlocks.open(key, false)
      else if (!openBlocks.close(key) && !foreign) return escapeHtml(match)
      return match
    })
    if (shown !== text) onShown()
    return shown
  }
  return {
    hooks: {
      preprocess(src) {
        blockShows = tagPairs()
        openBlocks = openTags()
        startInline()
        return src
      },
    },
    tokenizer: {
      blockquote: inOwnScope('blockquote'),
      list: inOwnScope('list'),
      html(src) {
        const line = TAG_LINE.exec(src)
        if (line && isUnknown(line[1])) {
          // An unknown tag on its own line starts an HTML block that takes the next
          // lines with it. Decline one that is shown, so they stay markdown and the
          // tag is read as an inline one.
          if (blockShows(line[0].trim(), line[1], '', '>')) {
            onShown()
            return undefined
          }
          // The closing tag of an element that is left alone. The lines after it
          // are not part of the element; an indented one is no code either.
          const block = Tokenizer.prototype.html.call(this, line[0])
          if (!block) return block
          const rest = src.slice(line[0].length)
          const blank = /^(?:[ \t]*\n)*/.exec(rest)[0]
          if (blank || !rest.trim()) return { ...block, raw: line[0] + blank, text: line[0] + blank }
          onShown()
          return { ...block, raw: line[0] + (/^(?: {4}| {0,3}\t)[ \t]*/.exec(rest)?.[0] ?? '') }
        }
        const block = Tokenizer.prototype.html.call(this, src)
        if (!block) return block
        if (FOREIGN.test(block.text)) {
          // Left as it is, but its tags still open and close elements.
          for (const [tag, , name, , end] of block.text.matchAll(MARKUP)) if (name) blockShows(tag, name, '=', end)
        } else {
          block.text = show(block.text, blockShows)
        }
        return block
      },
      // marked's bare-address rule runs up to the next "<", so it would take
      // the backslash of "\<" and leave a tag. Run it on the text before.
      url(src) {
        const address = ADDRESS.exec(src)?.[0]
        // An even run of backslashes escapes itself, not the "<".
        if (!address || /\\*$/.exec(address)[0].length % 2 === 0) return false
        onShown()
        return Tokenizer.prototype.url.call(this, address.slice(0, -1))
      },
    },
    renderer: {
      blockquote: inOwnBlock('blockquote'),
      listitem: inOwnBlock('listitem'),
      paragraph: startInline,
      heading: startInline,
      tablecell: startInline,
      // Also the text of a list item without a paragraph, which has tokens.
      text: token => token.tokens ? startInline() : false,
      html: ({ text, block }) => block ? renderBlock(text) : show(text, inlineShows),
    },
  }
}
