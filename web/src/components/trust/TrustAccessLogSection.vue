<template>
  <section data-trust="access-section" class="space-y-4">
    <div class="flex flex-wrap items-center justify-between gap-3">
      <h2 class="text-lg font-semibold text-slate-100">{{ $t('trust_manager.access.heading') }}</h2>
      <button type="button" data-trust="access-csv" :disabled="downloading" @click="downloadCsv"
        class="px-3 py-1.5 text-sm font-medium rounded-lg border border-slate-700 text-slate-200 hover:bg-slate-800 disabled:opacity-50 disabled:cursor-not-allowed">{{ $t('trust_manager.access.download_csv') }}</button>
    </div>
    <div v-if="downloadError" class="text-sm text-red-400" data-trust="access-csv-error">{{ downloadError }}</div>

    <div class="grid gap-3 sm:grid-cols-2 lg:grid-cols-5 text-sm" data-trust="access-filters">
      <div>
        <label for="access-visitor" class="block text-xs text-slate-500 mb-1">{{ $t('trust_manager.access.filter_visitor') }}</label>
        <select id="access-visitor" data-trust="filter-visitor" :value="visitorId" @change="setVisitor($event.target.value)"
          class="w-full px-2 py-1.5 bg-slate-800 border border-slate-700 rounded-lg text-slate-200">
          <option value="">{{ $t('trust_manager.access.all_visitors') }}</option>
          <option v-for="v in visitorOptions" :key="v.id" :value="String(v.id)">{{ v.label }}</option>
        </select>
      </div>
      <div>
        <label for="access-item" class="block text-xs text-slate-500 mb-1">{{ $t('trust_manager.access.filter_item') }}</label>
        <select id="access-item" data-trust="filter-item" v-model="item" @change="reload"
          class="w-full px-2 py-1.5 bg-slate-800 border border-slate-700 rounded-lg text-slate-200">
          <option value="">{{ $t('trust_manager.access.all_items') }}</option>
          <option v-for="it in itemOptions" :key="it.id" :value="it.id">{{ it.label }}</option>
        </select>
      </div>
      <div>
        <label for="access-action" class="block text-xs text-slate-500 mb-1">{{ $t('trust_manager.access.filter_action') }}</label>
        <select id="access-action" data-trust="filter-action" v-model="action" @change="reload"
          class="w-full px-2 py-1.5 bg-slate-800 border border-slate-700 rounded-lg text-slate-200">
          <option value="">{{ $t('trust_manager.access.all_actions') }}</option>
          <option v-for="a in ACTIONS" :key="a" :value="a">{{ actionLabel(a) }}</option>
        </select>
      </div>
      <div>
        <label for="access-since" class="block text-xs text-slate-500 mb-1">{{ $t('trust_manager.access.filter_from') }}</label>
        <input id="access-since" type="date" data-trust="filter-since" :value="from" @change="from = $event.target.value; reload()"
          class="w-full px-2 py-1.5 bg-slate-800 border border-slate-700 rounded-lg text-slate-200" />
      </div>
      <div>
        <label for="access-until" class="block text-xs text-slate-500 mb-1">{{ $t('trust_manager.access.filter_to') }}</label>
        <input id="access-until" type="date" data-trust="filter-until" :value="to" @change="to = $event.target.value; reload()"
          class="w-full px-2 py-1.5 bg-slate-800 border border-slate-700 rounded-lg text-slate-200" />
      </div>
    </div>
    <div class="flex flex-wrap items-center gap-3 text-xs text-slate-500">
      <span data-trust="access-utc-hint">{{ $t('trust_manager.access.utc_hint') }}</span>
      <button v-if="filtered" type="button" data-trust="filter-clear" @click="clearFilters" class="text-blue-400 hover:text-blue-300">{{ $t('trust_manager.access.clear_filters') }}</button>
    </div>

    <div v-if="loadError" class="text-sm text-red-400" data-trust="access-error">
      {{ $t('trust_manager.load_error', { message: loadError }) }}
      <button type="button" data-trust="access-retry" @click="reload" class="ml-2 text-blue-400 hover:text-blue-300">{{ $t('common.action.retry') }}</button>
    </div>
    <div v-else-if="loading && !rows.length" class="text-sm text-slate-500" data-trust="access-loading">{{ $t('trust_manager.access.loading') }}</div>
    <div v-else-if="!rows.length" class="text-sm text-slate-500 border border-dashed border-slate-700 rounded-xl p-6" data-trust="access-empty">{{ filtered ? $t('trust_manager.access.empty_filtered') : $t('trust_manager.access.empty') }}</div>

    <div v-if="rows.length" class="overflow-x-auto border border-slate-800 rounded-xl bg-slate-900/40">
      <table class="w-full min-w-[48rem] text-sm text-left">
        <thead class="text-xs uppercase tracking-wide text-slate-500 border-b border-slate-800">
          <tr>
            <th class="px-3 py-2 font-medium">{{ $t('trust_manager.access.col_time') }}</th>
            <th class="px-3 py-2 font-medium">{{ $t('trust_manager.access.col_visitor') }}</th>
            <th class="px-3 py-2 font-medium">{{ $t('trust_manager.access.col_action') }}</th>
            <th class="px-3 py-2 font-medium">{{ $t('trust_manager.access.col_item') }}</th>
            <th class="px-3 py-2 font-medium">{{ $t('trust_manager.access.col_by') }}</th>
            <th class="px-3 py-2 font-medium">{{ $t('trust_manager.access.col_ip') }}</th>
          </tr>
        </thead>
        <tbody class="divide-y divide-slate-800">
          <!-- Names, companies, titles and file names are typed by people: text only, never HTML. -->
          <tr v-for="e in rows" :key="e.id" :data-trust-entry="e.id">
            <td class="px-3 py-2 text-slate-400 whitespace-nowrap" data-trust="e-time">{{ when(e.created_at) }}</td>
            <td class="px-3 py-2 break-words" data-trust="e-visitor">
              <span v-if="!e.visitor" class="text-slate-500">-</span>
              <span v-else-if="e.visitor.erased" class="text-slate-500" data-trust="e-erased">{{ $t('trust_manager.access.deleted_visitor', { id: e.visitor.id }) }}</span>
              <span v-else class="text-slate-200" :title="visitorTitle(e.visitor)">{{ e.visitor.email }}</span>
            </td>
            <td class="px-3 py-2 text-slate-300 whitespace-nowrap" data-trust="e-action">{{ actionLabel(e.action) }}</td>
            <td class="px-3 py-2 text-slate-300 break-words" data-trust="e-item">{{ itemText(e) }}</td>
            <td class="px-3 py-2 text-slate-300 break-words" data-trust="e-by">{{ e.actor || '-' }}</td>
            <td class="px-3 py-2 text-slate-400 whitespace-nowrap" data-trust="e-ip">{{ e.ip || '-' }}</td>
          </tr>
        </tbody>
      </table>
    </div>
    <div v-if="nextCursor">
      <button type="button" data-trust="access-more" :disabled="loadingMore" @click="loadMore"
        class="px-3 py-1.5 text-sm rounded-lg border border-slate-700 text-slate-200 hover:bg-slate-800 disabled:opacity-50">{{ $t('trust_manager.access.load_more') }}</button>
    </div>
  </section>
</template>

<script setup>
import { computed, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRoute, useRouter } from 'vue-router'
import { api } from '../../api'
import { renderApiError } from '../../composables/useApiError.js'
import { formatDate } from '../../composables/useFormat.js'
import { saveBlob } from '../../utils/saveBlob.js'

// The access log (#526): what visitors did and what managers did to visitors,
// newest first, with filters, "Load more" paging and a CSV export of the same
// filters. The visitor filter lives in the route query (`visitor_id`) so the
// Visitors tab can link here.
const props = defineProps({ active: { type: Boolean, default: true } })
const { t } = useI18n()
const route = useRoute()
const router = useRouter()

// The actions this release writes; the access request actions come later.
const ACTIONS = ['signed_in', 'nda_accepted', 'nda_skipped', 'viewed', 'downloaded', 'blocked', 'unblocked', 'sessions_revoked', 'erased']
const actionLabel = (a) => (ACTIONS.includes(a) ? t('trust_manager.access.action.' + a) : a)
const PAGE = 100

const rows = ref([])
const nextCursor = ref(null)
const loading = ref(true)
const loadingMore = ref(false)
const loadError = ref('')
const downloading = ref(false)
const downloadError = ref('')
const visitors = ref([])
const items = ref([])

const item = ref('')
const action = ref('')
const from = ref('')
const to = ref('')
const visitorId = computed(() => {
  const v = route?.query?.visitor_id
  return typeof v === 'string' && /^[1-9]\d*$/.test(v) ? v : ''
})
const filtered = computed(() => !!(visitorId.value || item.value || action.value || from.value || to.value))

const visitorOptions = computed(() => {
  const out = visitors.value.map((v) => ({ id: v.id, label: v.email }))
  if (visitorId.value && !out.some((o) => String(o.id) === visitorId.value)) {
    out.push({ id: visitorId.value, label: t('trust_manager.access.deleted_visitor', { id: visitorId.value }) })
  }
  return out
})
// Every item the log has rows for (also unpublished ones), as `kind:ref`. Two
// items with the same title are told apart by their kind.
const itemOptions = computed(() => {
  const count = {}
  for (const it of items.value) count[it.title] = (count[it.title] || 0) + 1
  return items.value.map((it) => {
    const title = it.title || it.ref
    return { id: `${it.kind}:${it.ref}`, label: count[it.title] > 1 ? `${title} (${t('trust_manager.access.kind.' + it.kind)})` : title }
  })
})

const when = (sec) => formatDate(sec, 'datetime')
const visitorTitle = (v) => [v.name, v.company].filter(Boolean).join(' · ')
function itemText(e) {
  if (!e.item) return '-'
  const parts = [e.item.title || e.item.ref]
  if (e.item.kind === 'document' && e.version) parts.push(t('trust_manager.access.version', { version: e.version }))
  if (e.action === 'downloaded' && e.file_name) parts.push(e.file_name)
  return parts.join(' · ')
}

const params = () => ({ visitor_id: visitorId.value, item: item.value, action: action.value, from: from.value, to: to.value })

let seq = 0
async function load(cursor) {
  const mine = ++seq
  if (cursor) loadingMore.value = true
  else { loading.value = true; loadError.value = '' }
  try {
    const page = await api.listTrustAccessLog({ ...params(), limit: PAGE, cursor })
    if (mine !== seq) return
    rows.value = cursor ? rows.value.concat(page.entries) : page.entries
    nextCursor.value = page.next_cursor || null
  } catch (e) {
    if (mine !== seq) return
    loadError.value = renderApiError(e)
  } finally {
    if (mine === seq) { loading.value = false; loadingMore.value = false }
  }
}
// A filter changed: back to the first page.
function reload() {
  nextCursor.value = null
  return load()
}
const loadMore = () => (nextCursor.value ? load(nextCursor.value) : undefined)

function setVisitor(v) {
  router?.replace({ query: { ...route?.query, tab: 'access', visitor_id: v || undefined } })
}
function clearFilters() {
  item.value = action.value = from.value = to.value = ''
  if (visitorId.value) setVisitor('')
  else reload()
}

async function loadOptions() {
  try { visitors.value = await api.listTrustVisitors() } catch { /* the filter then offers only the active id */ }
  try { items.value = await api.listTrustAccessItems() } catch { /* the filter then offers no items */ }
}

async function downloadCsv() {
  if (downloading.value) return
  downloading.value = true
  downloadError.value = ''
  try {
    const { blob, filename } = await api.downloadTrustAccessLog(params())
    saveBlob(blob, filename || 'trust-access-log.csv')
  } catch (e) {
    downloadError.value = t('trust_manager.access.download_error', { message: renderApiError(e) })
  } finally {
    downloading.value = false
  }
}

// The tab stays mounted while hidden, so nothing is requested until it is shown
// (the first time, and again each time it is shown: the log and the visitor list
// move on in between).
watch(visitorId, () => { if (props.active) reload() })
watch(() => props.active, (on, was) => { if (on && !was) { loadOptions(); reload() } })
onMounted(() => { if (props.active) { loadOptions(); load() } })
</script>
