<template>
  <section data-trust="content-section" class="space-y-4">
    <TrustClassificationConfirm :pending="pending" @answer="answer" />

    <div class="flex items-center justify-between gap-3 flex-wrap">
      <h2 class="text-lg font-semibold text-slate-100">{{ $t('trust_manager.content.heading') }}</h2>
      <div class="flex flex-wrap items-center gap-2">
        <button v-for="k in kinds" :key="k" type="button" :data-trust="'add-' + k" :disabled="!!addBlock(k) || busy" :title="addBlock(k)" @click="openAdd(k)"
          class="px-3 py-1.5 text-sm font-medium rounded-lg bg-blue-600 hover:bg-blue-500 text-white transition-colors disabled:opacity-50 disabled:cursor-not-allowed">{{ $t('trust_manager.content.add_' + k) }}</button>
      </div>
    </div>
    <p v-for="k in kinds" :key="'hint-' + k" v-show="addBlock(k)" class="text-xs text-slate-500" :data-trust="'add-hint-' + k">{{ addBlock(k) }}</p>

    <div v-if="actionError" class="text-sm text-red-400" data-trust="action-error">{{ actionError }}</div>
    <div v-if="loadError" class="text-sm text-red-400" data-trust="load-error">
      {{ $t('trust_manager.load_error', { message: loadError }) }}
      <button type="button" @click="load" class="ml-2 text-blue-400 hover:text-blue-300">{{ $t('common.action.retry') }}</button>
    </div>
    <div v-else-if="loading && !rows.length" class="text-sm text-slate-500">{{ $t('trust_manager.picker.loading') }}</div>
    <div v-else-if="!rows.length" class="text-sm text-slate-500 border border-dashed border-slate-700 rounded-xl p-6" data-trust="content-empty">{{ $t('trust_manager.content.empty') }}</div>

    <ul v-if="rows.length" class="divide-y divide-slate-800 border border-slate-800 rounded-xl bg-slate-900/40">
      <li v-for="row in rows" :key="row.id" :data-trust-row="row.content.document_id" :data-trust-kind="row.kind" class="p-4 space-y-2">
        <div class="flex flex-wrap items-center gap-x-4 gap-y-3">
          <span class="text-xs px-2 py-0.5 rounded-full bg-slate-700/60 text-slate-200" data-trust="kind">{{ $t('trust_manager.content.kind_' + row.kind) }}</span>
          <div class="min-w-0 flex-1 basis-56">
            <router-link :to="orgPath('/documents/' + row.content.document_id)" class="text-sm font-medium text-blue-400 hover:text-blue-300 break-words" data-trust="title">{{ row.content.title }}</router-link>
            <div class="text-xs text-slate-500 mt-0.5 font-mono">{{ row.content.document_id }}</div>
          </div>
          <span :class="statusClass(row)" class="text-xs px-2 py-1 rounded-full" data-trust="status">{{ statusText(row) }}</span>
          <select :value="row.access_level" data-trust="level" :disabled="busy || !!pending" :aria-label="$t('trust_manager.documents.access_label', { title: row.content.title })"
            @change="changeLevel(row, $event)" class="text-sm bg-slate-800 border border-slate-700 rounded-lg px-2 py-1.5 text-slate-200">
            <option v-for="lvl in levels" :key="lvl" :value="lvl">{{ levelLabel(lvl) }}</option>
          </select>
          <div v-if="row.kind === 'card'" class="flex items-center gap-1" :class="row.hidden_reason ? 'invisible' : ''">
            <button type="button" data-trust="up" :disabled="cardNeighbour(row, -1) < 0 || busy || !!pending" :aria-label="$t('trust_manager.documents.move_up')" :title="$t('trust_manager.documents.move_up')" @click="move(row, -1)"
              class="p-1.5 rounded-md text-slate-300 hover:bg-slate-800 disabled:opacity-30 disabled:cursor-not-allowed">
              <svg class="w-4 h-4" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2"><path stroke-linecap="round" stroke-linejoin="round" d="M5 15l7-7 7 7" /></svg>
            </button>
            <button type="button" data-trust="down" :disabled="cardNeighbour(row, 1) < 0 || busy || !!pending" :aria-label="$t('trust_manager.documents.move_down')" :title="$t('trust_manager.documents.move_down')" @click="move(row, 1)"
              class="p-1.5 rounded-md text-slate-300 hover:bg-slate-800 disabled:opacity-30 disabled:cursor-not-allowed">
              <svg class="w-4 h-4" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2"><path stroke-linecap="round" stroke-linejoin="round" d="M19 9l-7 7-7-7" /></svg>
            </button>
          </div>
          <button v-if="row.hidden_reason" type="button" data-trust="show-again" :disabled="busy" @click="showAgain(row)"
            class="px-2.5 py-1 text-xs rounded-md bg-blue-600 hover:bg-blue-500 text-white disabled:opacity-50 disabled:cursor-not-allowed">{{ $t('trust_manager.content.show_again') }}</button>
          <button type="button" data-trust="remove" :disabled="busy" @click="ask = row"
            class="text-xs text-slate-400 hover:text-red-400 transition-colors">{{ $t('trust_manager.documents.remove') }}</button>
        </div>
        <p v-if="rowErrors[row.id]" class="text-xs text-red-400" role="alert" data-trust="row-error">{{ rowErrors[row.id] }}</p>
        <p v-if="parseError(row)" class="text-xs text-amber-300 border border-amber-500/30 bg-amber-500/10 rounded-lg px-3 py-2" role="status" data-trust="parse-error">{{ parseError(row) }}</p>
        <ul v-if="row.content.warnings.length" class="text-xs text-amber-300/90 list-disc pl-5 space-y-0.5" data-trust="warnings">
          <li v-for="(w, i) in row.content.warnings" :key="i" data-trust="warning">{{ warningText(w) }}</li>
        </ul>
      </li>
    </ul>

    <!-- Remove confirmation (in-app, never a browser dialog) -->
    <div v-if="ask" class="fixed inset-0 z-50 flex items-center justify-center px-4" data-trust="confirm-dialog">
      <div class="absolute inset-0 bg-black/60" @click="ask = null" />
      <div class="relative bg-slate-900 border border-slate-700 rounded-2xl shadow-2xl w-full max-w-md p-6 space-y-4 text-sm" role="alertdialog">
        <h2 class="text-lg font-bold text-white">{{ $t('trust_manager.content.remove_title') }}</h2>
        <p class="text-slate-400">{{ $t('trust_manager.content.remove_body') }}</p>
        <div class="flex justify-end gap-2">
          <button type="button" @click="ask = null" class="px-3 py-1.5 text-xs text-slate-400 hover:text-slate-200">{{ $t('common.action.cancel') }}</button>
          <button type="button" data-trust="confirm-yes" :disabled="busy" @click="removeItem(ask)"
            class="px-3 py-1.5 text-xs font-medium rounded-lg bg-red-600 hover:bg-red-500 text-white disabled:opacity-50">{{ $t('trust_manager.documents.remove') }}</button>
        </div>
      </div>
    </div>

    <!-- Add dialog -->
    <div v-if="dlg" class="fixed inset-0 z-50 flex items-start justify-center pt-[8vh] px-4" data-trust="add-dialog">
      <div class="absolute inset-0 bg-black/60" @click="dlg = null" />
      <div class="relative bg-slate-900 border border-slate-700 rounded-2xl shadow-2xl w-full max-w-md p-6 space-y-4 text-sm" role="dialog" aria-modal="true">
        <h2 class="text-lg font-bold text-white">{{ $t('trust_manager.content.add_' + dlg.kind) }}</h2>
        <template v-if="dlg.done">
          <p class="text-emerald-300" role="status" data-trust="add-done">{{ $t('trust_manager.content.created') }}</p>
          <div class="flex justify-end gap-2">
            <router-link :to="orgPath('/documents/' + dlg.done)" data-trust="add-open" class="px-3 py-1.5 text-xs font-medium rounded-lg bg-blue-600 hover:bg-blue-500 text-white">{{ $t('trust_manager.settings.nda_open_doc') }}</router-link>
            <button type="button" data-trust="add-close" @click="dlg = null" class="px-3 py-1.5 text-xs text-slate-400 hover:text-slate-200">{{ $t('common.action.close') }}</button>
          </div>
        </template>
        <template v-else>
          <div>
            <label for="trust-content-folder" class="block text-sm font-medium text-slate-200 mb-1">{{ $t('trust_manager.settings.nda_setup_folder') }}</label>
            <select id="trust-content-folder" v-model="dlg.folder" data-trust="add-folder" class="w-full px-3 py-2 text-sm bg-slate-800 border border-slate-700 rounded-lg text-slate-200">
              <option v-for="f in folderPaths" :key="f" :value="f">{{ f }}</option>
            </select>
            <p v-if="!folderPaths.length" class="text-xs text-amber-400 mt-1" data-trust="add-no-folder">{{ $t('trust_manager.settings.nda_setup_no_folder') }}</p>
          </div>
          <div>
            <label for="trust-content-title" class="block text-sm font-medium text-slate-200 mb-1">{{ $t('trust_manager.settings.nda_setup_title') }}</label>
            <input id="trust-content-title" v-model="dlg.title" type="text" maxlength="200" data-trust="add-title"
              class="w-full px-3 py-2 text-sm bg-slate-800 border border-slate-700 rounded-lg text-slate-200" />
          </div>
          <div>
            <label for="trust-content-level" class="block text-sm font-medium text-slate-200 mb-1">{{ $t('trust_manager.picker.level_label') }}</label>
            <select id="trust-content-level" v-model="dlg.level" data-trust="add-level" class="w-full px-3 py-2 text-sm bg-slate-800 border border-slate-700 rounded-lg text-slate-200">
              <option v-for="lvl in levels" :key="lvl" :value="lvl">{{ levelLabel(lvl) }}</option>
            </select>
          </div>
          <p v-if="dlg.error" class="text-red-400 text-xs" role="alert" data-trust="add-error">{{ dlg.error }}</p>
          <div class="flex justify-end gap-2">
            <button type="button" data-trust="add-cancel" @click="dlg = null" class="px-3 py-1.5 text-xs text-slate-400 hover:text-slate-200">{{ $t('common.action.cancel') }}</button>
            <button type="button" data-trust="add-submit" :disabled="dlg.busy || !dlg.folder || !dlg.title.trim()" @click="create"
              class="px-3 py-1.5 text-xs font-medium rounded-lg bg-blue-600 hover:bg-blue-500 text-white disabled:opacity-50 disabled:cursor-not-allowed">{{ $t('trust_manager.content.create') }}</button>
          </div>
        </template>
      </div>
    </div>
  </section>
</template>

<script setup>
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { api } from '../../api'
import { renderApiError } from '../../composables/useApiError.js'
import { useClassificationConfirm } from '../../composables/useClassificationConfirm.js'
import { useCurrentOrg } from '../../composables/useCurrentOrg.js'
import { useOrgDocuments } from '../../composables/useOrgDocuments.js'
import { compareTrustItems } from '../../utils/trustOrder.js'
import { visibleNeighbour } from '../../utils/trustManager.js'
import TrustClassificationConfirm from './TrustClassificationConfirm.js'

// The "Cards, FAQ and updates" section of the trust center manager screen (#523).
// Each row is an ordinary document published as a card, FAQ or updates item;
// rows come from GET /trust-center/items.
const emit = defineEmits(['changed'])
const { t } = useI18n()
const { orgPath } = useCurrentOrg()
const { pending, answer, run } = useClassificationConfirm()
const { folderPaths, load: loadDocs } = useOrgDocuments()

const kinds = ['card', 'faq', 'update']
const levels = ['public', 'gated']
const MAX_CARDS = 50
const levelLabel = (lvl) => t('trust_manager.level.' + lvl)
const defaultTitle = (kind) => (kind === 'card' ? '' : t('trust_manager.content.default_title_' + kind))

const items = ref([])
const loading = ref(false)
const loadError = ref('')
const actionError = ref('')
const busy = ref(false)
const ask = ref(null)
const dlg = ref(null)

const isContent = (r) => kinds.includes(r.kind) && r.content
const rows = computed(() =>
  items.value
    .filter(isContent)
    .sort((a, b) => (kinds.indexOf(a.kind) - kinds.indexOf(b.kind)) || compareTrustItems(a, b, (r) => r.content.title)),
)
const cardRows = computed(() => rows.value.filter((r) => r.kind === 'card'))
const count = (kind) => items.value.filter((r) => r.kind === kind).length

// Why Add is unavailable for a kind, or '' when it is available.
function addBlock(kind) {
  if (kind === 'card') return count('card') >= MAX_CARDS ? t('trust_manager.content.hint_card_limit', { count: MAX_CARDS }) : ''
  return count(kind) > 0 ? t('trust_manager.content.hint_exists_' + kind) : ''
}

function statusText(row) {
  const c = row.content
  if (row.hidden_reason === 'retired' || row.hidden_reason === 'deleted') return t('trust_manager.content.status_hidden_' + row.hidden_reason)
  if (c.status === 'error') return t('trust_manager.content.status_error')
  if (!c.served_version) return t('trust_manager.content.status_draft')
  return t('trust_manager.content.status_showing', { version: c.served_version.version })
}
const statusClass = (row) => {
  const c = row.content
  if (row.hidden_reason) return 'bg-slate-500/20 text-slate-300'
  if (c.status === 'error') return 'bg-red-500/15 text-red-300'
  if (!c.served_version) return 'bg-amber-500/15 text-amber-300'
  return 'bg-emerald-500/15 text-emerald-300'
}

function parseError(row) {
  const pe = row.content.parse_error
  if (!pe) return ''
  const reason = t('trust_manager.content.reason_' + pe.reason)
  const sv = row.content.served_version
  return sv
    ? t('trust_manager.content.parse_error_served', { version: pe.version, reason, served: sv.version })
    : t('trust_manager.content.parse_error_none', { version: pe.version, reason })
}

function warningText(w) {
  const what = w.what ? t('trust_manager.content.what_' + w.what) : ''
  return t('trust_manager.content.warn_' + w.code, { index: w.index || 0, what, count: w.count || 0, max: w.max || 0 })
}

async function load() {
  loading.value = true
  loadError.value = ''
  try {
    items.value = (await api.getTrustItems()) || []
  } catch (e) {
    loadError.value = renderApiError(e) || t('common.state.unknown')
  } finally {
    loading.value = false
  }
}

async function fail(e) {
  actionError.value = renderApiError(e) || t('common.state.unknown')
  if (e?.status === 404) await load()
}

async function changeLevel(row, ev) {
  const level = ev.target.value
  actionError.value = ''
  busy.value = true
  try {
    const out = await run((confirm) => api.setTrustItemLevel(row.id, level, confirm))
    if (out.cancelled) {
      ev.target.value = row.access_level
      return
    }
    items.value = items.value.map((r) => (r.id === row.id ? out.result : r))
    emit('changed')
  } catch (e) {
    ev.target.value = row.access_level
    await fail(e)
  } finally {
    busy.value = false
  }
}

// A hidden item (its document was retired or deleted) is shown again only by the
// manager, once the document is live: a restore never does it by itself. The
// server answers 409 while the document is still retired or deleted.
const rowErrors = ref({})
async function showAgain(row) {
  busy.value = true
  rowErrors.value = { ...rowErrors.value, [row.id]: '' }
  try {
    // The same confirmation as the level select when the document is classified.
    const out = await run((confirm) => api.republishTrustContentItem(row.id, confirm))
    if (!out.cancelled) {
      items.value = items.value.map((r) => (r.id === row.id ? out.result : r))
      emit('changed')
    }
  } catch (e) {
    rowErrors.value = { ...rowErrors.value, [row.id]: renderApiError(e) || t('common.state.unknown') }
    if (e?.status === 404) await load()
  } finally {
    busy.value = false
  }
}

const cardNeighbour = (row, delta) => visibleNeighbour(cardRows.value, cardRows.value.indexOf(row), delta)

async function move(row, delta) {
  const list = cardRows.value
  const i = list.indexOf(row)
  const j = visibleNeighbour(list, i, delta)
  if (j < 0) return
  const ids = list.map((r) => r.id)
  ;[ids[i], ids[j]] = [ids[j], ids[i]]
  actionError.value = ''
  busy.value = true
  try {
    items.value = (await api.reorderTrustItems('card', ids)) || []
  } catch (e) {
    await fail(e)
    if (e?.code === 'trust_order_stale') await load()
  } finally {
    busy.value = false
  }
}

async function removeItem(row) {
  busy.value = true
  actionError.value = ''
  try {
    await api.deleteTrustContentItem(row.id)
    ask.value = null
    await load()
    emit('changed')
  } catch (e) {
    ask.value = null
    await fail(e)
  } finally {
    busy.value = false
  }
}

async function openAdd(kind) {
  if (addBlock(kind)) return
  actionError.value = ''
  dlg.value = { kind, folder: '', title: defaultTitle(kind), level: 'gated', error: '', busy: false, done: '' }
  const d = dlg.value
  await loadDocs()
  if (dlg.value === d && !d.folder) d.folder = folderPaths.value[0] || ''
  try {
    const st = await api.getTrustSettings()
    if (dlg.value === d && st?.default_access_level === 'public') d.level = 'public'
  } catch { /* gated is the safe default */ }
}

async function create() {
  const d = dlg.value
  if (!d || d.busy) return
  d.busy = true
  d.error = ''
  try {
    const row = await api.createTrustContent({ kind: d.kind, folder: d.folder, title: d.title.trim(), access_level: d.level })
    items.value = [...items.value, row]
    d.done = row.content?.document_id || ''
    emit('changed')
  } catch (e) {
    d.error = renderApiError(e) || t('common.state.unknown')
  } finally {
    d.busy = false
  }
}

onMounted(load)
</script>
