<template>
  <section data-trust="requests-section" class="space-y-4">
    <div>
      <h2 class="text-lg font-semibold text-slate-100">{{ $t('trust_manager.requests.heading') }}</h2>
      <p class="mt-1 text-sm text-slate-400">{{ $t('trust_manager.requests.intro') }}</p>
    </div>

    <div class="flex flex-wrap items-center gap-3 text-sm">
      <div role="group" :aria-label="$t('trust_manager.requests.filter_label')" class="flex gap-1" data-trust="requests-filter">
        <button v-for="f in FILTERS" :key="f" type="button" :data-trust-filter="f" :aria-pressed="String(filter === f)" @click="setFilter(f)"
          :class="filter === f ? 'bg-slate-700 text-white border-slate-600' : 'text-slate-400 border-slate-700 hover:text-slate-200'"
          class="px-3 py-1 rounded-full border text-xs font-medium">{{ $t('trust_manager.requests.filter_' + f) }}</button>
      </div>
      <span v-if="visitorId" class="inline-flex items-center gap-2 px-2.5 py-1 rounded-full bg-slate-800 text-slate-200 text-xs" data-trust="requests-visitor-chip">
        <span class="break-all">{{ $t('trust_manager.requests.visitor_chip', { who: visitorLabel }) }}</span>
        <button type="button" data-trust="requests-visitor-clear" :aria-label="$t('trust_manager.requests.clear_visitor')" :title="$t('trust_manager.requests.clear_visitor')" @click="clearVisitor" class="text-slate-400 hover:text-white">&times;</button> <!-- i18n-ignore: typographic multiplication sign -->
      </span>
    </div>

    <div v-if="loadError" class="text-sm text-red-400" data-trust="requests-error">
      {{ $t('trust_manager.load_error', { message: loadError }) }}
      <button type="button" data-trust="requests-retry" @click="reload" class="ml-2 text-blue-400 hover:text-blue-300">{{ $t('common.action.retry') }}</button>
    </div>
    <div v-else-if="loading && !rows.length" class="text-sm text-slate-500" data-trust="requests-loading">{{ $t('trust_manager.requests.loading') }}</div>
    <div v-else-if="!rows.length" class="text-sm text-slate-500 border border-dashed border-slate-700 rounded-xl p-6" data-trust="requests-empty">{{ emptyText }}</div>

    <!-- Everything a visitor typed (name, company, message, titles) is shown as text, never HTML. -->
    <ul v-if="rows.length" class="space-y-4">
      <li v-for="r in rows" :key="r.id" class="border border-slate-800 rounded-xl bg-slate-900/40 p-4 space-y-3" data-trust="request" :data-trust-request="r.id">
        <div class="flex flex-wrap items-start justify-between gap-x-4 gap-y-1">
          <div class="min-w-0">
            <div class="text-slate-100 font-medium break-all" data-trust="r-email">{{ r.visitor.email }}</div>
            <div class="text-sm text-slate-400 break-words" data-trust="r-who">{{ [r.visitor.name, r.visitor.company].filter(Boolean).join(' · ') }}</div>
          </div>
          <div class="text-xs text-slate-400 text-right space-y-1">
            <div data-trust="r-created">{{ when(r.created_at) }}</div>
            <div class="flex items-center justify-end gap-2">
              <span v-if="r.visitor.blocked" class="px-2 py-0.5 rounded-full bg-red-500/15 text-red-300" data-trust="r-blocked">{{ $t('trust_manager.visitors.blocked') }}</span>
              <span class="px-2 py-0.5 rounded-full bg-slate-800 text-slate-300" data-trust="r-reason">{{ reasonLabel(r.reason) }}</span>
            </div>
          </div>
        </div>
        <p v-if="r.message" class="text-sm text-slate-300 whitespace-pre-line break-words border-l-2 border-slate-700 pl-3" data-trust="r-message">{{ r.message }}</p>

        <ul class="divide-y divide-slate-800">
          <li v-for="it in r.items" :key="it.id" class="py-2 space-y-2" data-trust="r-item" :data-trust-item="it.id" :data-trust-status="it.status">
            <div class="flex flex-wrap items-baseline justify-between gap-x-4 gap-y-1">
              <span class="text-slate-200 break-words min-w-0" data-trust="r-item-title">{{ it.title }}</span>

              <span v-if="it.status === 'approved'" class="flex flex-wrap items-center gap-3 text-sm">
                <span class="text-emerald-300" data-trust="r-approved" :title="decidedTip(it)">{{ approvedText(it) }}</span>
                <button type="button" data-trust="revoke-grant" :disabled="busy === r.id" @click="revoke(r, it)"
                  class="text-xs text-red-400 hover:text-red-300 disabled:opacity-40">{{ $t('trust_manager.requests.revoke') }}</button>
              </span>
              <span v-else-if="it.status === 'revoked'" class="text-sm text-slate-400" data-trust="r-status" :title="revokedTip(it)">{{ $t('trust_manager.requests.status.revoked') }}</span>
              <span v-else-if="it.status !== 'pending'" class="text-sm text-slate-400" data-trust="r-status" :title="decidedTip(it)">{{ statusLabel(it) }}</span>
            </div>

            <div v-if="it.status === 'pending'" class="space-y-2">
              <p v-if="it.unavailable" class="text-xs text-amber-300" data-trust="r-unavailable">{{ $t('trust_manager.requests.unavailable_note') }}</p>
              <div role="radiogroup" :aria-label="$t('trust_manager.requests.decision_label', { title: it.title })" class="flex flex-wrap items-center gap-4 text-sm text-slate-300">
                <label v-if="!it.unavailable" class="inline-flex items-center gap-1.5">
                  <input type="radio" :name="'dec-' + it.id" value="approve" :checked="draft(it).choice === 'approve'" data-trust="choice-approve" @change="draft(it).choice = 'approve'" />
                  {{ $t('trust_manager.requests.approve') }}
                </label>
                <label class="inline-flex items-center gap-1.5">
                  <input type="radio" :name="'dec-' + it.id" value="deny" :checked="draft(it).choice === 'deny'" data-trust="choice-deny" @change="draft(it).choice = 'deny'" />
                  {{ $t('trust_manager.requests.deny') }}
                </label>
                <label class="inline-flex items-center gap-1.5 text-slate-400">
                  <input type="radio" :name="'dec-' + it.id" value="" :checked="draft(it).choice === ''" data-trust="choice-none" @change="draft(it).choice = ''" />
                  {{ $t('trust_manager.requests.undecided') }}
                </label>
              </div>
              <div v-if="draft(it).choice === 'approve'" class="flex flex-wrap items-center gap-x-4 gap-y-2 text-sm text-slate-300">
                <label class="inline-flex items-center gap-2">
                  <span class="text-xs text-slate-500">{{ $t('trust_manager.requests.end_date') }}</span>
                  <input type="date" v-model="draft(it).date" :disabled="draft(it).noEnd" data-trust="end-date"
                    class="px-2 py-1 bg-slate-800 border border-slate-700 rounded-lg text-slate-200 disabled:opacity-40" />
                </label>
                <label class="inline-flex items-center gap-1.5">
                  <input type="checkbox" v-model="draft(it).noEnd" data-trust="no-end-date" />
                  {{ $t('trust_manager.requests.no_end_date') }}
                </label>
                <span class="text-xs text-slate-500">{{ $t('trust_manager.requests.end_date_hint') }}</span>
              </div>
            </div>
          </li>
        </ul>

        <div v-if="hasPending(r)" class="flex flex-wrap items-center gap-3">
          <button type="button" data-trust="save-decisions" :disabled="busy === r.id" @click="save(r)"
            class="px-3 py-1.5 text-sm font-medium rounded-lg bg-blue-600 hover:bg-blue-500 text-white disabled:opacity-50">{{ busy === r.id ? $t('trust_manager.requests.saving') : $t('trust_manager.requests.save') }}</button>
        </div>
        <p v-if="errors[r.id]" class="text-sm text-red-400" role="alert" data-trust="r-error">{{ errors[r.id] }}</p>
      </li>
    </ul>

    <div v-if="nextBefore">
      <button type="button" data-trust="requests-more" :disabled="loadingMore" @click="loadMore"
        class="px-3 py-1.5 text-sm rounded-lg border border-slate-700 text-slate-200 hover:bg-slate-800 disabled:opacity-50">{{ $t('trust_manager.requests.load_more') }}</button>
    </div>
  </section>
</template>

<script setup>
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRoute, useRouter } from 'vue-router'
import { api } from '../../api'
import { useConfirm } from '../../composables/useConfirm.js'
import { renderApiError } from '../../composables/useApiError.js'
import { formatDate, formatDay } from '../../composables/useFormat.js'

// Access requests for restricted items (#527): newest first, filtered to the open
// ones by default, and to one visitor when the route carries `visitor_id` (the
// Visitors tab links here). Every pending item is decided on its own; one save
// sends the choices made on a request as a single call.
const props = defineProps({ active: { type: Boolean, default: true } })
const { t } = useI18n()
const route = useRoute()
const router = useRouter()

const FILTERS = ['open', 'all']
const PAGE = 50
const DAY = 86400
const REASONS = ['existing_customer', 'prospective_customer', 'auditor', 'other']
const reasonLabel = (r) => (REASONS.includes(r) ? t('trust_manager.requests.reason.' + r) : r)

const rows = ref([])
const nextBefore = ref(null)
const loading = ref(true)
const loadingMore = ref(false)
const loadError = ref('')
const filter = ref('open')
const busy = ref(0)
const errors = reactive({})
const drafts = reactive({})

const visitorId = computed(() => {
  const v = route?.query?.visitor_id
  return typeof v === 'string' && /^[1-9]\d*$/.test(v) ? v : ''
})
const visitorLabel = computed(() => {
  const hit = rows.value.find((r) => String(r.visitor.id) === visitorId.value)
  return hit ? hit.visitor.email : t('trust_manager.requests.visitor_chip_id', { id: visitorId.value })
})
const emptyText = computed(() => t(visitorId.value ? 'trust_manager.requests.empty_visitor' : filter.value === 'open' ? 'trust_manager.requests.empty_open' : 'trust_manager.requests.empty_all'))

// A request created, decided or revoked is an instant: formatDate. The end date
// of a grant is a calendar day: formatDay, which pins UTC.
const when = (sec) => formatDate(sec, 'datetime')
// The server stores the END INSTANT (00:00 UTC of the day after the last day), so
// the last day is one day earlier.
const lastDay = (it) => formatDay(it.expires_at - DAY)
const statusLabel = (it) => t('trust_manager.requests.status.' + it.status)
const approvedText = (it) => (it.expires_at == null ? t('trust_manager.requests.approved_no_end') : t('trust_manager.requests.approved_until', { date: lastDay(it) }))
const decidedTip = (it) => (it.decided_at ? t('trust_manager.requests.decided_tip', { by: it.decided_by || '-', time: when(it.decided_at) }) : '')
const revokedTip = (it) => (it.revoked_at ? t('trust_manager.requests.revoked_tip', { by: it.revoked_by || '-', time: when(it.revoked_at) }) : '')

// Pending and no longer decidable as an approval: the item is gone, hidden or no
// longer restricted. The server reports it as status "unavailable"; it can only
// be denied (which closes it).
const isPendingItem = (it) => it.status === 'pending' || it.status === 'unavailable'
const hasPending = (r) => r.items.some(isPendingItem)

// The default end date: 90 days from today, as a UTC calendar day.
const defaultDate = () => new Date(Date.now() + 90 * DAY * 1000).toISOString().slice(0, 10)
// Drafts are made when a page arrives, never while rendering.
const draft = (it) => drafts[it.id]

// Normalised once per load: an "unavailable" item is shown like a pending one that
// can only be denied. Each one waiting for a decision gets its draft here.
function prepare(r) {
  const items = r.items.map((it) => (it.status === 'unavailable' ? { ...it, status: 'pending', unavailable: true } : it))
  for (const it of items) {
    if (it.status === 'pending' && !drafts[it.id]) drafts[it.id] = { choice: '', date: defaultDate(), noEnd: false }
  }
  return { ...r, items }
}

let seq = 0
async function load(before) {
  const mine = ++seq
  if (before) loadingMore.value = true
  else { loading.value = true; loadError.value = '' }
  try {
    const page = await api.listTrustRequests({ status: filter.value, visitor_id: visitorId.value, limit: PAGE, before })
    if (mine !== seq) return
    const list = (page.requests || []).map(prepare)
    rows.value = before ? rows.value.concat(list) : list
    nextBefore.value = page.next_before ?? null
  } catch (e) {
    if (mine !== seq) return
    loadError.value = renderApiError(e)
  } finally {
    if (mine === seq) { loading.value = false; loadingMore.value = false }
  }
}
function reload() {
  nextBefore.value = null
  return load()
}
const loadMore = () => (nextBefore.value ? load(nextBefore.value) : undefined)
function setFilter(f) {
  if (filter.value === f) return
  filter.value = f
  reload()
}
const clearVisitor = () => router?.replace({ query: { ...route?.query, tab: 'requests', visitor_id: undefined } })

// Replaces a request with the server's answer, keeping its place in the list.
const replaceRequest = (next) => { rows.value = rows.value.map((r) => (r.id === next.id ? prepare(next) : r)) }

async function guarded(r, fn, key) {
  busy.value = r.id
  errors[r.id] = ''
  try {
    await fn()
  } catch (e) {
    errors[r.id] = t(key, { message: renderApiError(e) })
    // Somebody else decided in the meantime: show the request as it is now.
    if (e && e.status === 409) reload()
  } finally {
    busy.value = 0
  }
}

function save(r) {
  const decisions = []
  for (const it of r.items) {
    if (!isPendingItem(it)) continue
    const d = draft(it)
    if (d.choice === 'deny') decisions.push({ item: it.id, decision: 'deny' })
    else if (d.choice === 'approve') {
      if (!d.noEnd && !/^\d{4}-\d{2}-\d{2}$/.test(d.date || '')) {
        errors[r.id] = t('trust_manager.requests.save_end_date')
        return
      }
      decisions.push({ item: it.id, decision: 'approve', expires_on: d.noEnd ? null : d.date })
    }
  }
  if (!decisions.length) {
    errors[r.id] = t('trust_manager.requests.save_none')
    return
  }
  return guarded(r, async () => {
    const next = await api.decideTrustRequest(r.id, decisions)
    for (const d of decisions) delete drafts[d.item]
    replaceRequest(next)
  }, 'trust_manager.requests.save_error')
}

async function revoke(r, it) {
  const msg = t('trust_manager.requests.revoke_confirm', { title: it.title, email: r.visitor.email })
  if (!await useConfirm().ask(msg, { confirm: t('trust_manager.requests.revoke') })) return
  return guarded(r, async () => {
    const next = await api.revokeTrustRequestItem(it.id)
    rows.value = rows.value.map((x) => (x.id === r.id ? { ...x, items: x.items.map((y) => (y.id === it.id ? { ...y, ...next } : y)) } : x))
  }, 'trust_manager.requests.revoke_error')
}

// The tab stays mounted while hidden: nothing is requested until it is shown,
// and it is read again each time it is shown (requests arrive in between).
watch(visitorId, () => { if (props.active) reload() })
watch(() => props.active, (on, was) => { if (on && !was) reload() })
onMounted(() => { if (props.active) load() })
</script>
