// Shared markdown <-> HTML conversion used by DocumentEditor and MarkdownField.
// Both editors are tiptap-based and need the same lossless round-trip behaviour.
//
// - markdownToHtml: feeds tiptap's setContent on load
// - htmlToMarkdown: serializes tiptap output back to markdown for storage
//
// Tables are kept as raw HTML in markdown (turndown rule below) — pipe tables
// would lose cell formatting/colors/structure. MarkdownField doesn't enable
// the table extension, but the rule is harmless when no tables are present.
//
// Note: markdown spec collapses multiple blank lines into one separator. For
// visual spacing, use Shift+Enter (preserved as <br>) or `---` (horizontal rule).

import { Marked } from 'marked'
import TurndownService from 'turndown'
import { gfm } from 'turndown-plugin-gfm'
import { escapeHtml } from '../utils/html.js'
import { unknownTagsAsText } from '../utils/unknownTags.js'

// Dedicated parser so the custom code renderer (which carries the complete
// fence info string and per-block `wrap` flag) doesn't leak globally.
const mdParser = new Marked({ breaks: true })
mdParser.use(unknownTagsAsText())
mdParser.use({
  renderer: {
    // Preserve the complete fenced info string so Mermaid options survive an
    // edit/save cycle. Language and wrap are also exposed as normal editor
    // attributes so the code-block controls remain interactive.
    code(token) {
      const infoString = (token.lang || '').trim()
      const info = infoString.split(/\s+/).filter(Boolean)
      const lang = info[0] || ''
      const wrapped = info.includes('wrap')
      const langClass = lang ? ` class="language-${escapeHtml(lang)}"` : ''
      const wrapAttr = wrapped ? ' data-wrapped="true"' : ''
      const infoAttr = infoString ? ` data-info-string="${escapeHtml(infoString)}"` : ''
      // No trailing newline appended — it would become a dangling empty line in
      // the editor (off-by-one vs the read view, which uses token.text as-is).
      return `<pre${wrapAttr}${infoAttr}><code${langClass}>${escapeHtml(token.text)}</code></pre>`
    },
  },
})

export function markdownToHtml(md) {
  if (!md) return ''
  // breaks: true preserves single newlines as <br> so user-typed line breaks
  // survive the WYSIWYG round-trip (tiptap → HTML → markdown → HTML).
  return mdParser.parse(md)
}

// tableHtmlBlock keeps a table's HTML one markdown HTML block. Markdown ends an
// HTML block at the first blank line, so a code block in a cell with an empty
// line ("a\n\nb") split the stored table: on reload the code was cut at the
// empty line, and the export printed the table as HTML source. A newline that
// would start a blank line is written as "&#10;" instead: HTML reads it back as
// a newline, so the code is unchanged. Other newlines are kept as they are, so
// tables without blank lines are stored exactly as before. There is no "\r" to
// handle: turndown parses the HTML, which turns every "\r" into "\n".
function tableHtmlBlock(html) {
  return html.replace(/\n(?=[ \t]*\n)/g, '&#10;')
}

function createTurndown() {
  const td = new TurndownService({
    headingStyle: 'atx',
    codeBlockStyle: 'fenced',
    emDelimiter: '*',
    bulletListMarker: '-',
  })
  td.use(gfm)

  // Turndown leaves "<" as it is, so typed text such as "<company name>" was
  // stored as an HTML tag and lost. Escape "<" where it could start one, and at
  // the end of a text node: the word may follow in another one, as colour and
  // highlight are dropped on save. "<https://...>" stays a markdown link:
  // escaped, the bare-link rule would pull the ">" into the address. For the
  // same reason it is "&lt;" after a bare address: the rule would take the
  // backslash and leave the tag.
  const escapeMarkdown = td.escape
  td.escape = text => escapeMarkdown.call(td, text).replace(
    /<(?!(?:https?|ftp):\/\/[^\s<>]*>)(?=[a-z\/!?]|$)/gi,
    (lt, at, all) => /(?::\/\/|www\.)\S*$/i.test(all.slice(0, at)) ? '&lt;' : '\\<',
  )

  // Always keep tables as HTML in markdown — preserves formatting, colors, and structure.
  // Pipe tables lose cell formatting, colors, and complex content.
  td.addRule('alwaysHtmlTable', {
    filter: 'table',
    replacement: function (content, node) {
      return '\n\n' + tableHtmlBlock(node.outerHTML) + '\n\n'
    },
  })

  // Fenced code blocks retain their complete original info string. If the user
  // changes language or wrapping in the editor, only those tokens are updated;
  // all other Mermaid options remain intact and in their original order.
  td.addRule('fencedCodeWithWrap', {
    filter: function (node) {
      return node.nodeName === 'PRE' && node.firstChild && node.firstChild.nodeName === 'CODE'
    },
    replacement: function (content, node) {
      const code = node.firstChild
      const m = (code.getAttribute('class') || '').match(/language-(\S+)/)
      const lang = m ? m[1] : ''
      const wrapped = node.getAttribute('data-wrapped') === 'true'
      const originalInfo = (node.getAttribute('data-info-string') || '').trim()
      const originalTokens = originalInfo.split(/\s+/).filter(Boolean)
      const originalLang = originalTokens[0] || ''
      const originallyWrapped = originalTokens.includes('wrap')
      let info = originalInfo

      if (!info || lang !== originalLang || wrapped !== originallyWrapped) {
        const extraTokens = originalTokens.slice(1).filter(token => token !== 'wrap')
        const updatedTokens = [lang, ...extraTokens].filter(Boolean)
        if (wrapped) updatedTokens.push('wrap')
        info = updatedTokens.join(' ')
      }

      // Mermaid source is preserved exactly, including meaningful trailing
      // blank lines. Ordinary code keeps the existing whitespace normalization.
      const rawText = code.textContent || ''
      const text = lang.toLowerCase() === 'mermaid' ? rawText : rawText.replace(/\s+$/, '')
      return '\n\n```' + info + '\n' + text + '\n```\n\n'
    },
  })

  return td
}

export function htmlToMarkdown(html) {
  if (!html) return ''
  const td = createTurndown()
  return td.turndown(html)
}

// Canonical markdown for comparing two documents. The editor wraps every list
// item's text in <p> (a "loose" list), so markdown it re-serialises parses to
// different HTML than the same text written elsewhere. Unwrapping a lone <p>
// inside <li> makes tight and loose lists compare equal; list items that also
// hold a nested block keep their wrapper, which can only err toward "changed".
function canonicalMarkdown(md) {
  const html = markdownToHtml(md || '')
    .replace(/<li>\s*<p>((?:(?!<\/?p>)[\s\S])*)<\/p>\s*<\/li>/g, '<li>$1</li>')
  return htmlToMarkdown(html)
}

// True when two markdown strings are the same document as the editor sees it.
// MarkdownField emits turndown output, which differs textually from markdown
// written elsewhere (API, CLI, agents) even when nothing was edited, so a plain
// string compare reports a change on an untouched field (#197).
export function sameMarkdown(a, b) {
  if ((a || '') === (b || '')) return true
  return canonicalMarkdown(a) === canonicalMarkdown(b)
}
