// Shared LCS diff primitives for the review diff views (TrackChanges + the
// HTML-table cell differ). Pure functions — no DOM, no Vue — so they can be
// reused and reasoned about in isolation.

// Split into word + whitespace tokens so word boundaries are preserved.
export function tokenize(text) {
  return text.match(/\S+|\s+/g) || []
}

export function escapeHtml(t) {
  return t.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
}

// The same for markdown that is still to be parsed. A "\<" is left as it is:
// markdown shows it as "<", while "\&lt;" would read as an escaped "&" and "lt;".
// "\\" is matched so that its second backslash does not count as an escape.
export function escapeHtmlInMarkdown(t) {
  return t.replace(/\\[\\&<>]|[&<>]/g, m => m.length > 1 ? m : escapeHtml(m))
}

// What only works alone on its line, or first on it, and so has to stay clear of
// the tags: a rule or heading underline, a heading, list or task marker, a code
// fence, and indented code after a blank line.
const RULE = '[ ]{0,3}(?:={2,}|-{2,}|(?:-[ \\t]*){3,}|(?:\\*[ \\t]*){3,}|(?:_[ \\t]*){3,})[ \\t]*'
const LEAD = new RegExp(`^\\s*\\n(?:${RULE}\\n(?:\\s*\\n)?)*`)
const MARKERS = /^(?:[ \t]*(?:#{1,6}|[-*+]|\d{1,9}[.)])[ \t]+)+(?:(?<=(?:[-*+]|[.)])[ \t]+)\[[ xX]\][ \t]+(?=\S))?/
const RULE_LINE = new RegExp(`^${RULE}$`)
const FENCE_FIRST = /^[ \t]*(?:(?:[-*+]|\d{1,9}[.)])[ \t]+)*(?:`{3,}[^`\n]*|~{3,}[^\n]*)(?:\n|$)/
const CODE_LAST = /\n[ \t]*(?:`{3,}|~{3,}|\n(?:(?: {4}|\t)[^\n]*\n)*(?: {4}|\t)[^\n]*)$/
const FENCE_LAST = /\n[ \t]*(?:`{3,}|~{3,})$/
const FENCED = /(?:^|\n)[ \t]*(`{3,}|~{3,})[^\n]*\n(?:[^]*\n)?[ \t]*\1$/

// Whether the text ends in a code block that also starts in it.
const endsFenced = text => FENCE_LAST.test(text) && FENCED.test(text)

// The length of a text without the rules and blank space at its end.
function endOfWords(text) {
  let end = text.trimEnd().length
  for (;;) {
    const line = text.lastIndexOf('\n', end - 1)
    if (end === 0 || line < 0 || !RULE_LINE.test(text.slice(line + 1, end))) return end
    end = text.slice(0, line).trimEnd().length
  }
}

// Wraps a changed run of markdown in <del> or <ins>. Line breaks at its ends stay
// outside: a tag alone on its line starts a raw HTML block, where markdown reads
// neither escapes nor formatting. So do rules and markers there, which a tag on
// the same line would turn into text. A run without words gets no tag.
export function markRunInMarkdown(text, tag, className) {
  const mark = inside => inside && `<${tag} class="${className}">${escapeHtmlInMarkdown(inside)}</${tag}>`
  let lead = LEAD.exec(text)?.[0] ?? ''
  let words = text.slice(lead.length)
  if (lead && (FENCE_FIRST.test(words) || (/\n[ \t]*\n/.test(lead) && /^(?: {4}|\t)/.test(words)))) {
    // Nothing may stand before a fence, so the tag goes on the line above.
    words = text
    lead = ''
  } else if (lead) {
    const markers = MARKERS.exec(words)?.[0] ?? ''
    lead += markers
    words = words.slice(markers.length)
  }
  const end = endOfWords(words)
  let trail = words.slice(end)
  words = words.slice(0, end)
  // A code block that replaces the words before it starts on a line of its own.
  if (/^(?:`{3}|~{3})/.test(words) && endsFenced(words)) words = '\n\n' + words
  // Nor may anything follow a closing fence, and in indented code a tag is text,
  // so the closing tag goes on the next line.
  const space = /^\s*/.exec(trail)[0]
  if (space.includes('\n') ? CODE_LAST.test(words) : endsFenced(words)) {
    return lead + mark(words + (space.includes('\n') ? space : '\n')) + trail.slice(space.length)
  }
  // A last backslash would escape the closing tag. Before a line break it is a
  // break itself, elsewhere it is plain text.
  if (/\\*$/.exec(words)[0].length % 2 === 1) {
    if (trail.startsWith('\n')) {
      words = words.slice(0, -1)
      trail = '\\' + trail
    } else {
      words += '\\'
    }
  }
  return trail.includes('\n') ? lead + mark(words) + trail : lead + mark(words + trail)
}

// Word-level diff of two markdown strings → markdown with <del>/<ins> around the
// changed runs. A tag that still ends up alone on its line gets a blank line
// after it, so that the raw HTML block it starts holds nothing else.
export function wordDiffMarkdown(oldText, newText) {
  return diffTokens(tokenize(oldText), tokenize(newText))
    .map(op => op.type === 'equal' ? op.text
      : op.type === 'remove' ? markRunInMarkdown(op.text, 'del', 'tc-word-del')
        : markRunInMarkdown(op.text, 'ins', 'tc-word-ins'))
    .join('')
    .replace(/^[ \t]*(?:<\/(?:del|ins)>|<(?:del|ins) class="tc-word-(?:del|ins)">)+[ \t]*\n(?![ \t]*\n)/gm, '$&\n')
}

// Token-level LCS → merged runs of equal/add/remove (each run's text concatenated).
// The DP table is Uint16Array, so an LCS dimension ≥ 65536 would wrap silently
// and corrupt the backtrack. Far beyond any real review (~500 KB in one cell),
// but make the failure mode explicit: fall back to a whole remove+add.
const DP_MAX = 65535

export function diffTokens(oldToks, newToks) {
  const m = oldToks.length, n = newToks.length
  if (m > DP_MAX || n > DP_MAX) {
    return [
      ...(m ? [{ type: 'remove', text: oldToks.join('') }] : []),
      ...(n ? [{ type: 'add', text: newToks.join('') }] : []),
    ]
  }
  const dp = Array.from({ length: m + 1 }, () => new Uint16Array(n + 1))
  for (let i = 1; i <= m; i++) for (let j = 1; j <= n; j++) dp[i][j] = oldToks[i - 1] === newToks[j - 1] ? dp[i - 1][j - 1] + 1 : Math.max(dp[i - 1][j], dp[i][j - 1])
  const raw = []; let i = m, j = n
  while (i > 0 || j > 0) { if (i > 0 && j > 0 && oldToks[i - 1] === newToks[j - 1]) { raw.push({ type: 'equal', text: oldToks[i - 1] }); i--; j-- } else if (j > 0 && (i === 0 || dp[i][j - 1] >= dp[i - 1][j])) { raw.push({ type: 'add', text: newToks[j - 1] }); j-- } else { raw.push({ type: 'remove', text: oldToks[i - 1] }); i-- } }
  raw.reverse()
  const merged = []; for (const op of raw) { if (merged.length > 0 && merged[merged.length - 1].type === op.type) merged[merged.length - 1].text += op.text; else merged.push({ ...op }) }
  return merged
}

// Line-level LCS → merged runs of equal/add/remove (runs joined by newline).
export function diffLines(oldArr, newArr) {
  const m = oldArr.length, n = newArr.length
  if (m > DP_MAX || n > DP_MAX) {
    return [
      ...(m ? [{ type: 'remove', text: oldArr.join('\n') }] : []),
      ...(n ? [{ type: 'add', text: newArr.join('\n') }] : []),
    ]
  }
  const dp = Array.from({ length: m + 1 }, () => new Uint16Array(n + 1))
  for (let i = 1; i <= m; i++) for (let j = 1; j <= n; j++) dp[i][j] = oldArr[i - 1] === newArr[j - 1] ? dp[i - 1][j - 1] + 1 : Math.max(dp[i - 1][j], dp[i][j - 1])
  const raw = []; let i = m, j = n
  while (i > 0 || j > 0) { if (i > 0 && j > 0 && oldArr[i - 1] === newArr[j - 1]) { raw.push({ type: 'equal', text: oldArr[i - 1] }); i--; j-- } else if (j > 0 && (i === 0 || dp[i][j - 1] >= dp[i - 1][j])) { raw.push({ type: 'add', text: newArr[j - 1] }); j-- } else { raw.push({ type: 'remove', text: oldArr[i - 1] }); i-- } }
  raw.reverse()
  const merged = []; for (const op of raw) { if (merged.length > 0 && merged[merged.length - 1].type === op.type) merged[merged.length - 1].text += '\n' + op.text; else merged.push({ ...op }) }
  return merged
}

// Word-level diff of two PLAIN-TEXT strings → escaped HTML with <del>/<ins>
// spans. Use for content that is not markdown (e.g. a table cell's text).
export function wordDiffPlain(oldText, newText) {
  return diffTokens(tokenize(oldText), tokenize(newText))
    .map(op => op.type === 'equal' ? escapeHtml(op.text)
      : op.type === 'remove' ? `<del class="tc-word-del">${escapeHtml(op.text)}</del>`
        : `<ins class="tc-word-ins">${escapeHtml(op.text)}</ins>`)
    .join('')
}
