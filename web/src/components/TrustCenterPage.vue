<template>
  <!-- The public trust center (#519). A light page whatever the app theme is: it
       is read by visitors with no account, often from a link in a security
       questionnaire. Everything it shows comes from the anonymous trust API, with
       no Authorization header, so a signed-in reader sees what a visitor sees. -->
  <div class="trust-page min-h-screen bg-slate-50 text-slate-900 flex flex-col">
    <div v-if="state === 'loading'" class="flex-1 flex items-center justify-center text-sm text-slate-500" data-trust="loading">
      {{ $t('trust.public.loading') }}
    </div>

    <div v-else-if="state === 'unavailable'" class="flex-1 flex items-center justify-center px-4" data-trust="unavailable">
      <p class="text-slate-600 text-center">{{ $t('trust.public.unavailable') }}</p>
    </div>

    <div v-else-if="state === 'error'" class="flex-1 flex flex-col items-center justify-center gap-3 px-4" data-trust="error">
      <p class="text-slate-600 text-center">{{ $t('trust.public.error_load') }}</p>
      <button type="button" class="px-4 py-2 rounded-lg text-sm font-medium text-white hover:opacity-90 trust-fill" data-trust="retry" @click="load">
        {{ $t('trust.public.retry') }}
      </button>
    </div>

    <template v-else>
      <header class="bg-white border-b border-slate-200" data-trust="page">
        <div class="max-w-4xl mx-auto px-4 py-4 flex items-center gap-3">
          <img v-if="!logoFailed" :src="logoSrc" alt="" class="h-9 w-auto max-w-[8rem] object-contain" @error="logoFailed = true" />
          <div class="min-w-0 flex-1">
            <div class="font-semibold truncate trust-brand-text" data-trust="brand">{{ ov.branding_name }}</div>
            <div class="text-xs text-slate-500">{{ $t('trust.public.heading') }}</div>
          </div>
          <template v-if="signInShown">
            <div v-if="visitor" class="flex items-center gap-2 text-sm shrink-0" data-trust="visitor">
              <span class="text-slate-600 max-w-[14rem] truncate" data-trust="visitor-email">{{ $t('trust.public.signed_in_as', { email: visitor.email }) }}</span>
              <button type="button" class="font-medium trust-brand-text hover:underline" data-trust="sign-out" :disabled="signingOut" @click="signOut">
                {{ $t('trust.public.sign_out') }}
              </button>
            </div>
            <button v-else type="button" class="text-sm font-medium trust-brand-text hover:underline shrink-0 text-right disabled:opacity-70 disabled:no-underline disabled:cursor-default" data-trust="sign-in-link" :disabled="!visitorFeatures" @click="openSignIn">
              {{ $t('trust.public.sign_in_link') }}
            </button>
          </template>
          <a v-if="hasSession" href="/" class="text-sm font-medium trust-brand-text hover:underline shrink-0" data-trust="back-to-app" @click="go($event, '/')">
            {{ $t('trust.public.back_to_app') }}
          </a>
        </div>

        <!-- Sign-in form: a one-time link by email. The answer to a send is the
             same text whatever the server knows about the address. -->
        <div v-if="signInAvailable && !visitor && formOpen" class="border-t border-slate-100 bg-slate-50" data-trust="sign-in-form">
          <form class="max-w-4xl mx-auto px-4 py-4 space-y-3" novalidate @submit.prevent="sendLink">
            <h2 class="text-sm font-semibold">{{ $t('trust.public.sign_in_heading') }}</h2>
            <p class="text-sm text-slate-600">{{ $t('trust.public.sign_in_intro') }}</p>
            <div>
              <label for="trust-sign-in-email" class="block text-sm font-medium text-slate-700">{{ $t('trust.public.sign_in_email') }}</label>
              <input id="trust-sign-in-email" v-model="email" type="email" autocomplete="email" required maxlength="320"
                class="mt-1 w-full max-w-md rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm text-slate-900" data-trust="sign-in-email" />
            </div>
            <p v-if="privacyUrl" class="text-xs text-slate-500">
              <a :href="privacyUrl" target="_blank" rel="noopener noreferrer" class="underline hover:text-slate-700" data-trust="privacy">{{ $t('trust.public.sign_in_privacy') }}</a>
            </p>
            <p v-if="sendState === 'sent'" class="text-sm text-slate-700" role="status" data-trust="sign-in-sent">{{ $t('trust.public.sign_in_sent') }}</p>
            <p v-else-if="sendError" class="text-sm text-red-700" role="alert" data-trust="sign-in-error">{{ sendError }}</p>
            <div class="flex items-center gap-2">
              <button type="submit" class="px-4 py-2 rounded-lg text-sm font-medium text-white hover:opacity-90 trust-fill disabled:opacity-60" data-trust="sign-in-submit" :disabled="sendState === 'sending'">
                {{ sendLabel }}
              </button>
              <button type="button" class="px-3 py-2 rounded-lg text-sm text-slate-700 hover:bg-slate-100" data-trust="sign-in-cancel" @click="formOpen = false">
                {{ $t('trust.public.sign_in_cancel') }}
              </button>
            </div>
          </form>
        </div>
      </header>

      <main class="flex-1 w-full max-w-4xl mx-auto px-4 py-8 space-y-8">
        <!-- What happened to the access request the visitor sent (or sent with a
             sign-in link): said once, until dismissed. -->
        <div v-if="notice" class="flex items-start gap-3 text-sm text-slate-800 bg-white border border-slate-300 rounded-lg px-3 py-2" role="status" data-trust="request-notice" :data-trust-notice="notice.kind">
          <p class="flex-1">{{ notice.text }}</p>
          <button type="button" class="text-slate-500 hover:text-slate-800" data-trust="request-notice-dismiss" :aria-label="$t('trust.public.notice_dismiss')" @click="notice = null">&times;</button> <!-- i18n-ignore: typographic multiplication sign -->
        </div>

        <!-- Document page -->
        <section v-if="docId" data-trust="document-page">
          <a :href="root" class="text-sm font-medium trust-brand-text hover:underline" data-trust="doc-back" @click="go($event, root)">
            <svg class="inline w-4 h-4 -mt-0.5" aria-hidden="true" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M19 12H5M11 6l-6 6 6 6" /></svg>
            {{ $t('trust.public.doc_back') }}
          </a>

          <p v-if="docState === 'loading'" class="mt-6 text-sm text-slate-500">{{ $t('trust.public.loading') }}</p>

          <p v-else-if="docState === 'missing'" class="mt-6 text-slate-600" data-trust="doc-unavailable">
            {{ $t('trust.public.doc_unavailable') }}
          </p>

          <div v-else-if="docState === 'error'" class="mt-6 flex flex-col items-start gap-3">
            <p class="text-slate-600">{{ $t('trust.public.error_load') }}</p>
            <button type="button" class="px-4 py-2 rounded-lg text-sm font-medium text-white hover:opacity-90 trust-fill" @click="loadDocument">
              {{ $t('trust.public.retry') }}
            </button>
          </div>

          <div v-else-if="docState === 'locked'" class="mt-6 bg-white border border-slate-200 rounded-xl p-6" data-trust="locked">
            <h1 class="text-2xl font-semibold">{{ lockedItem.title }}</h1>
            <p class="mt-2 text-sm text-slate-600">{{ $t('trust.public.doc_locked', { access: accessLabel(lockedItem.access_level) }) }}</p>
            <p v-if="needsSignIn(lockedItem)" class="mt-4 text-sm">
              <button type="button" class="font-medium trust-brand-text hover:underline disabled:opacity-70 disabled:no-underline disabled:cursor-default" data-trust="doc-sign-in" :disabled="!visitorFeatures" @click="openSignIn">{{ $t('trust.public.doc_sign_in') }}</button>
            </p>
            <p v-else-if="needsNDA(lockedItem)" class="mt-4 text-sm">
              <button type="button" class="font-medium trust-brand-text hover:underline" data-trust="doc-accept-nda" @click="openNDA">{{ $t('trust.public.action_accept_nda') }}</button>
            </p>
            <p v-else-if="ndaLocked(lockedItem)" class="mt-4 text-sm text-slate-600" data-trust="doc-nda-unavailable">{{ $t('trust.public.action_nda_unavailable') }}</p>
            <p v-else-if="canAskAccess(lockedItem)" class="mt-4 text-sm flex flex-wrap items-center gap-x-3 gap-y-1" data-trust="doc-request">
              <span v-if="requestNote(lockedItem)" class="text-slate-600" data-trust="request-state" :data-trust-state="reqStatus(lockedItem)">{{ requestNote(lockedItem) }}</span>
              <button v-if="reqStatus(lockedItem) !== 'pending'" type="button" class="font-medium trust-brand-text hover:underline" data-trust="request-access" @click="openRequest(lockedItem)">{{ requestLabel(lockedItem) }}</button>
            </p>
            <p v-else class="mt-4 text-sm">
              <a v-if="isEmail(ov.security_contact)" :href="'mailto:' + ov.security_contact" class="font-medium trust-brand-text hover:underline">{{ $t('trust.public.action_contact', { contact: ov.security_contact }) }}</a>
              <span v-else-if="ov.security_contact" class="font-medium">{{ $t('trust.public.action_contact', { contact: ov.security_contact }) }}</span>
              <span v-else class="text-slate-600">{{ $t('trust.public.action_on_request') }}</span>
            </p>
          </div>

          <article v-else-if="docState === 'ready'" class="mt-6" data-trust="doc">
            <h1 class="text-2xl font-semibold">{{ doc.title }}</h1>
            <p class="mt-2 text-sm text-slate-600 flex flex-wrap gap-x-4 gap-y-1">
              <span>{{ $t('trust.public.doc_version', { version: doc.version }) }}</span>
              <span>{{ $t('trust.public.doc_approved', { date: fmtDate(doc.approved_at) }) }}</span>
              <span class="min-w-0 truncate" :title="doc.content_hash">{{ $t('trust.public.doc_hash') }}: <code class="text-xs">{{ shortHash(doc.content_hash) }}</code></span>
            </p>
            <div class="trust-prose mt-6" data-trust="doc-body" @click="onContentClick" v-html="docHtml"></div>
          </article>
        </section>

        <!-- Landing page -->
        <template v-else>
          <p v-if="!hasOverview && !documents.length && !certifications.length && !subprocessors.length && !cards.length && !faqs.length && !updateLists.length" class="text-slate-600" data-trust="empty">
            {{ $t('trust.public.empty') }}
          </p>

          <section v-if="hasOverview" data-trust="overview">
            <div class="trust-prose" @click="onContentClick" v-html="overviewHtml"></div>
            <p v-if="ov.security_contact" class="mt-4 text-sm text-slate-600">
              {{ $t('trust.public.security_contact') }}:
              <a v-if="isEmail(ov.security_contact)" :href="'mailto:' + ov.security_contact" class="font-medium trust-brand-text hover:underline">{{ ov.security_contact }}</a>
              <span v-else class="font-medium text-slate-900">{{ ov.security_contact }}</span>
            </p>
          </section>

          <!-- Topic cards (#523): the row exists only when this visitor may read it,
               so nothing is shown about a card that is not readable. -->
          <section v-if="cards.length" class="grid gap-4 sm:grid-cols-2 lg:grid-cols-3" data-trust="cards">
            <article v-for="c in cards" :key="c.id" class="bg-white border border-slate-200 rounded-xl p-5 flex flex-col" data-trust="card">
              <h2 class="text-base font-semibold break-words" data-trust="card-title">{{ c.title }}</h2>
              <ul class="mt-3 space-y-2 text-sm text-slate-700 list-disc pl-5 flex-1" data-trust="card-items">
                <li v-for="(it, i) in c.items" :key="i" data-trust="card-item">
                  <div class="trust-prose" @click="onContentClick" v-html="sanitize(it.html)"></div>
                  <a v-if="it.source" :href="basePath + '/documents/' + it.source.id" class="mt-1 inline-block text-xs font-medium trust-brand-text hover:underline"
                    data-trust="card-source" @click="go($event, basePath + '/documents/' + it.source.id)">{{ $t('trust.public.cards.source', { title: it.source.title }) }}</a>
                </li>
              </ul>
            </article>
          </section>

          <p v-if="ndaUnavailableNote" class="text-sm text-amber-800 bg-amber-50 border border-amber-200 rounded-lg px-3 py-2" role="status" data-trust="nda-unavailable-note">{{ $t('trust.public.nda_unavailable_note') }}</p>

          <section v-if="certifications.length" data-trust="certifications">
            <h2 class="text-lg font-semibold">{{ $t('trust.public.certifications.heading') }}</h2>
            <div class="mt-4 bg-white border border-slate-200 rounded-xl overflow-hidden" role="table">
              <div class="hidden md:grid md:grid-cols-[minmax(0,2fr)_minmax(0,1.2fr)_minmax(0,1.6fr)_minmax(0,1.1fr)_minmax(0,1.4fr)] gap-4 px-4 py-2 text-xs font-medium uppercase tracking-wide text-slate-500 border-b border-slate-200 bg-slate-50" role="row">
                <div role="columnheader">{{ $t('trust.public.certifications.col_name') }}</div>
                <div role="columnheader">{{ $t('trust.public.certifications.col_type') }}</div>
                <div role="columnheader">{{ $t('trust.public.certifications.col_issuer') }}</div>
                <div role="columnheader">{{ $t('trust.public.certifications.col_status') }}</div>
                <div role="columnheader">{{ $t('trust.public.certifications.col_action') }}</div>
              </div>
              <div v-for="c in certifications" :key="c.id" role="row" data-trust="cert-row"
                class="grid gap-1 md:gap-4 md:grid-cols-[minmax(0,2fr)_minmax(0,1.2fr)_minmax(0,1.6fr)_minmax(0,1.1fr)_minmax(0,1.4fr)] px-4 py-3 border-b border-slate-100 last:border-b-0 md:items-center">
                <div role="cell" class="font-medium break-words" data-trust="cert-title">{{ c.title }}</div>
                <div role="cell" class="text-sm text-slate-600" data-trust="cert-type">{{ certTypeLabel(c.link_type) }}</div>
                <div role="cell" class="text-sm text-slate-600 min-w-0 break-words">
                  <div v-if="c.issuer" data-trust="cert-issuer">{{ c.issuer }}</div>
                  <div v-if="c.valid_until" class="text-xs text-slate-500" data-trust="cert-valid-until">{{ $t('trust.public.certifications.valid_until', { date: fmtDay(c.valid_until) }) }}</div>
                </div>
                <div role="cell">
                  <span v-if="c.state" class="inline-block text-xs font-medium px-2 py-0.5 rounded-full" :class="certStateClass(c.state)" data-trust="cert-state">{{ certStateLabel(c.state) }}</span>
                </div>
                <div role="cell" class="text-sm min-w-0 break-words">
                  <template v-if="mayRead(c) && c.source === 'file'">
                    <button v-if="source && source.certificationFile" type="button" class="font-medium trust-brand-text hover:underline" data-trust="cert-download" @click="downloadCert(c)">{{ $t('trust.public.certifications.action_download') }}</button>
                    <a v-else :href="certFileHref(c)" download class="font-medium trust-brand-text hover:underline" data-trust="cert-download" @click="downloadGated($event, c)">{{ $t('trust.public.certifications.action_download') }}</a>
                  </template>
                  <a v-else-if="mayRead(c) && c.source === 'link' && safeHref(c.url)" :href="safeHref(c.url)" target="_blank" rel="noopener noreferrer" class="font-medium trust-brand-text hover:underline" data-trust="cert-view">{{ $t('trust.public.certifications.action_view_at', { host: hostOf(c.url) }) }}</a>
                  <button v-else-if="needsSignIn(c)" type="button" class="font-medium trust-brand-text hover:underline disabled:opacity-70 disabled:no-underline disabled:cursor-default" data-trust="cert-sign-in" :disabled="!visitorFeatures" @click="openSignIn">{{ signInLabel }}</button>
                  <button v-else-if="needsNDA(c)" type="button" class="font-medium trust-brand-text hover:underline" data-trust="cert-accept-nda" @click="openNDA">{{ $t('trust.public.action_accept_nda') }}</button>
                  <span v-else-if="ndaLocked(c)" class="text-slate-500" data-trust="cert-nda-unavailable">{{ $t('trust.public.action_nda_unavailable') }}</span>
                  <span v-else-if="canAskAccess(c)" class="flex flex-col items-start gap-0.5" data-trust="request-cell">
                    <span v-if="requestNote(c)" class="text-slate-600" data-trust="request-state" :data-trust-state="reqStatus(c)">{{ requestNote(c) }}</span>
                    <button v-if="reqStatus(c) !== 'pending'" type="button" class="font-medium trust-brand-text hover:underline" data-trust="request-access" @click="openRequest(c)">{{ requestLabel(c) }}</button>
                  </span>
                  <a v-else-if="isEmail(ov.security_contact)" :href="'mailto:' + ov.security_contact" class="font-medium trust-brand-text hover:underline" data-trust="contact">{{ $t('trust.public.action_contact', { contact: ov.security_contact }) }}</a>
                  <span v-else-if="ov.security_contact" class="text-slate-700" data-trust="contact">{{ $t('trust.public.action_contact', { contact: ov.security_contact }) }}</span>
                  <span v-else class="text-slate-500" data-trust="on-request">{{ $t('trust.public.action_on_request') }}</span>
                  <span v-if="grantNote(c)" class="block text-xs text-slate-500" data-trust="grant-note">{{ grantNote(c) }}</span>
                </div>
              </div>
            </div>
          </section>

          <section v-if="documents.length" data-trust="documents">
            <h2 class="text-lg font-semibold">{{ $t('trust.public.documents') }}</h2>

            <div class="mt-3 flex flex-wrap gap-2" role="group" :aria-label="$t('trust.public.filter_label')">
              <button v-for="f in filters" :key="f.key" type="button" :aria-pressed="filter === f.key"
                class="px-3 py-1 rounded-full text-sm border transition-colors"
                :class="filter === f.key ? 'text-white border-transparent trust-fill' : 'bg-white text-slate-700 border-slate-300 hover:border-slate-400'"
                :data-trust-filter="f.key" @click="filter = f.key">
                {{ f.label }}
              </button>
            </div>

            <div class="mt-4 bg-white border border-slate-200 rounded-xl overflow-hidden" role="table">
              <div class="hidden md:grid md:grid-cols-[minmax(0,2fr)_minmax(0,1.4fr)_minmax(0,1.2fr)_minmax(0,1.4fr)] gap-4 px-4 py-2 text-xs font-medium uppercase tracking-wide text-slate-500 border-b border-slate-200 bg-slate-50" role="row">
                <div role="columnheader">{{ $t('trust.public.col_document') }}</div>
                <div role="columnheader">{{ $t('trust.public.col_version') }}</div>
                <div role="columnheader">{{ $t('trust.public.col_access') }}</div>
                <div role="columnheader">{{ $t('trust.public.col_action') }}</div>
              </div>
              <p v-if="!visibleDocuments.length" class="px-4 py-6 text-sm text-slate-500">{{ $t('trust.public.empty_filter') }}</p>
              <div v-for="d in visibleDocuments" :key="d.id" role="row" data-trust="row"
                class="grid gap-1 md:gap-4 md:grid-cols-[minmax(0,2fr)_minmax(0,1.4fr)_minmax(0,1.2fr)_minmax(0,1.4fr)] px-4 py-3 border-b border-slate-100 last:border-b-0 md:items-center">
                <div role="cell" class="font-medium break-words">{{ d.title }}</div>
                <div role="cell" class="text-sm text-slate-600 min-w-0">
                  <span v-if="d.version">v{{ d.version }}</span>
                  <code v-if="d.content_hash" class="ml-2 text-xs text-slate-500" :title="d.content_hash">{{ shortHash(d.content_hash) }}</code>
                </div>
                <div role="cell" class="text-sm text-slate-700 flex items-center gap-1.5">
                  <svg v-if="d.access_level === 'public'" class="w-4 h-4 shrink-0" aria-hidden="true" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="9" /><path d="M3 12h18M12 3a14 14 0 0 1 0 18M12 3a14 14 0 0 0 0 18" /></svg>
                  <svg v-else-if="d.access_level === 'gated'" class="w-4 h-4 shrink-0" aria-hidden="true" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="5" y="11" width="14" height="9" rx="2" /><path d="M8 11V8a4 4 0 0 1 8 0v3" /></svg>
                  <svg v-else class="w-4 h-4 shrink-0" aria-hidden="true" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="8" cy="15" r="4" /><path d="M11 12l9-9M16 7l3 3" /></svg>
                  <span>{{ accessLabel(d.access_level) }}</span>
                </div>
                <div role="cell" class="text-sm min-w-0 break-words">
                  <a v-if="mayRead(d)" :href="basePath + '/documents/' + d.id" class="font-medium trust-brand-text hover:underline" data-trust="view"
                    @click="go($event, basePath + '/documents/' + d.id)">{{ $t('trust.public.action_view') }}</a>
                  <button v-else-if="needsSignIn(d)" type="button" class="font-medium trust-brand-text hover:underline disabled:opacity-70 disabled:no-underline disabled:cursor-default" data-trust="sign-in-to-view" :disabled="!visitorFeatures" @click="openSignIn">{{ signInLabel }}</button>
                  <button v-else-if="needsNDA(d)" type="button" class="font-medium trust-brand-text hover:underline" data-trust="accept-nda" @click="openNDA">{{ $t('trust.public.action_accept_nda') }}</button>
                  <span v-else-if="ndaLocked(d)" class="text-slate-500" data-trust="nda-unavailable">{{ $t('trust.public.action_nda_unavailable') }}</span>
                  <span v-else-if="canAskAccess(d)" class="flex flex-col items-start gap-0.5" data-trust="request-cell">
                    <span v-if="requestNote(d)" class="text-slate-600" data-trust="request-state" :data-trust-state="reqStatus(d)">{{ requestNote(d) }}</span>
                    <button v-if="reqStatus(d) !== 'pending'" type="button" class="font-medium trust-brand-text hover:underline" data-trust="request-access" @click="openRequest(d)">{{ requestLabel(d) }}</button>
                  </span>
                  <a v-else-if="isEmail(ov.security_contact)" :href="'mailto:' + ov.security_contact" class="font-medium trust-brand-text hover:underline" data-trust="contact">{{ $t('trust.public.action_contact', { contact: ov.security_contact }) }}</a>
                  <span v-else-if="ov.security_contact" class="text-slate-700" data-trust="contact">{{ $t('trust.public.action_contact', { contact: ov.security_contact }) }}</span>
                  <span v-else class="text-slate-500" data-trust="on-request">{{ $t('trust.public.action_on_request') }}</span>
                  <span v-if="grantNote(d)" class="block text-xs text-slate-500" data-trust="grant-note">{{ grantNote(d) }}</span>
                </div>
              </div>
            </div>
            <p class="mt-3 text-xs text-slate-500">{{ $t('trust.public.hash_note') }}</p>
          </section>

          <section v-if="subprocessors.length" data-trust="subprocessors">
            <h2 class="text-lg font-semibold">{{ $t('trust.public.subprocessors.heading') }}</h2>
            <p v-if="ov.subprocessors_changed_at" class="mt-1 text-xs text-slate-500" data-trust="subprocessors-updated">{{ $t('trust.public.subprocessors.updated', { date: fmtDate(ov.subprocessors_changed_at) }) }}</p>
            <div class="mt-4 bg-white border border-slate-200 rounded-xl overflow-hidden" role="table">
              <div class="hidden md:grid md:grid-cols-[minmax(0,1.5fr)_minmax(0,2fr)_minmax(0,1.3fr)_minmax(0,2fr)] gap-4 px-4 py-2 text-xs font-medium uppercase tracking-wide text-slate-500 border-b border-slate-200 bg-slate-50" role="row">
                <div role="columnheader">{{ $t('trust.public.subprocessors.col_name') }}</div>
                <div role="columnheader">{{ $t('trust.public.subprocessors.col_purpose') }}</div>
                <div role="columnheader">{{ $t('trust.public.subprocessors.col_location') }}</div>
                <div role="columnheader">{{ $t('trust.public.subprocessors.col_data') }}</div>
              </div>
              <div v-for="sp in subprocessors" :key="sp.id" role="row" data-trust="subprocessor-row"
                class="grid gap-2 md:gap-4 md:grid-cols-[minmax(0,1.5fr)_minmax(0,2fr)_minmax(0,1.3fr)_minmax(0,2fr)] px-4 py-3 border-b border-slate-100 last:border-b-0">
                <div role="cell" class="font-medium break-words" data-trust="sp-name">{{ sp.name }}</div>
                <div role="cell" class="text-sm text-slate-600 break-words">
                  <span class="md:hidden block text-[11px] uppercase tracking-wide text-slate-400">{{ $t('trust.public.subprocessors.col_purpose') }}</span>
                  <span data-trust="sp-purpose">{{ sp.purpose || '\u2014' }}</span>
                </div>
                <div role="cell" class="text-sm text-slate-600 break-words">
                  <span class="md:hidden block text-[11px] uppercase tracking-wide text-slate-400">{{ $t('trust.public.subprocessors.col_location') }}</span>
                  <span data-trust="sp-location">{{ sp.location || '\u2014' }}</span>
                </div>
                <div role="cell" class="text-sm text-slate-600 break-words">
                  <span class="md:hidden block text-[11px] uppercase tracking-wide text-slate-400">{{ $t('trust.public.subprocessors.col_data') }}</span>
                  <span data-trust="sp-data">{{ sp.data_categories || '\u2014' }}</span>
                </div>
              </div>
            </div>
          </section>

          <section v-for="f in faqs" :key="f.id" data-trust="faq">
            <h2 class="text-lg font-semibold break-words" data-trust="faq-title">{{ f.title }}</h2>
            <div class="mt-4 bg-white border border-slate-200 rounded-xl divide-y divide-slate-100">
              <details v-for="(e, i) in f.entries" :key="i" class="group px-4 py-3" data-trust="faq-entry">
                <summary class="cursor-pointer font-medium break-words" data-trust="faq-question">{{ e.question }}</summary>
                <div class="trust-prose mt-2 text-sm" data-trust="faq-answer" @click="onContentClick" v-html="sanitize(e.html)"></div>
              </details>
            </div>
          </section>

          <section v-for="u in updateLists" :key="u.id" data-trust="updates">
            <h2 class="text-lg font-semibold break-words" data-trust="updates-title">{{ u.title }}</h2>
            <ol class="mt-4 space-y-4">
              <li v-for="(n, i) in shownNotices(u)" :key="i" class="bg-white border border-slate-200 rounded-xl px-5 py-4" data-trust="notice">
                <div class="flex flex-wrap items-baseline gap-x-3">
                  <time class="text-xs font-medium text-slate-500" :datetime="n.date" data-trust="notice-date">{{ fmtDay(n.date) }}</time>
                  <h3 class="font-medium break-words" data-trust="notice-title">{{ n.title }}</h3>
                </div>
                <div class="trust-prose mt-2 text-sm" data-trust="notice-body" @click="onContentClick" v-html="sanitize(n.html)"></div>
              </li>
            </ol>
            <button v-if="u.notices.length > UPDATES_SHOWN" type="button" class="mt-3 text-sm font-medium trust-brand-text hover:underline" data-trust="updates-toggle"
              :aria-expanded="allUpdates" @click="allUpdates = !allUpdates">
              {{ allUpdates ? $t('trust.public.updates.show_fewer') : $t('trust.public.updates.show_all') }}
            </button>
          </section>

          <!-- What this visitor asked for and where each item stands. -->
          <section v-if="visitor && myRequests.length" data-trust="my-requests">
            <h2 class="text-lg font-semibold">{{ $t('trust.public.requests_heading') }}</h2>
            <ul class="mt-4 space-y-3">
              <li v-for="r in myRequests" :key="r.id" class="bg-white border border-slate-200 rounded-xl px-4 py-3" data-trust="my-request">
                <div class="text-xs text-slate-500" data-trust="my-request-date">{{ $t('trust.public.requests_sent_on', { date: fmtDate(r.created_at) }) }} &middot; {{ reasonLabel(r.reason) }}</div> <!-- i18n-ignore: separator entity, not copy -->
                <ul class="mt-2 space-y-1">
                  <li v-for="(it, i) in r.items" :key="i" class="flex flex-wrap items-baseline justify-between gap-x-4 text-sm" data-trust="my-request-item" :data-trust-state="effectiveStatus(it)">
                    <span class="font-medium break-words min-w-0">{{ it.title }}</span>
                    <span class="text-slate-600">{{ itemStatusText(it) }}</span>
                  </li>
                </ul>
              </li>
            </ul>
          </section>
        </template>
      </main>

      <!-- The NDA panel: a signed-in visitor reads the current version and accepts
           it. Never in the manager's preview. -->
      <div v-if="ndaOpen" class="fixed inset-0 z-50 flex items-start justify-center px-4 py-8 overflow-y-auto" data-trust="nda-panel">
        <div class="fixed inset-0 bg-slate-900/50" @click="closeNDA" />
        <div class="relative bg-white text-slate-900 border border-slate-200 rounded-2xl shadow-2xl w-full max-w-2xl p-6 space-y-4" role="dialog" aria-modal="true" :aria-label="$t('trust.public.nda_heading')">
          <p v-if="ndaLoading" class="text-sm text-slate-500" data-trust="nda-loading">{{ $t('trust.public.nda_loading') }}</p>
          <p v-else-if="!ndaDoc" class="text-sm text-red-700" role="alert" data-trust="nda-load-error">{{ $t('trust.public.nda_load_error') }}</p>
          <template v-else>
            <div>
              <h2 class="text-xl font-semibold" data-trust="nda-title">{{ ndaDoc.title }}</h2>
              <p class="mt-1 text-sm text-slate-600" data-trust="nda-version">{{ $t('trust.public.doc_version', { version: ndaDoc.version }) }}</p>
            </div>
            <p v-if="ndaChanged" class="text-sm text-amber-800 bg-amber-50 border border-amber-200 rounded-lg px-3 py-2" role="alert" data-trust="nda-changed">{{ $t('trust.public.nda_changed') }}</p>
            <div class="trust-prose max-h-[50vh] overflow-y-auto border border-slate-200 rounded-lg px-4 py-2" data-trust="nda-body" @click="onNdaClick" v-html="ndaHtml"></div>
            <label class="flex items-start gap-2 text-sm">
              <input v-model="ndaAccepted" type="checkbox" class="mt-0.5" data-trust="nda-check" />
              <span>{{ ndaDoc.company ? $t('trust.public.nda_accept_label', { company: ndaDoc.company }) : $t('trust.public.nda_accept_label_plain') }}</span>
            </label>
            <p v-if="ndaError" class="text-sm text-red-700" role="alert" data-trust="nda-error">{{ ndaError }}</p>
          </template>
          <div class="flex items-center gap-2">
            <button v-if="ndaDoc && !ndaLoading" type="button" class="px-4 py-2 rounded-lg text-sm font-medium text-white hover:opacity-90 trust-fill disabled:opacity-60" data-trust="nda-accept" :disabled="!ndaAccepted || ndaSending" @click="acceptNDA">
              {{ ndaSending ? $t('trust.public.nda_accepting') : $t('trust.public.nda_accept') }}
            </button>
            <button type="button" class="px-3 py-2 rounded-lg text-sm text-slate-700 hover:bg-slate-100" data-trust="nda-cancel" @click="closeNDA">{{ $t('trust.public.nda_cancel') }}</button>
          </div>
        </div>
      </div>

      <!-- The access request panel: which restricted items, why, and (when nobody
           is signed in) who is asking. Never in the manager's preview. -->
      <div v-if="reqOpen" class="fixed inset-0 z-50 flex items-start justify-center px-4 py-8 overflow-y-auto" data-trust="request-panel" @keydown.esc="closeRequest">
        <div class="fixed inset-0 bg-slate-900/50" @click="closeRequest" />
        <div class="relative bg-white text-slate-900 border border-slate-200 rounded-2xl shadow-2xl w-full max-w-lg p-6 space-y-4" role="dialog" aria-modal="true" :aria-label="$t('trust.public.request_heading')">
          <template v-if="reqSent">
            <h2 class="text-xl font-semibold">{{ $t('trust.public.request_heading') }}</h2>
            <p class="text-sm text-slate-700" role="status" data-trust="request-sent">{{ $t('trust.public.request_sent', { email: reqEmail.trim() }) }}</p>
            <div>
              <button type="button" class="px-4 py-2 rounded-lg text-sm font-medium text-white hover:opacity-90 trust-fill" data-trust="request-close" @click="closeRequest">{{ $t('trust.public.request_close') }}</button>
            </div>
          </template>
          <form v-else novalidate class="space-y-4" data-trust="request-form" @submit.prevent="sendRequest">
            <div>
              <h2 class="text-xl font-semibold">{{ $t('trust.public.request_heading') }}</h2>
              <p class="mt-1 text-sm text-slate-600">{{ $t('trust.public.request_intro') }}</p>
            </div>
            <fieldset>
              <legend class="text-sm font-medium text-slate-700">{{ $t('trust.public.request_items_label') }}</legend>
              <div class="mt-1 space-y-1 max-h-48 overflow-y-auto">
                <label v-for="it in restrictedItems" :key="it.id" class="flex items-start gap-2 text-sm" data-trust="request-item">
                  <input v-model="reqItems" type="checkbox" :value="it.id" class="mt-0.5" :disabled="isTaken(it)" :data-trust-item="it.id" />
                  <span class="min-w-0 break-words">{{ it.title }}<span v-if="isTaken(it)" class="text-slate-500"> ({{ takenLabel(it) }})</span></span>
                </label>
              </div>
            </fieldset>
            <div>
              <label for="trust-request-reason" class="block text-sm font-medium text-slate-700">{{ $t('trust.public.request_reason_label') }}</label>
              <select id="trust-request-reason" v-model="reqReason" required class="mt-1 w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm text-slate-900" data-trust="request-reason">
                <option value="">{{ $t('trust.public.request_reason_choose') }}</option>
                <option v-for="r in REASONS" :key="r" :value="r">{{ reasonLabel(r) }}</option>
              </select>
            </div>
            <div>
              <label for="trust-request-message" class="block text-sm font-medium text-slate-700">{{ $t('trust.public.request_message_label') }}</label>
              <textarea id="trust-request-message" v-model="reqMessage" rows="3" maxlength="2000" class="mt-1 w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm text-slate-900" data-trust="request-message"></textarea>
              <p class="text-xs text-slate-500 text-right" data-trust="request-count">{{ $t('trust.public.request_message_count', { count: reqMessage.length }) }}</p>
            </div>
            <template v-if="!visitor">
              <div>
                <label for="trust-request-email" class="block text-sm font-medium text-slate-700">{{ $t('trust.public.sign_in_email') }}</label>
                <input id="trust-request-email" v-model="reqEmail" type="email" autocomplete="email" required maxlength="320" class="mt-1 w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm text-slate-900" data-trust="request-email" />
              </div>
              <div>
                <label for="trust-request-name" class="block text-sm font-medium text-slate-700">{{ $t('trust.signin.name_label') }}</label>
                <input id="trust-request-name" v-model="reqName" type="text" autocomplete="name" required maxlength="200" class="mt-1 w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm text-slate-900" data-trust="request-name" />
              </div>
              <div>
                <label for="trust-request-company" class="block text-sm font-medium text-slate-700">{{ $t('trust.signin.company_label') }}</label>
                <input id="trust-request-company" v-model="reqCompany" type="text" autocomplete="organization" required maxlength="200" class="mt-1 w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm text-slate-900" data-trust="request-company" />
              </div>
              <p v-if="privacyUrl" class="text-xs text-slate-500">
                <a :href="privacyUrl" target="_blank" rel="noopener noreferrer" class="underline hover:text-slate-700">{{ $t('trust.public.sign_in_privacy') }}</a>
              </p>
            </template>
            <p v-if="reqError" class="text-sm text-red-700" role="alert" data-trust="request-error">{{ reqError }}</p>
            <p v-if="reqContactFallback && ov.security_contact" class="text-sm text-slate-700" data-trust="request-contact">{{ $t('trust.public.action_contact', { contact: ov.security_contact }) }}</p>
            <div class="flex items-center gap-2">
              <button type="submit" class="px-4 py-2 rounded-lg text-sm font-medium text-white hover:opacity-90 trust-fill disabled:opacity-60" data-trust="request-submit" :disabled="reqSending">
                {{ reqSending ? $t('trust.public.request_sending') : $t('trust.public.request_submit') }}
              </button>
              <button type="button" class="px-3 py-2 rounded-lg text-sm text-slate-700 hover:bg-slate-100" data-trust="request-cancel" @click="closeRequest">{{ $t('trust.public.request_cancel') }}</button>
            </div>
          </form>
        </div>
      </div>

      <footer class="border-t border-slate-200 bg-white">
        <div class="max-w-4xl mx-auto px-4 py-4 flex items-center justify-between gap-3 text-xs text-slate-500">
          <LocalePicker :persist="false" compact light />
          <a v-if="ov.show_powered_by" href="https://isms.sh" target="_blank" rel="noopener" class="hover:text-slate-700" data-trust="powered-by">{{ $t('trust.public.powered_by') }}</a>
        </div>
      </footer>
    </template>
  </div>
</template>

<script setup>
import { computed, onBeforeUnmount, onMounted, ref, watch, watchEffect } from 'vue'
import DOMPurify from 'dompurify'
import '../utils/removeCommentNodes.js'
import api, { getApiToken } from '../api.js'
import { i18n, t } from '../i18n.js'
import { applyConfigLocales } from '../composables/useLocale.js'
import { applyBrandColor } from '../utils/brandColor.js'
import { compareTrustItems } from '../utils/trustOrder.js'
import { enumLabel } from '../composables/useEnumLabel.js'
import { saveBlob } from '../utils/saveBlob.js'
import { formatDayUTC, hostOf, safeHref } from '../utils/trustCertifications.js'
import { takeTrustRequestNotice } from '../utils/trustRequestNotice.js'
import LocalePicker from './LocalePicker.vue'

const props = defineProps({
  slug: { type: String, default: '' },
  // Where this page lives (/acme/trust, or /trust on a tenant host).
  basePath: { type: String, required: true },
  // The page itself, where the back link goes; defaults to basePath (on a trust
  // domain basePath is '' and this is '/').
  rootPath: { type: String, default: null },
  // The public id of the document page to show, when on one.
  docId: { type: String, default: '' },
  // Where the data comes from: {overview(), items(), document(id)}. The default
  // is the anonymous trust API; the manager's preview passes authenticated
  // loaders for the very same answers, plus certificationFile(itemId), which
  // returns { blob, filename } through the session.
  source: { type: Object, default: null },
})
const root = computed(() => props.rootPath ?? props.basePath)
// Navigation is the parent's job: the component renders real hrefs and hands a
// plain click up, so it needs no router to be mounted.
const emit = defineEmits(['navigate'])

const state = ref('loading') // loading | ready | unavailable | error
const ov = ref({})
const items = ref([])
const logoFailed = ref(false)
const filter = ref('all')
const hasSession = ref(false)

// Visitor sign-in (#524). Only the anonymous page has it: the manager's preview
// (a data source is given) is the anonymous view and never asks who is signed in.
const visitorFeatures = computed(() => !props.source)
const visitor = ref(null)
// Where the visitor stands with the organization's NDA (#525): {status: none |
// required | accepted | skipped | unavailable, ...}; null while signed out.
const nda = ref(null)
// Whether the anonymous sign-in affordances are shown. In the manager's preview
// they are shown too, because that is what visitors see, but inert: disabled, no
// form, and no visitor request (signInAvailable below is what makes requests).
const signInShown = computed(() => !!ov.value.visitor_sign_in)
const signInAvailable = computed(() => visitorFeatures.value && signInShown.value)
const formOpen = ref(false)
const email = ref('')
const sendState = ref('idle') // idle | sending | sent | error
const sendError = ref('')
const signingOut = ref(false)
const sendLabel = computed(() => t(sendState.value === 'sending' ? 'trust.public.sign_in_sending' : 'trust.public.sign_in_submit'))
// Only an http(s) link is rendered from the organization's setting.
const privacyUrl = computed(() => (/^https?:\/\//i.test(ov.value.privacy_notice_url || '') ? ov.value.privacy_notice_url : ''))

// The same rule as the server's (documents and certifications): public for
// everyone, gated for a signed-in visitor who has met the NDA step (no NDA set,
// accepted, or on the skip list). An NDA that is set but unavailable locks gated
// items for every visitor.
const ndaRequired = computed(() => !!ov.value.nda_required)
const ndaStatus = computed(() => (visitor.value ? (nda.value && nda.value.status) || 'none' : ''))
const NDA_OPEN = ['none', 'accepted', 'skipped']
// A restricted item reads like a gated one, but only for a visitor whose request
// for that very item was approved and has not ended.
const granted = (d) => d.access_level === 'restricted' && !!visitor.value && reqStatus(d) === 'approved'
const mayRead = (d) => d.access_level === 'public'
  || (d.access_level === 'gated' && !!visitor.value && NDA_OPEN.includes(ndaStatus.value))
  || (granted(d) && NDA_OPEN.includes(ndaStatus.value))
const needsSignIn = (d) => d.access_level === 'gated' && !visitor.value && signInShown.value
const needsNDA = (d) => (d.access_level === 'gated' || granted(d)) && visitorFeatures.value && ndaStatus.value === 'required'
const ndaLocked = (d) => (d.access_level === 'gated' || granted(d)) && visitorFeatures.value && ndaStatus.value === 'unavailable'
const ndaUnavailableNote = computed(() => visitorFeatures.value && ndaStatus.value === 'unavailable' && items.value.some((i) => i.access_level === 'gated'))
const signInLabel = computed(() => t(ndaRequired.value ? 'trust.public.action_sign_in_nda' : 'trust.public.action_sign_in'))

// Access requests for restricted items. The request flow needs the same things
// as sign-in (mail on the server), so where sign-in is not available the contact
// text stays.
const REASONS = ['existing_customer', 'prospective_customer', 'auditor', 'other']
const reasonLabel = (r) => (REASONS.includes(r) ? t(`trust.public.request_reason_${r}`) : r)
const myRequests = ref([])
const notice = ref(null)
const canAskAccess = (d) => d.access_level === 'restricted' && signInAvailable.value

// The state of one item for this visitor, from their requests (newest first): an
// active grant wins, then a request waiting for a decision, else the latest
// outcome. A grant whose end instant has passed reads as expired even before the
// server says so.
const nowSec = () => Math.floor(Date.now() / 1000)
function effectiveStatus(it) {
  if (it.status === 'approved' && it.expires_at != null && it.expires_at <= nowSec()) return 'expired'
  return it.status
}
const itemStates = computed(() => {
  const best = new Map()
  const rank = { approved: 3, pending: 2 }
  for (const r of myRequests.value) {
    for (const it of r.items || []) {
      if (!it.item_id) continue
      const st = effectiveStatus(it)
      const cur = best.get(it.item_id)
      if (!cur || (rank[st] || 0) > (rank[cur.status] || 0)) best.set(it.item_id, { status: st, expires_at: it.expires_at })
    }
  }
  return best
})
const reqStatus = (d) => (visitor.value && itemStates.value.get(d.id)?.status) || ''
const isTaken = (d) => ['pending', 'approved'].includes(reqStatus(d))
const takenLabel = (d) => t(reqStatus(d) === 'approved' ? 'trust.public.request_item_granted' : 'trust.public.request_item_pending')
// The last day of a grant: the server's end instant is 00:00 UTC of the day after.
const fmtUntil = (end) => fmtDaySec(end - 86400)
function fmtDaySec(sec) {
  try {
    return new Intl.DateTimeFormat(i18n.global.locale.value, { dateStyle: 'medium', timeZone: 'UTC' }).format(new Date(sec * 1000))
  } catch {
    return new Date(sec * 1000).toISOString().slice(0, 10)
  }
}
function requestNote(d) {
  const st = reqStatus(d)
  if (st === 'pending') return t('trust.public.request_pending')
  if (st === 'denied') return t('trust.public.request_denied')
  if (st) return t('trust.public.request_not_available')
  return ''
}
const requestLabel = (d) => t(reqStatus(d) ? 'trust.public.request_again' : 'trust.public.request_access')
function grantNote(d) {
  if (!granted(d)) return ''
  const e = itemStates.value.get(d.id).expires_at
  return e == null ? t('trust.public.grant_no_end') : t('trust.public.grant_until', { date: fmtUntil(e) })
}
// What each item of "Your requests" says.
function itemStatusText(it) {
  const st = effectiveStatus(it)
  if (st === 'approved') return it.expires_at == null ? t('trust.public.grant_no_end') : t('trust.public.grant_until', { date: fmtUntil(it.expires_at) })
  return t(`trust.public.request_status_${st}`)
}

async function loadMyRequests() {
  try {
    const r = await api.trustRequests(props.slug)
    myRequests.value = Array.isArray(r) ? r : (r && r.requests) || []
  } catch {
    myRequests.value = []
  }
}

const NOTICE_KEYS = ['created', 'merged', 'already_granted', 'limit', 'not_requestable']
function setNotice(kind) {
  notice.value = NOTICE_KEYS.includes(kind) ? { kind, text: t(`trust.public.notice_${kind}`) } : null
}

// The request panel.
const reqOpen = ref(false)
const reqItems = ref([])
const reqReason = ref('')
const reqMessage = ref('')
const reqEmail = ref('')
const reqName = ref('')
const reqCompany = ref('')
const reqSending = ref(false)
const reqSent = ref(false)
const reqError = ref('')
const reqContactFallback = ref(false)
const restrictedItems = computed(() => items.value.filter((i) => i.access_level === 'restricted' && (i.kind === 'document' || i.kind === 'certification')).sort(compareTrustItems))

function openRequest(d) {
  if (!signInAvailable.value) return
  reqItems.value = [d.id]
  reqReason.value = ''
  reqMessage.value = ''
  reqSent.value = false
  reqError.value = ''
  reqContactFallback.value = false
  reqOpen.value = true
}
function closeRequest() {
  reqOpen.value = false
}

async function sendRequest() {
  if (reqSending.value) return
  reqError.value = ''
  reqContactFallback.value = false
  const ids = reqItems.value.filter((id) => restrictedItems.value.some((i) => i.id === id && !isTaken(i)))
  if (!ids.length) { reqError.value = t('trust.public.request_error_items'); return }
  if (!reqReason.value) { reqError.value = t('trust.public.request_error_reason'); return }
  const body = { reason: reqReason.value, message: reqMessage.value.trim(), items: ids }
  if (!visitor.value) {
    body.email = reqEmail.value.trim()
    body.name = reqName.value.trim()
    body.company = reqCompany.value.trim()
    if (!body.email || !body.name || !body.company) { reqError.value = t('trust.public.request_error_fields'); return }
  }
  reqSending.value = true
  try {
    const r = await api.trustRequestAccess(props.slug, body)
    if (visitor.value) {
      reqOpen.value = false
      setNotice(r && r.status)
      await loadMyRequests()
    } else {
      reqSent.value = true
    }
  } catch (err) {
    if (err && err.code === 'trust_request_limit') reqError.value = t('trust.public.request_limit', { count: (err.params && err.params.count) || 0 })
    else if (err && err.code === 'trust_request_item_not_requestable') {
      reqError.value = t('trust.public.request_not_requestable')
      await reloadItems()
      reqItems.value = reqItems.value.filter((id) => restrictedItems.value.some((i) => i.id === id))
    } else if (err && err.code === 'trust_email_domain_blocked') reqError.value = t('common.error.trust_email_domain_blocked', { value: (err.params && err.params.value) || '' })
    else if (err && (err.status === 503 || err.code === 'trust_sign_in_unavailable')) { reqError.value = t('trust.public.request_unavailable'); reqContactFallback.value = true }
    else if (err && err.status === 429) reqError.value = t('trust.public.sign_in_rate_limited')
    else if (err && err.status === 400) reqError.value = t('trust.public.request_error_invalid')
    else reqError.value = t('trust.public.request_error')
  } finally {
    reqSending.value = false
  }
}

// The click-through NDA panel.
const ndaOpen = ref(false)
const ndaDoc = ref(null)
const ndaLoading = ref(false)
const ndaAccepted = ref(false)
const ndaSending = ref(false)
const ndaError = ref('')
const ndaChanged = ref(false)
let ndaAutoOpened = false
const ndaHtml = computed(() => (ndaDoc.value ? sanitize(ndaDoc.value.html) : ''))

async function openNDA() {
  if (!visitorFeatures.value) return
  ndaOpen.value = true
  ndaAccepted.value = false
  ndaError.value = ''
  ndaChanged.value = false
  ndaDoc.value = null
  ndaLoading.value = true
  try {
    ndaDoc.value = await api.trustNDA(props.slug)
  } catch (err) {
    // A 404 means the session ended, or the NDA is gone: ask again and let the
    // page show where the visitor stands now.
    if (err && err.status === 404) {
      await loadVisitor()
      await reloadItems()
      if (ndaStatus.value !== 'required') ndaOpen.value = false
    }
  } finally {
    ndaLoading.value = false
  }
}

function closeNDA() {
  ndaOpen.value = false
}

async function acceptNDA() {
  if (!ndaAccepted.value || ndaSending.value || !ndaDoc.value) return
  ndaSending.value = true
  ndaError.value = ''
  try {
    const r = await api.trustNDAAccept(props.slug, ndaDoc.value.content_hash)
    visitor.value = r.visitor || null
    nda.value = r.nda || null
    ndaOpen.value = false
    await reloadItems()
    if (props.docId && state.value === 'ready') await loadDocument()
  } catch (err) {
    if (err && err.status === 409 && err.body && err.body.nda) {
      // A newer version was approved while the text was open: show it and ask again.
      ndaDoc.value = err.body.nda
      ndaAccepted.value = false
      ndaChanged.value = true
    } else if (err && err.status === 404) {
      await loadVisitor()
      await reloadItems()
      if (ndaStatus.value !== 'required') ndaOpen.value = false
    } else {
      ndaError.value = t('trust.public.nda_error')
    }
  } finally {
    ndaSending.value = false
  }
}

function openSignIn() {
  if (!visitorFeatures.value) return
  formOpen.value = true
  sendState.value = 'idle'
  sendError.value = ''
}

async function sendLink() {
  if (sendState.value === 'sending') return
  sendState.value = 'sending'
  sendError.value = ''
  try {
    await api.trustRequestLink(props.slug, email.value.trim())
    sendState.value = 'sent'
  } catch (err) {
    sendState.value = 'error'
    if (err && err.code === 'trust_email_domain_blocked') sendError.value = t('common.error.trust_email_domain_blocked', { value: (err.params && err.params.value) || '' })
    else if (err && err.status === 429) sendError.value = t('trust.public.sign_in_rate_limited')
    else if (err && (err.status === 503 || err.code === 'trust_sign_in_unavailable')) sendError.value = t('trust.public.sign_in_unavailable')
    else if (err && err.status === 400) sendError.value = t('trust.public.sign_in_invalid_email')
    else sendError.value = t('trust.public.sign_in_error')
  }
}

async function loadVisitor() {
  visitor.value = null
  nda.value = null
  if (!signInAvailable.value) return
  try {
    const r = await api.trustVisitor(props.slug)
    visitor.value = r.visitor || null
    nda.value = visitor.value ? r.nda || null : null
  } catch {
    visitor.value = null
    nda.value = null
  }
  if (visitor.value) await loadMyRequests()
  else myRequests.value = []
}

async function signOut() {
  signingOut.value = true
  ndaOpen.value = false
  try {
    await api.trustSignOut(props.slug)
  } catch { /* the state is read again below either way */ }
  await loadVisitor()
  await reloadItems()
  signingOut.value = false
  if (state.value === 'ready') await loadDocument()
}

// The list carries a gated certification's file and link only for a signed-in
// visitor: read it again whenever the session ends, so they go with it.
async function reloadItems() {
  try {
    items.value = await loaders.value.items()
  } catch { /* the server no longer serves them either way */ }
}

// Asks the server whether the visitor shown is still signed in. When not, the
// page drops to the signed-out view (header and list). A failed check changes
// nothing.
async function visitorStillSignedIn(c) {
  let r
  try {
    r = await api.trustVisitor(props.slug)
  } catch {
    return true
  }
  if (!r.visitor) {
    visitor.value = null
    nda.value = null
    await reloadItems()
    return false
  }
  visitor.value = r.visitor
  nda.value = r.nda || null
  // A restricted item depends on a grant that a manager can revoke meanwhile.
  if (c.access_level === 'restricted') await loadMyRequests()
  if (mayRead(c)) return true
  // Still signed in but no longer allowed: a new NDA version was approved while
  // the page was open. Show the NDA panel, not the signed-out view.
  await reloadItems()
  if (ndaStatus.value === 'required') await openNDA()
  return false
}

// A gated file is served only while the visitor's session lasts, and the session
// can end while the page is open: a manager ends it or blocks the visitor, a
// sign-out in another tab, expiry. A plain click on a gated Download therefore
// checks first, and when nobody is signed in any more the row turns back into
// "Sign in to view" instead of the download failing. Public files, and modified
// clicks (new tab, save link), are left to the browser.
async function downloadGated(e, c) {
  if (c.access_level === 'public' || e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return
  e.preventDefault()
  if (!(await visitorStillSignedIn(c))) return
  const a = document.createElement('a')
  a.href = certFileHref(c)
  a.download = ''
  document.body.appendChild(a)
  a.click()
  a.remove()
}

const docState = ref('loading') // loading | ready | locked | missing | error
const doc = ref({})
const docHtml = ref('')

const loaders = computed(() => props.source || {
  overview: () => api.trustOverview(props.slug),
  items: () => api.trustItems(props.slug),
  document: (id) => api.trustDocument(props.slug, id),
})

const logoSrc = computed(() => `/branding/logo?org=${encodeURIComponent(props.slug)}`)

// Visitors never see anything but a trust API answer; the server's HTML is
// still sanitised here, because this is the last stop before v-html.
function sanitize(html) {
  const hook = (node) => {
    if (node.tagName === 'A' && node.getAttribute('href') && /^https?:/i.test(node.getAttribute('href'))) {
      node.setAttribute('target', '_blank')
      node.setAttribute('rel', 'noopener noreferrer')
    }
  }
  DOMPurify.addHook('afterSanitizeAttributes', hook)
  try {
    return DOMPurify.sanitize(html || '', { ADD_ATTR: ['data-trust-document'] })
  } finally {
    DOMPurify.removeHook('afterSanitizeAttributes', hook)
  }
}

const overviewHtml = computed(() => (ov.value.overview ? sanitize(ov.value.overview.html) : ''))
const hasOverview = computed(() => !!ov.value.overview && overviewHtml.value.trim() !== '')

const documents = computed(() =>
  items.value
    .filter((i) => i.kind === 'document')
    .sort(compareTrustItems),
)
const certifications = computed(() =>
  items.value
    .filter((i) => i.kind === 'certification')
    .sort(compareTrustItems),
)
const subprocessors = computed(() =>
  items.value
    .filter((i) => i.kind === 'subprocessor')
    .sort(compareTrustItems),
)
// Cards, the FAQ and updates (#523). Each row carries its parsed content and is
// present only when this viewer may read it; a row without its content (an older
// server) is never rendered. The order is the server's: sort_order, then title.
const cards = computed(() => items.value.filter((i) => i.kind === 'card' && Array.isArray(i.items)).sort(compareTrustItems))
const faqs = computed(() => items.value.filter((i) => i.kind === 'faq' && Array.isArray(i.entries)).sort(compareTrustItems))
const updateLists = computed(() => items.value.filter((i) => i.kind === 'update' && Array.isArray(i.notices)).sort(compareTrustItems))
const UPDATES_SHOWN = 5
const allUpdates = ref(false)
const shownNotices = (u) => (allUpdates.value ? u.notices : u.notices.slice(0, UPDATES_SHOWN))
const certStateLabel = (s) => t(s === 'expiring' ? 'trust.public.certifications.state_expiring' : 'trust.public.certifications.state_current')
const certStateClass = (s) => (s === 'expiring' ? 'bg-amber-100 text-amber-800' : 'bg-emerald-100 text-emerald-800')
const certTypeLabel = (v) => enumLabel('external_link_type', v)
const fmtDay = (d) => formatDayUTC(d, i18n.global.locale.value)
// The anonymous file route; a preview passes source.certificationFile instead
// and downloads with the session.
const certFileHref = (c) => `/api/v1/trust/${encodeURIComponent(props.slug)}/certifications/${encodeURIComponent(c.id)}/file`
async function downloadCert(c) {
  try {
    const { blob, filename } = await props.source.certificationFile(c.id)
    saveBlob(blob, filename || c.file_name)
  } catch {
    // The preview shows what a visitor gets; a failure here is the visitor's 404.
  }
}
const filterLevel = { public: 'public', gated: 'gated', restricted: 'restricted' }
const visibleDocuments = computed(() =>
  filter.value === 'all' ? documents.value : documents.value.filter((d) => d.access_level === filterLevel[filter.value]),
)
const filters = computed(() => {
  const have = (lvl) => documents.value.some((d) => d.access_level === lvl)
  return [
    { key: 'all', label: t('trust.public.filter_all') },
    have('public') && { key: 'public', label: t('trust.public.filter_public') },
    have('gated') && { key: 'gated', label: t(ndaRequired.value ? 'trust.public.filter_gated_nda' : 'trust.public.filter_gated') },
    have('restricted') && { key: 'restricted', label: t('trust.public.filter_restricted') },
  ].filter(Boolean)
})

function accessLabel(level) {
  return t(level === 'gated' && ndaRequired.value ? 'trust.public.access_gated_nda' : `trust.public.access_${level}`)
}
const isEmail = (v) => /^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(v || '')
const shortHash = (h) => (h || '').slice(0, 10)
function fmtDate(sec) {
  try {
    return new Intl.DateTimeFormat(i18n.global.locale.value, { dateStyle: 'medium' }).format(new Date(sec * 1000))
  } catch {
    return new Date(sec * 1000).toISOString().slice(0, 10)
  }
}

// Real links are handled in-app only for a plain left click; a modified or
// non-primary click (new tab, new window, download) is left to the browser.
function go(e, path) {
  if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return
  e.preventDefault()
  emit('navigate', path)
}

// A link inside server HTML to another published document has no href (the
// server cannot know the hosting mode): route it from here.
function onContentClick(e) {
  const a = e.target && e.target.closest ? e.target.closest('a[data-trust-document]') : null
  if (!a) return false
  e.preventDefault()
  emit('navigate', `${props.basePath}/documents/${a.getAttribute('data-trust-document')}`)
  return true
}
// A link in the NDA text that leaves for another document closes the panel, so it
// does not stay open over the page the visitor went to.
function onNdaClick(e) {
  if (onContentClick(e)) ndaOpen.value = false
}

const lockedItem = ref({})

async function loadDocument() {
  if (!props.docId) return
  const id = props.docId.toLowerCase()
  const it = documents.value.find((d) => d.id === id)
  if (!it) {
    docState.value = 'missing'
    return
  }
  if (!mayRead(it)) {
    lockedItem.value = it
    docState.value = 'locked'
    return
  }
  docState.value = 'loading'
  try {
    const d = await loaders.value.document(id)
    doc.value = d
    docHtml.value = sanitize(d.html)
    docState.value = 'ready'
  } catch (err) {
    // A 404 while we think a visitor is signed in may mean the session ended
    // (revoked, blocked, expired): ask again, and if they are signed out show the
    // locked state with its sign-in prompt, not "missing".
    // The same 404 also means a new NDA version was approved while the page was
    // open: then the visitor is still signed in and needs to accept it again.
    if (err && err.status === 404 && visitor.value && visitorFeatures.value) {
      await loadVisitor()
      if (!mayRead(it)) {
        lockedItem.value = it
        docState.value = 'locked'
        if (ndaStatus.value === 'required') await openNDA()
        return
      }
    }
    docState.value = err && err.status === 404 ? 'missing' : 'error'
  }
}

async function load() {
  if (!props.slug) {
    state.value = 'unavailable'
    return
  }
  state.value = 'loading'
  hasSession.value = !!getApiToken()
  try {
    const [o, list] = await Promise.all([
      loaders.value.overview(),
      loaders.value.items(),
    ])
    ov.value = o
    items.value = list
    // Brand first, so nothing flashes unbranded; then the language.
    applyBrandColor(o.branding_color)
    if (o.locales) await applyConfigLocales({ locales: o.locales, default_locale: o.default_locale })
    await loadVisitor()
    // The visitor came back through the link of an access request.
    const back = visitorFeatures.value ? takeTrustRequestNotice(props.slug) : ''
    if (back) setNotice(back)
    state.value = 'ready'
    if (typeof location !== 'undefined' && location.hash === '#sign-in' && signInAvailable.value && !visitor.value) openSignIn()
    await loadDocument()
    // Someone who just signed in and has not accepted the NDA is asked once.
    if (visitor.value && ndaStatus.value === 'required' && !ndaAutoOpened && !ndaOpen.value) {
      ndaAutoOpened = true
      await openNDA()
    }
  } catch (err) {
    state.value = err && err.status === 404 ? 'unavailable' : 'error'
  }
}

watch(() => props.docId, () => { if (state.value === 'ready') loadDocument() })
watch(() => props.slug, load)

// ---- global side effects, undone on unmount -------------------------------
// The page borrows the document title, the favicon, the page background and the
// brand colour variables from the app. Going back to the app must leave all of
// them as they were.
const BRAND_VARS = ['--brand-color', '--brand-text-color', '--brand-fill-color']
let saved = null
let createdFavicon = null

onMounted(() => {
  const root = document.documentElement.style
  const link = document.querySelector('link[rel~="icon"]')
  saved = {
    title: document.title,
    bodyBg: document.body.style.background,
    rootBg: root.background,
    brand: BRAND_VARS.map((n) => [n, root.getPropertyValue(n)]),
    link,
    href: link ? link.getAttribute('href') : null,
  }
  document.body.style.background = '#f8fafc'
  root.background = '#f8fafc'
  load()
})

watchEffect(() => {
  if (state.value !== 'ready' || !saved) return
  const name = ov.value.branding_name || ''
  document.title = ov.value.title || t('trust.public.page_title', { name })
  const href = `/branding/favicon.ico?org=${encodeURIComponent(props.slug)}`
  if (saved.link) saved.link.setAttribute('href', href)
  else if (!createdFavicon) {
    createdFavicon = document.createElement('link')
    createdFavicon.setAttribute('rel', 'icon')
    createdFavicon.setAttribute('href', href)
    document.head.appendChild(createdFavicon)
  }
})

onBeforeUnmount(() => {
  if (!saved) return
  const root = document.documentElement.style
  document.title = saved.title
  document.body.style.background = saved.bodyBg
  root.background = saved.rootBg
  for (const [name, value] of saved.brand) {
    if (value) root.setProperty(name, value)
    else root.removeProperty(name)
  }
  if (saved.link && saved.href !== null) saved.link.setAttribute('href', saved.href)
  if (createdFavicon) createdFavicon.remove()
  createdFavicon = null
})
</script>

<style scoped>
/* Brand colour on a LIGHT page. --brand-text-color is tuned to be read on the
   app's dark surface and would wash out here; --brand-fill-color is darkened
   until white text reaches 4.5:1, which also makes it readable text on white. */
.trust-brand-text {
  color: var(--brand-fill-color, #3472d8);
}
.trust-fill {
  background-color: var(--brand-fill-color, #3472d8);
}
</style>

<style>
/* Server-rendered markdown on the light trust page. The app's .doc-prose is dark
   (code on slate-800), so the page carries its own. */
.trust-prose { line-height: 1.65; color: #0f172a; overflow-wrap: anywhere; }
.trust-prose > :first-child { margin-top: 0; }
.trust-prose h1 { font-size: 1.6rem; font-weight: 700; margin: 1.6em 0 .6em; }
.trust-prose h2 { font-size: 1.3rem; font-weight: 600; margin: 1.5em 0 .5em; }
.trust-prose h3 { font-size: 1.1rem; font-weight: 600; margin: 1.3em 0 .4em; }
.trust-prose h4, .trust-prose h5, .trust-prose h6 { font-weight: 600; margin: 1.2em 0 .3em; }
.trust-prose p { margin: .8em 0; }
.trust-prose ul { list-style: disc; padding-left: 1.5em; margin: .8em 0; }
.trust-prose ol { list-style: decimal; padding-left: 1.5em; margin: .8em 0; }
.trust-prose li { margin: .25em 0; }
.trust-prose li > input[type='checkbox'] { margin-right: .5em; }
.trust-prose ul:has(> li > input[type='checkbox']) { list-style: none; padding-left: .25em; }
.trust-prose a { color: var(--brand-fill-color, #3472d8); text-decoration: underline; cursor: pointer; }
.trust-prose blockquote { border-left: 3px solid #cbd5e1; padding-left: 1em; color: #475569; margin: 1em 0; }
.trust-prose code { background: #f1f5f9; border: 1px solid #e2e8f0; border-radius: .25rem; padding: .05em .35em; font-size: .9em; }
.trust-prose pre { background: #f1f5f9; border: 1px solid #e2e8f0; border-radius: .5rem; padding: .75em 1em; overflow-x: auto; margin: 1em 0; }
.trust-prose pre code { background: none; border: 0; padding: 0; }
.trust-prose hr { border: 0; border-top: 1px solid #e2e8f0; margin: 1.5em 0; }
.trust-prose img { max-width: 100%; height: auto; }
.trust-prose table { display: block; max-width: 100%; overflow-x: auto; border-collapse: collapse; margin: 1em 0; }
.trust-prose th, .trust-prose td { border: 1px solid #cbd5e1; padding: .4em .7em; text-align: left; vertical-align: top; }
.trust-prose th { background: #f1f5f9; font-weight: 600; }
/* A column is never narrower than its words; a wide table scrolls. */
.trust-prose :is(th, td) { overflow-wrap: break-word; }
.trust-prose :is(th, td) > :first-child { margin-top: 0; }
.trust-prose :is(th, td) > :last-child { margin-bottom: 0; }
.trust-prose :is(th, td) li > p { margin: 0; }
</style>
