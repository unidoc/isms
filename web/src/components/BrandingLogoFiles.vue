<template>
  <div>
    <label class="block text-xs text-slate-500 mb-1">{{ t('admin.branding.logo') }}</label>
    <div class="flex items-center gap-3 mb-2">
      <label class="px-3 py-1.5 bg-slate-800 hover:bg-slate-700 border border-slate-700 rounded-lg text-xs text-slate-300 cursor-pointer transition-colors">
        {{ t('admin.branding.upload') }}
        <input type="file" accept=".png,.svg" class="hidden" data-testid="logo-input" @change="upload" />
      </label>
      <span v-if="msg" class="text-[10px]" :class="msgErr ? 'text-red-400' : 'text-emerald-400'">{{ msg }}</span>
    </div>
    <div class="text-[10px] text-slate-600">{{ t('admin.branding.logo_hint') }}</div>
    <div v-if="rows.length" class="mt-3">
      <div class="text-[10px] text-slate-600 mb-2">{{ t('admin.branding.preview') }}</div>
      <div class="space-y-3">
        <div v-for="row in rows" :key="row.variant" :data-testid="'logo-row-' + row.variant" class="p-4 bg-slate-800/50 border border-slate-700 rounded-lg">
          <div class="flex items-center justify-between gap-3 mb-3">
            <div class="flex items-center gap-2">
              <span class="text-xs text-slate-300">{{ t(row.label) }}</span>
              <span v-if="row.variant === active" data-testid="logo-active" class="px-1.5 py-0.5 rounded text-[9px] bg-emerald-900/30 border border-emerald-800 text-emerald-300">{{ t('admin.branding.logo_active') }}</span>
            </div>
            <button type="button" :data-testid="'logo-remove-' + row.variant" :disabled="busy" class="text-[10px] text-red-400 hover:text-red-300 disabled:opacity-50 transition-colors" @click="remove(row.variant)">{{ t('admin.branding.logo_remove') }}</button>
          </div>
          <div v-if="!broken[row.variant]" class="flex items-center gap-6">
            <div>
              <div class="text-[9px] text-slate-600 mb-1">{{ t('admin.branding.preview_sidebar') }}</div>
              <div class="bg-slate-900 rounded-lg p-2 inline-block"><img :src="previewUrl(row.variant)" alt="" class="h-9 w-auto max-w-[8rem] object-contain" @error="broken[row.variant] = true" /></div>
            </div>
            <div>
              <div class="text-[9px] text-slate-600 mb-1">{{ t('admin.branding.preview_login') }}</div>
              <div class="bg-slate-900 rounded-lg p-2 inline-block"><img :src="previewUrl(row.variant)" alt="" class="h-14 w-auto max-w-[12rem] object-contain" @error="broken[row.variant] = true" /></div>
            </div>
          </div>
        </div>
      </div>
    </div>
    <div v-if="exportHint" data-testid="logo-export-hint" class="mt-3 text-[10px] text-amber-400">{{ t('admin.branding.logo_export_hint') }}</div>
  </div>
</template>

<script setup>
import { ref, reactive, computed, onMounted } from 'vue'
import { useI18n } from 'vue-i18n'
import { api } from '../api'
import { renderApiError } from '../composables/useApiError.js'

// The logo block of Admin > Branding. An organization can keep an SVG and a PNG
// side by side: the web shows the one uploaded last, and PDF and DOCX exports
// print the PNG. `changed` tells the page the stored logo changed, so it can
// refresh what the rest of the app shows (the sidebar logo).
const emit = defineEmits(['changed'])
const { t } = useI18n()

const VARIANTS = [
  { variant: 'svg', file: 'logo.svg', label: 'admin.branding.logo_row_svg' },
  { variant: 'png', file: 'logo.png', label: 'admin.branding.logo_row_png' },
]

const files = ref([])
const active = ref('')
// /branding/logo is cached for an hour, so every load gets a new stamp.
const stamp = ref(Date.now())
const broken = reactive({})
const busy = ref(false)
const msg = ref('')
const msgErr = ref(false)

const rows = computed(() => VARIANTS.filter(v => files.value.includes(v.file)))
const exportHint = computed(() => files.value.includes('logo.svg') && !files.value.includes('logo.png'))

function previewUrl(variant) {
  return `/branding/logo?variant=${variant}&t=${stamp.value}`
}

function say(text, isErr) {
  msg.value = text
  msgErr.value = isErr
}

// A failed reload keeps what is shown: it is the last known stored state.
async function load() {
  try {
    const res = await api.getBrandingFiles()
    files.value = Array.isArray(res?.files) ? res.files : []
    active.value = res?.active || ''
    stamp.value = Date.now()
    for (const k of Object.keys(broken)) delete broken[k]
  } catch (e) {
    // keep the current rows
  }
}

async function upload(event) {
  const input = event.target
  const file = input.files?.[0]
  if (!file) return
  say('', false)
  try {
    if (file.size > 2 * 1024 * 1024) {
      say(t('admin.branding.error_too_large'), true)
      return
    }
    await api.uploadBranding(file, 'logo')
    say(t('admin.branding.logo_uploaded'), false)
    await load()
    emit('changed')
  } catch (e) {
    // The previews stay: they show what is still stored.
    say(renderApiError(e) || t('admin.branding.error_upload'), true)
  } finally {
    input.value = '' // picking the same file again must fire a change
  }
}

async function remove(variant) {
  busy.value = true
  say('', false)
  try {
    await api.deleteBranding(`logo.${variant}`)
    await load()
    emit('changed')
  } catch (e) {
    say(renderApiError(e) || t('admin.branding.error_upload'), true)
  } finally {
    busy.value = false
  }
}

onMounted(load)
</script>
