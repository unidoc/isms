// Text in angle brackets such as "<company name>", stored raw, is read by
// markdown as a tag: hidden on the page and dropped by the editor. A tag that
// is no HTML, SVG or MathML element and has no name=value attribute is shown as
// text instead. One marked extension, so the editor and the page agree.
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

// Comments, CDATA and the content of script-like elements match first, so what
// looks like a tag inside them is left alone. The last branch is a tag: its
// name, then its attributes, where "<" and ">" may sit in a quoted value only.
// An unquoted "<" ends the attempt, which keeps a run of unclosed tags linear.
const MARKUP = /<!--[\s\S]*?(?:-->|$)|<!\[CDATA\[[\s\S]*?(?:\]\]>|$)|<(script|style|textarea|title)(?=[\s/>])[\s\S]*?(?:<\/\1\s*>|$)|<\/?([a-z][^\s/<>]*)(?=[\s/>])((?:=\s*"[^"]*"(?=[\s/>])|=\s*'[^']*'(?=[\s/>])|=(?!\s*["'])|[^<>=])*)>/gi
const TAG_AT_START = new RegExp(MARKUP.source, 'iy')

function isText(name, attributes) {
  return !!name && !ELEMENTS.has(name.toLowerCase()) && !attributes.includes('=')
}

// The whole tag is escaped, so nothing inside it can become markup.
function showUnknownTags(html) {
  return html.replace(MARKUP, (tag, rawText, name, attributes) => isText(name, attributes) ? escapeHtml(tag) : tag)
}

// onShown is called when the parse differs from plain marked.
export function unknownTagsAsText(onShown = () => {}) {
  return {
    tokenizer: {
      // An unknown tag on its own line starts an HTML block that takes the next
      // lines with it. Decline it (undefined), so they stay markdown and the tag
      // is read as an inline one; false runs marked's own rule.
      html(src) {
        const block = this.rules.block.html.exec(src)
        if (!block) return false
        TAG_AT_START.lastIndex = 0
        const first = TAG_AT_START.exec(block[0].trimStart())
        if (!first || !isText(first[2], first[3])) return false
        onShown()
        return undefined
      },
    },
    renderer: {
      html({ text }) {
        const shown = showUnknownTags(text)
        if (shown !== text) onShown()
        return shown
      },
    },
  }
}
