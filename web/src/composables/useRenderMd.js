import { Marked } from 'marked'
import DOMPurify from 'dompurify'
import hljs from 'highlight.js/lib/common'
import { escapeHtml } from '../utils/html.js'
import { unknownTagsAsText } from '../utils/unknownTags.js'
import { t } from '../i18n.js'

/**
 * Canonical markdown renderer for entity descriptions, treatment plans,
 * notes, documents, reviews and other free-text rendered via `v-html`.
 *
 * All read-only ("display") rendering across the app goes through the single
 * `display` Marked instance below, so syntax highlighting, copy buttons and
 * options stay consistent everywhere. The instance is deliberately separate
 * from the editor conversion (useMarkdownConvert) — the copy-button code
 * renderer must never leak into the tiptap round-trip.
 *
 * No URL rewriting happens here. A global click delegate in App.vue
 * intercepts internal absolute-path links anywhere in the app and routes
 * them through Vue Router with the current org prefix, so markdown can keep
 * absolute paths like `/documents/foo`. The same delegate wires the
 * copy-to-clipboard buttons on code blocks (see below).
 */

const display = new Marked({ breaks: true })
let shownAsText = false
display.use(unknownTagsAsText({ onShown: () => { shownAsText = true }, dropComments: true }))

// Custom code-block renderer. Mermaid fences become inert escaped placeholders
// for the post-sanitization directive; every other fence follows the existing
// highlighted, numbered, copyable code-block path. Copying reads the <code>
// textContent, so the clipboard gets clean source — never highlight markup.
const codeBlocks = {
  renderer: {
    code(token) {
      const info = (token.lang || '').trim().split(/\s+/).filter(Boolean)
      const lang = info[0] || ''

      if (lang.toLowerCase() === 'mermaid') {
        return (
          '<div class="mermaid-diagram" data-mermaid-pending="true">' +
          escapeHtml(token.text || '') +
          '</div>'
        )
      }

      // Trim trailing blank lines/whitespace so they don't render as empty
      // numbered lines at the end of the block (the editor keeps them as typed;
      // the read view shouldn't show dangling whitespace).
      const text = (token.text || '').replace(/\s+$/, '')
      const wrapped = info.includes('wrap')
      const known = lang && hljs.getLanguage(lang)
      const body = known
        ? hljs.highlight(text, { language: lang, ignoreIllegals: true }).value
        : escapeHtml(text)
      const langClass = known ? ` language-${lang}` : ''
      const blockClass = wrapped ? 'code-block wrapped' : 'code-block'
      const langBadge = known ? `<span class="code-lang">${escapeHtml(lang)}</span>` : ''
      // Line-number gutter: a separate, unselectable column so copying the
      // <code> still yields clean source (the numbers are never in the payload).
      // Lines don't wrap (pre + overflow-x), so a fixed-line-height gutter of
      // 1..N aligns perfectly with the code lines.
      const lineCount = text.replace(/\n$/, '').split('\n').length
      let nums = ''
      for (let i = 1; i <= lineCount; i++) nums += (i > 1 ? '\n' : '') + i
      const gutter = `<span class="code-gutter" aria-hidden="true">${nums}</span>`
      return (
        `<div class="${blockClass}">` +
        langBadge +
        // `t` comes from the global scope: this is a plain module with no
        // component instance. The label is read at render time rather than
        // captured once, so markdown re-rendered after a locale change picks
        // up the new text. Already-rendered HTML keeps the old label until it
        // re-renders; nothing caches it, so that window is a single tick.
        `<button class="copy-code-btn" type="button" aria-label="${escapeHtml(t('components.code_block.copy_aria'))}">${escapeHtml(t('components.code_block.copy'))}</button>` +
        `<pre>${gutter}<code class="hljs${langClass}">${body}</code></pre>` +
        '</div>'
      )
    },
  },
}
display.use(codeBlocks)

// The display parser as it was before unknown tags were shown as text and
// comments dropped. Stored inline comments are anchored to its HTML.
const previous = new Marked({ breaks: true })
previous.use(codeBlocks)

/**
 * Parse markdown to display HTML WITHOUT sanitizing. For callers that apply
 * their own DOMPurify config (e.g. track-changes del/ins, diff blocks, or the
 * document grid splitter). Most callers should use `renderMarkdown` instead.
 */
export function parseMd(text) {
  if (!text) return ''
  return display.parse(text)
}

/**
 * For comment anchors: the display HTML and, only when the unknown-tag rule
 * changed it, the HTML as it was before. Unsanitized; `previous` is for hashing only.
 */
export function parseMdForAnchors(text) {
  shownAsText = false
  const html = parseMd(text)
  return { html, previous: shownAsText ? previous.parse(text) : undefined }
}

export function renderMarkdown(text) {
  if (!text) return ''
  return DOMPurify.sanitize(parseMd(text))
}

export default renderMarkdown
