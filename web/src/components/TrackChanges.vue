<template>
  <div>
    <!-- Stats bar -->
    <div v-if="hasChanges" class="flex items-center justify-between px-8 pt-4 pb-2">
      <div class="flex items-center gap-3 text-xs text-slate-500">
        <span class="text-emerald-400">{{ $t('components.track_changes.added', { count: stats.added }) }}</span>
        <span class="text-red-400">{{ $t('components.track_changes.removed', { count: stats.removed }) }}</span>
        <span v-if="activeCommentCount > 0" class="text-blue-400">{{ $t('common.count.comments', activeCommentCount) }}</span>
      </div>
      <button @click="showRaw = !showRaw"
        class="text-[10px] text-slate-600 hover:text-slate-400 transition-colors">
        {{ showRaw ? $t('components.track_changes.normal') : $t('components.track_changes.advanced') }}
      </button>
    </div>
    <!-- Advanced: code diff -->
    <div v-if="showRaw" class="px-4 pb-4">
      <DiffView :diff="rawDiff" />
    </div>
    <!-- Normal: rendered unified diff with paragraph-anchored comments -->
    <div v-else class="py-4">
      <template v-for="(para, pi) in unifiedParagraphs" :key="pi">
        <!-- Paragraph content -->
        <div class="group/para relative">
          <div v-for="(block, bi) in para.blocks" :key="bi" class="flex">
            <!-- Blame gutter -->
            <div class="w-32 flex-shrink-0 pr-3 text-right">
              <div v-if="block.blame && (bi === 0 || para.blocks[bi-1]?.blameKey !== block.blameKey)"
                class="text-[10px] leading-snug pt-1 cursor-default group/blame relative">
                <div class="text-slate-500 truncate">{{ nameFor(block.blame.author) }}</div>
                <div class="text-slate-700 font-mono">{{ relTime(block.blame.date) }}</div>
                <div class="absolute right-0 top-full mt-1 z-30 hidden group-hover/blame:block bg-slate-800 border border-slate-700 rounded-lg px-3 py-2 shadow-xl whitespace-nowrap text-left">
                  <div class="text-slate-300 text-[11px] font-medium">{{ labelFor(block.blame.author) }}</div>
                  <div class="text-slate-500 text-[10px] mt-0.5">{{ fullDate(block.blame.date) }}</div>
                  <div class="text-slate-600 text-[10px] font-mono mt-0.5">{{ block.blame.hash }}</div>
                </div>
              </div>
            </div>
            <!-- Content -->
            <div class="flex-1 min-w-0 pr-14"
              :class="{
                'tc-del': block.type === 'remove',
                'tc-ins': block.type === 'add',
                'tc-change': block.type === 'change' && !block.isTable,
              }">
              <div v-mermaid class="doc-prose" v-html="wrapTables(block.html)"></div>
            </div>
          </div>
          <!-- Comment badge / add button -->
          <template v-if="para.paragraphIndex >= 0">
            <div v-if="activeCommentsForParagraph(para.paragraphIndex).length > 0"
              @click="expandedParagraph = expandedParagraph === para.paragraphIndex ? null : para.paragraphIndex"
              class="absolute right-4 top-1 w-6 h-6 rounded-full bg-blue-600 text-white text-xs font-bold flex items-center justify-center cursor-pointer hover:bg-blue-500 transition-colors shadow-lg shadow-blue-900/30 z-10"
              :title="$t('common.count.comments', activeCommentsForParagraph(para.paragraphIndex).length)">
              {{ activeCommentsForParagraph(para.paragraphIndex).length }}
            </div>
            <div v-else-if="outdatedCommentsForParagraph(para.paragraphIndex).length > 0"
              @click="expandedParagraph = expandedParagraph === para.paragraphIndex ? null : para.paragraphIndex"
              class="absolute right-4 top-1 w-6 h-6 rounded-full bg-slate-700 text-slate-500 text-xs font-bold flex items-center justify-center cursor-pointer hover:bg-slate-600 transition-colors z-10"
              :title="$t('common.count.outdated_comments', outdatedCommentsForParagraph(para.paragraphIndex).length)">
              {{ outdatedCommentsForParagraph(para.paragraphIndex).length }}
            </div>
            <button v-else-if="!readonly"
              @click.stop="expandedParagraph = para.paragraphIndex"
              class="absolute right-4 top-1 w-6 h-6 rounded-full bg-slate-700 text-slate-400 text-xs flex items-center justify-center cursor-pointer opacity-0 group-hover/para:opacity-100 transition-all duration-200 hover:bg-blue-600 hover:text-white hover:shadow-lg z-10"
              :title="$t('common.action.add_comment')">+</button>
          </template>
        </div>

        <!-- Comment thread -->
        <div v-if="expandedParagraph === para.paragraphIndex && para.paragraphIndex >= 0" class="flex mb-2">
          <div class="w-32 flex-shrink-0"></div>
          <div class="flex-1 min-w-0 pr-8 border-l-2 border-blue-600/60 pl-4 ml-2">
            <!-- Outdated comments -->
            <div v-if="outdatedCommentsForParagraph(para.paragraphIndex).length > 0" class="mb-3">
              <button @click="showOutdated[para.paragraphIndex] = !showOutdated[para.paragraphIndex]"
                class="flex items-center gap-1.5 text-[10px] text-slate-600 hover:text-slate-400 transition-colors">
                <svg class="w-3 h-3 transition-transform" :class="showOutdated[para.paragraphIndex] ? 'rotate-90' : ''" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2">
                  <path stroke-linecap="round" stroke-linejoin="round" d="M9 5l7 7-7 7" />
                </svg>
                <span class="px-1.5 py-0.5 rounded bg-slate-800 text-slate-500 font-medium">{{ $t('common.state.outdated') }}</span>
                {{ $t('common.count.comments', outdatedCommentsForParagraph(para.paragraphIndex).length) }}
              </button>
              <div v-if="showOutdated[para.paragraphIndex]" class="mt-2 opacity-50">
                <div v-for="c in outdatedCommentsForParagraph(para.paragraphIndex)" :key="c.id" class="mb-2">
                  <div class="flex items-center gap-2 text-[11px]">
                    <span class="font-medium text-slate-500" :title="c.author">{{ nameFor(c.author) }}</span>
                    <span class="text-slate-700 text-[10px]">{{ formatTime(c.created_at) }}</span>
                    <span class="text-[9px] px-1 py-0.5 rounded bg-slate-800 text-slate-600">{{ $t('common.state.outdated_inline') }}</span>
                  </div>
                  <div class="text-sm text-slate-600 mt-0.5 line-through decoration-slate-700">{{ c.body }}</div>
                </div>
              </div>
            </div>
            <!-- Active comments -->
            <div v-for="c in activeCommentsForParagraph(para.paragraphIndex)" :key="c.id" class="mb-2">
              <div class="flex items-center gap-2 text-[11px]">
                <span class="font-medium text-slate-300" :title="c.author">{{ nameFor(c.author) }}</span>
                <span class="text-slate-600 text-[10px]">{{ formatTime(c.created_at) }}</span>
              </div>
              <div class="text-sm text-slate-400 mt-0.5">{{ c.body }}</div>
            </div>
            <!-- Comment input -->
            <div v-if="!readonly" class="mt-2">
              <textarea v-model="commentBody" rows="2" :placeholder="$t('components.track_changes.comment_placeholder')"
                class="w-full bg-slate-800 border border-slate-700 rounded-lg px-3 py-2 text-sm text-slate-200 placeholder-slate-600 focus:outline-none focus:ring-1 focus:ring-blue-500 resize-none"
                @keydown.meta.enter.prevent="submitComment(para.paragraphIndex)"
                @keydown.ctrl.enter.prevent="submitComment(para.paragraphIndex)"></textarea>
              <div class="flex gap-2 mt-1.5">
                <button @click="submitComment(para.paragraphIndex)" :disabled="!commentBody.trim()"
                  class="px-3 py-1.5 bg-blue-600 hover:bg-blue-500 disabled:opacity-50 text-white text-xs font-medium rounded-lg transition-colors">{{ $t('common.action.comment') }}</button>
                <button @click="expandedParagraph = null; commentBody = ''" class="px-3 py-1.5 text-xs text-slate-500 hover:text-slate-300">{{ $t('common.action.cancel') }}</button>
              </div>
            </div>
          </div>
        </div>
      </template>
    </div>
  </div>
</template>

<script setup>
import { ref, computed, watch, reactive } from 'vue'
import DOMPurify from 'dompurify'
import { parseMd } from '../composables/useRenderMd'
import { tokenize, diffTokens, diffLines, escapeHtmlInMarkdown } from '../composables/useWordDiff'
import { diffTables, regroupPipeTables } from '../composables/useTableDiff'
import { wrapTables } from '../utils/wideTables.js'
import DiffView from './DiffView.vue'
import api from '../api'
import { formatDate, formatRecent } from '../composables/useFormat.js'
import { useMembers } from '../composables/useMembers.js'

const emit = defineEmits(['comment'])
const { nameFor, labelFor } = useMembers()

const props = defineProps({
  oldBody: { type: String, default: '' },
  newBody: { type: String, default: '' },
  author: { type: String, default: '' },
  date: { type: String, default: '' },
  documentId: { type: String, default: '' },
  blameRef: { type: String, default: '' },
  comments: { type: Array, default: () => [] },
  readonly: { type: Boolean, default: false },
})

const showRaw = ref(false)
const blameData = ref([])
const expandedParagraph = ref(null)
const commentBody = ref('')
const showOutdated = reactive({})

watch(() => expandedParagraph.value, () => { commentBody.value = '' })

function activeCommentsForParagraph(idx) {
  return props.comments.filter(c => c.paragraph_index === idx && !c.is_outdated)
}
function outdatedCommentsForParagraph(idx) {
  return props.comments.filter(c => c.paragraph_index === idx && c.is_outdated)
}
const activeCommentCount = computed(() => props.comments.filter(c => !c.is_outdated).length)

function formatTime(ts) {
  return formatRecent(ts, { within: 24 * 60 * 60 * 1000, style: 'dayMonth' })
}

function submitComment(paragraphIndex) {
  if (!commentBody.value.trim()) return
  const paragraphs = splitParagraphs(props.newBody || '')
  const quote = paragraphs[paragraphIndex] || ''
  emit('comment', { index: paragraphIndex, quote, body: commentBody.value.trim() })
  commentBody.value = ''
  expandedParagraph.value = null
}

function splitParagraphs(text) {
  if (!text) return []
  return text.split(/\n{2,}/).filter(p => p.trim())
}

// Build unified paragraphs: each paragraph from newBody mapped to its diff blocks.
// Strategy: split newBody into paragraphs, then for each finalBlock, figure out which
// paragraph it belongs to based on cumulative line counting in the new body.
const unifiedParagraphs = computed(() => {
  const newParas = splitParagraphs(props.newBody || '')
  const blocks = finalBlocks.value
  if (blocks.length === 0 && newParas.length === 0) return []

  // Compute line ranges for each paragraph in new body
  const paraRanges = [] // { start, end } line indices in new body
  let lineStart = 0
  const newLines = (props.newBody || '').split('\n')
  for (let pi = 0; pi < newParas.length; pi++) {
    const paraLines = newParas[pi].split('\n')
    // Find where this paragraph starts in the full newLines array
    // Skip blank lines between paragraphs
    while (lineStart < newLines.length && newLines[lineStart].trim() === '') lineStart++
    const start = lineStart
    lineStart += paraLines.length
    paraRanges.push({ start, end: lineStart })
    // Skip blank lines after paragraph
    while (lineStart < newLines.length && newLines[lineStart].trim() === '') lineStart++
  }

  // Now assign each block to a paragraph based on which new-body lines it covers
  const result = newParas.map((_, pi) => ({ paragraphIndex: pi, blocks: [] }))
  let removedBlocks = [] // removed blocks before any paragraph
  let newLineIdx = 0

  for (const block of blocks) {
    if (block.type === 'remove') {
      // Removed blocks: attach to the current paragraph context
      const paraIdx = findParagraph(newLineIdx, paraRanges)
      if (paraIdx >= 0 && result[paraIdx]) {
        result[paraIdx].blocks.push(block)
      } else {
        removedBlocks.push(block)
      }
      continue
    }

    const blockLines = block.text.split('\n').length
    const paraIdx = findParagraph(newLineIdx, paraRanges)

    if (paraIdx >= 0 && result[paraIdx]) {
      result[paraIdx].blocks.push(block)
    }

    newLineIdx += blockLines
  }

  // Prepend any orphaned removed blocks to the first paragraph
  if (removedBlocks.length > 0 && result.length > 0) {
    result[0].blocks = [...removedBlocks, ...result[0].blocks]
  }

  // Filter out empty paragraphs
  return result.filter(p => p.blocks.length > 0)
})

function findParagraph(lineIdx, ranges) {
  for (let i = 0; i < ranges.length; i++) {
    if (lineIdx < ranges[i].end) return i
  }
  return ranges.length - 1 // default to last paragraph
}

watch([() => props.documentId, () => props.blameRef], async ([id]) => {
  if (!id) { blameData.value = []; return }
  try {
    const refParam = props.blameRef ? `?ref=${encodeURIComponent(props.blameRef)}` : ''
    const res = await api.fetchJSON(`/api/v1/documents/${encodeURIComponent(id)}/blame${refParam}`)
    blameData.value = res?.lines || []
  } catch {
    blameData.value = []
  }
}, { immediate: true })

function relTime(dateStr) {
  if (!dateStr) return ''
  return formatRecent(dateStr, { within: 30 * 24 * 60 * 60 * 1000, style: 'dayMonth' })
}

const fullDate = (dateStr) => formatDate(dateStr, 'datetime')

// Line-level diff ops. `segments` (and so the raw/advanced diff) stays on these.
const lineOps = computed(() => {
  const oldText = (props.oldBody || '').trim()
  const newText = (props.newBody || '').trim()
  if (!oldText && !newText) return []
  if (!oldText) return [{ type: 'add', text: newText }]
  if (oldText === newText) return [{ type: 'equal', text: newText }]
  return diffLines(oldText.split('\n'), newText.split('\n'))
})

// Pairs an adjacent remove+add into one word-diffed (or table-diffed) change.
function pairOps(raw) {
  const paired = []
  let i = 0
  while (i < raw.length) {
    if (raw[i].type === 'remove' && !raw[i].whole && i + 1 < raw.length && raw[i + 1].type === 'add' && !raw[i + 1].whole) {
      const oldT = raw[i].text, newT = raw[i + 1].text
      // Tables: diff cell-by-cell (handles md→HTML conversion + colors) instead
      // of word-diffing the HTML/tag soup. Falls back to prose word-diff.
      const tableHtml = diffTables(oldT, newT)
      if (tableHtml) {
        // Count changed cells so the stats header reflects cells, not the raw
        // line delta (a 2-cell edit must not read "+1 -5" from md→HTML).
        const tmp = document.createElement('div')
        tmp.innerHTML = tableHtml
        const cellCount = tmp.querySelectorAll('td.tc-cell-change, .tc-row-add > td, .tc-row-del > td').length
        paired.push({ type: 'change', oldText: oldT, newText: newT, html: tableHtml, isTable: true, cellCount })
      } else {
        paired.push({ type: 'change', oldText: oldT, newText: newT, html: wordDiffHtml(oldT, newT), isTable: false })
      }
      i += 2
    } else {
      paired.push(raw[i])
      i++
    }
  }
  return paired
}

const segments = computed(() => pairOps(lineOps.value))

// What the rendered view and the stats use: the same ops with every markdown
// pipe table regrouped into one unit (a table spans many lines, so the line diff
// alone tears it apart).
const blockSegments = computed(() => pairOps(regroupPipeTables(lineOps.value)))

const stats = computed(() => {
  let added = 0, removed = 0
  for (const s of blockSegments.value) {
    if (s.type === 'add') added += s.text.split('\n').length
    else if (s.type === 'remove') removed += s.text.split('\n').length
    else if (s.type === 'change') {
      // A table change is measured in changed cells, not the raw line delta —
      // otherwise a md→HTML table reads "+1 added -5 removed" for a 2-cell edit.
      if (s.isTable) { added += s.cellCount || 0 }
      else { removed += s.oldText.split('\n').length; added += s.newText.split('\n').length }
    }
  }
  return { added, removed }
})

const hasChanges = computed(() => stats.value.added > 0 || stats.value.removed > 0)

const finalBlocks = computed(() => {
  const blame = blameData.value
  const blocks = []
  let newLineIdx = 0

  for (const seg of blockSegments.value) {
    if (seg.type === 'remove') {
      blocks.push({ type: 'remove', text: seg.text, html: renderMd(seg.text), blame: null, blameKey: 'removed' })
      continue
    }
    if (seg.type === 'change') {
      const lineBlame = newLineIdx < blame.length ? blame[newLineIdx] : null
      newLineIdx += seg.newText.split('\n').length
      blocks.push({ type: 'change', text: seg.newText, html: seg.html, isTable: seg.isTable, blame: lineBlame, blameKey: lineBlame ? lineBlame.hash : 'change' })
      continue
    }
    if (seg.whole) {
      // A pipe table stays one block; its gutter takes the blame of its first line.
      const lineBlame = newLineIdx < blame.length ? blame[newLineIdx] : null
      newLineIdx += seg.text.split('\n').length
      blocks.push({ type: seg.type, text: seg.text, html: renderMd(seg.text), blame: lineBlame, blameKey: lineBlame ? lineBlame.hash : 'unknown' })
      continue
    }
    // equal or add — split by blame boundaries
    let currentAuthorHash = null, currentLines = [], currentBlame = null
    for (const line of seg.text.split('\n')) {
      const lineBlame = newLineIdx < blame.length ? blame[newLineIdx] : null
      newLineIdx++
      const authorHash = lineBlame ? lineBlame.hash : 'unknown'
      if (authorHash !== currentAuthorHash && currentLines.length > 0) {
        blocks.push({ type: seg.type, text: currentLines.join('\n'), html: renderMd(currentLines.join('\n')), blame: currentBlame, blameKey: currentAuthorHash })
        currentLines = []
      }
      if (currentLines.length === 0) { currentBlame = lineBlame; currentAuthorHash = authorHash }
      currentLines.push(line)
    }
    if (currentLines.length > 0) {
      blocks.push({ type: seg.type, text: currentLines.join('\n'), html: renderMd(currentLines.join('\n')), blame: currentBlame, blameKey: currentAuthorHash })
    }
  }
  return blocks
})

const rawDiff = computed(() => {
  if (!hasChanges.value) return ''
  const oldLines = (props.oldBody || '').split('\n'), newLines = (props.newBody || '').split('\n')
  const lines = ['--- a/document', '+++ b/document', `@@ -1,${oldLines.length} +1,${newLines.length} @@`]
  for (const s of segments.value) {
    if (s.type === 'change') {
      for (const l of s.oldText.split('\n')) lines.push('-' + l)
      for (const l of s.newText.split('\n')) lines.push('+' + l)
    } else {
      for (const l of s.text.split('\n')) {
        lines.push((s.type === 'equal' ? ' ' : s.type === 'remove' ? '-' : '+') + l)
      }
    }
  }
  return lines.join('\n')
})

function renderMd(text) { return text ? DOMPurify.sanitize(parseMd(text)) : '' }

// Prose word-diff: equal text stays raw so markdown still renders; only the
// del/ins payloads are escaped. (Table cells use the plain-text path instead.)
function wordDiffHtml(oldText, newText) {
  const ops = diffTokens(tokenize(oldText), tokenize(newText))
  const parts = ops.map(op => op.type === 'equal' ? op.text : op.type === 'remove' ? `<del class="tc-word-del">${escapeHtmlInMarkdown(op.text)}</del>` : `<ins class="tc-word-ins">${escapeHtmlInMarkdown(op.text)}</ins>`)
  return DOMPurify.sanitize(parseMd(parts.join('')), { ADD_TAGS: ['del', 'ins'], ADD_ATTR: ['class'] })
}
</script>
