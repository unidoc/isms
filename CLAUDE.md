# ISMS Platform — Claude Code Guide

## What is this?

A versioned document management platform. Documents live in git (markdown + YAML frontmatter). Collaboration (reviews, comments, approvals, tasks) lives in PostgreSQL. Web UI (Vue) for readers and management. CLI for managers.

The core is a **generic document engine** — it knows nothing about ISO 27001, clauses, controls, or any specific standard. All standard-specific content comes from **templates** that are loaded from disk. Templates provide the starting document structure; after scaffolding, everything is just documents.

## Architecture

### Core = Document Engine

The core provides:
- **Git-backed documents** — markdown files with YAML frontmatter, versioned
- **Review workflow** — send for review, inline comments, approve/reject, merge
- **Registers** — risks, assets, suppliers, systems, legal requirements, incidents (all in PostgreSQL)
- **Multi-tenant** — organizations with RLS, per-org identifiers, white-label branding; an org's trust domain (set by the operator) serves only its trust center, everything else on that host is a 404
- **Authentication** — OIDC, password+TOTP, passkeys, API tokens

The core does NOT know about:
- Specific standards (ISO 27001, SOC 2, etc.)
- Folder names (clauses, controls, policies — those are template choices)
- SoA generation (that's a template-level document)
- Document types — everything is a "document" with a `document_id`

### Templates = Standard-Specific Content

Templates live on disk at `ISMS_TEMPLATE_PATH` (separate git repo). Each template is a directory of markdown files that get scaffolded into an org's git repo. Templates provide:
- Folder structure (template maintainer chooses names)
- Document content (markdown with TODO placeholders)
- `.title` files for folder display names
- `meta.yaml` with template identity and version

After scaffolding, the org owns the content. Templates are not referenced again — the org's git repo is the source of truth.

### Data Split

```
Git repo (per org)          PostgreSQL (shared)           Blob store (per org)
├── README.md               ├── users & organizations     {org-uuid}/
├── documents/              ├── reviews, comments         ├── branding/
│   ├── <template>/         ├── approvals, decision log   │   ├── logo.svg
│   │   ├── <folders>/      ├── tasks, changes            │   └── favicon.ico
│   │   │   ├── .title      ├── suggestions               └── evidence/
│   │   │   └── *.md        ├── risks, assets, suppliers      └── {checkin-id}/
│   │   └── ...             ├── systems, incidents
│   └── <other-template>/   ├── corrective actions        ISMS_STORAGE_BACKEND=file → disk
                            ├── audit programmes, findings ISMS_STORAGE_BACKEND=s3 → S3/R2
                            ├── objectives, programs
                            ├── legal requirements
                            ├── notifications, activity
                            ├── entity changelog
                            ├── approval policies
                            └── entity references
```

Git stores ONLY documents (markdown + frontmatter). No images, no branding, no binary files. Branding and evidence go to the blob store (`internal/isms/blob/`).

## CRITICAL RULES

### Document versioning model
Three layers of history, each with a distinct purpose:
- **Git commits** = raw edit history. Every save is a commit. This is the working log.
- **`document_versions`** = official milestones only. Created on merge/publish and confirm. NOT on draft edits. This is what the Version History UI shows. When a document id leaves the repository (delete, removed template, push) its rows are archived (`archived_at`) and its live reviews are closed, in one transaction: every reader ignores archived rows, so a new document that reuses the id starts with no history. An id is archived only after the repository was read at an explicit commit and the id is absent (any read error archives nothing). Creating a document, adding a template or pushing archives the versions left under an id that was absent. A one-time start-up job archives the versions of documents deleted before this existed (`document_version_backfill`). A review merge is refused when a version of its document was archived after the review was created, or when the document, found by id at the commit the review was sent from, differs from the current file.
- **`decision_log`** = governance trail. Approvals, rejections, merges, confirmations with content hashes.

Version numbers increment when an approved document is edited into a new draft (status goes from `approved` → `draft`). They do NOT increment on every save. Draft edits are working state, not milestones.

### Review status transitions
Review status is a state machine. Only dedicated endpoints may transition between states:
- `open`/`changes_requested` → `approved` (via approve endpoint, once every assigned reviewer has approved; a `changes_requested` from an admin/manager who has no assignment is not recorded on any assignment, so it does not block this)
- `open`/`approved` → `changes_requested` (via approve endpoint with changes_requested/proposed_revision, also from an admin/manager who has no assignment)
- `changes_requested` → `open` (via resubmit) — refused when the reviewer edited the review branch and the document file changed since it was sent
- `approved` → `open` (via resubmit, only when the document file changed since the review was sent and the review has no reviewer edits, or when the file did not change and an approval that counts was given on other text; send refuses otherwise)
- `approved` → `merged` (via merge endpoint)
- `changes_requested` → `approved` → `merged` (via accept-and-merge, in one request: the author accepts a proposed revision)
- Approved text only: merge, accept-and-merge and auto-merge publish only when every approval that counts (approved assignments, the proposal being accepted, current-round approval records other than the author's) was given on exactly the text being published: the content hash of the approver's latest approved/proposed_revision decision must equal the SHA-256 of the review branch file (or the working file without a branch), re-checked under the store lock as the branch merges (`MergeReviewBranch`); else 409 `review_changed_since_approval` and nothing changes. The review branch cannot be written on an approved review (content edit, accepted suggestion: 409 `review_approved_no_edits`)
- Forward (`POST /reviews/:id/forward`) only adds reviewers and never changes the status: it works on `open` and `changes_requested` reviews, checked under the review row lock. It refuses an `approved` one with 409 `review_awaiting_publication`, as send does, and a `changes_requested` one that holds a proposed revision with 409 `review_has_proposed_revision` (accept-and-merge does not wait for pending reviewers)
- Any active status → `closed` (via status endpoint — the ONLY transition it allows), and also by the system when the review's document is deleted or leaves the repository (archiving; see Document versioning model)
- `closed` and `merged` are final: approve, forward, resubmit and the status endpoint refuse them (400 `review_wrong_status` / 409), and every status UPDATE is conditional on the status it starts from

The `PUT /reviews/:id/status` endpoint accepts ONLY `closed`. All other transitions go through their dedicated handlers. Never bypass this.

### NEVER use git CLI on the server
All git operations on the server MUST use go-git library. The ONLY exception is `api_git.go` for the wire protocol.

### Everything is a document
There are no "clauses", "policies", or "controls" in the core. All documents have `document_id` in frontmatter. Use `store.FindDocumentByID()` to resolve paths. Never hardcode folder names.

### Templates from disk, not embedded
Templates are loaded from `ISMS_TEMPLATE_PATH`. Use `scaffold.ListTemplates()` and `scaffold.IsValidTemplate()`. Never embed template content in the binary.

### Document IDs are lowercase
All document_ids are lowercase with hyphens: `iso27001-4-1`, `iso27001-a-5-1`. Normalized to lowercase on read (`LoadDocument`). Case-insensitive uniqueness enforced.

### No standard-specific logic in core
If something is specific to ISO 27001, PCI DSS, or any other standard, it belongs in the template or in a future plugin — not in the core engine. The core is agnostic.

## Key Types

```go
// store/document.go
type DocumentFile struct {
    Path        string
    Frontmatter model.DocumentFrontmatter
    Body        string
}

// model/document.go
type DocumentFrontmatter struct {
    DocumentID string   `yaml:"document_id"`
    Title      string   `yaml:"title"`
    Version    string   `yaml:"version,omitempty"`
    Status     string   `yaml:"status"`       // draft, in_review, approved, retired
    Author     string   `yaml:"author,omitempty"`
    // ... other optional fields
}
```

## Key Functions

```go
store.LoadDocument(path)          // read document from git
store.SaveDocument(doc)           // write document to git
store.FindDocumentByID(id)       // resolve document_id → path (cached)
store.LoadDocumentsFromDir(dir)   // list all docs in a folder
store.ListDocFolders()            // list top-level doc folders

scaffold.ListTemplates()          // available templates from disk
scaffold.IsValidTemplate(id)      // check template exists
scaffold.Init(root, template)     // scaffold template into repo
scaffold.ScaffoldToRepo(st, ...)  // scaffold into bare git repo
```

## API Endpoints (documents)

```
GET  /documents/all              — list all documents with folder tree
GET  /documents/:docId/body      — get document content by ID
GET  /documents/:docId/export    — download as PDF/DOCX: `format=pdf|docx` (400 export_format_invalid), 403 export_not_licensed when the format is not licensed (see `export_formats` in /config), 429 export_rate_limited + Retry-After over the per-member hourly / per-org daily limit (metered licence only, none under an offline one; `ISMS_EXPORT_LIMIT_USER_HOURLY`/`_ORG_DAILY`, default 30/500, taken just before rendering), PDF answers carry `X-Export-Unprintable-Characters: <n>` when the fonts printed n distinct characters as "?", any answer carries `X-Export-Missing-Diagrams: <n>` when n distinct Mermaid diagrams print as a placeholder (every diagram of a GET; on a POST also the ones a PDF leaves out past its picture limit, pictures made up to the pixels of 20 full pages, a repeat reuses its picture while pictures of up to 4 full pages are kept for repeats, one not kept is made again and counts against the limit), a client that has gone before the render gets 499 and its credit back unless a picture was decoded (gone during the render: 499, credit spent, no activity row), optional `version` (label) or `version_id` (row id; the only way to address a version with an empty label; not both, 400 export_version_ambiguous; default the working copy; 404 export_version_not_found); any reader
POST /documents/:docId/export — the same export plus pictures of its Mermaid diagrams: multipart `diagram` file parts, file name = the diagram hash (`export.DiagramHash`), PNG only (8-bit RGB or RGBA), 1-4000 px a side, at most 50 parts, 2 MiB a part, 8 MiB in all, else 400 `export_diagram_invalid` (nothing rendered or counted; a body over 10 MiB is the global 413); a picture that passes those checks but fails to decode is also 400 `export_diagram_invalid`, after the credit was taken, and the credit stays spent (as for a client that leaves while pictures decode); pictures are decoded at most 2 at a time server-wide (`diagramDecodeSlots`); the pictures in use are re-encoded server-side, shrunk to the largest size they print at and keep their transparency; a diagram without a picture (and every CLI/GET export) prints a placeholder, never the source; one credit like the GET; any reader; at most `ISMS_EXPORT_DIAGRAM_RENDERS` (default half the CPUs available to the process (GOMAXPROCS), min 2, `0` = off) renders that draw pictures run at once server-wide (`diagramRenders`), else 503 `export_busy` + `Retry-After: 10` at once, before the credit (nothing spent); a POST whose parts match no diagram is not limited
GET  /documents/:docId/export/diagrams — the Mermaid diagrams of the version an export would print: `{diagrams: [{hash, source}]}` in document order, deduplicated, `[]` when none; same `version`/`version_id` as export; no licence needed, no credit, no activity; any reader
PUT  /documents/:docId/metadata  — update document metadata
PUT  /documents/:docId/content   — update document content
GET  /documents/search           — search documents
GET  /documents/needs-review     — documents changed since approval
POST /documents/:docId/confirm-review — annual review confirm (approved documents only, else 409)
GET  /documents/:docId/trust-center — trust center state: served version, hidden, can publish (manager/admin)
POST /documents/:docId/trust-center — publish the last approved version to the trust center; `confirm_classification` needed to publish a confidential/restricted document at public (manager/admin)
DELETE /documents/:docId/trust-center — unpublish from the trust center (manager/admin)
GET  /trust-center/settings — trust center settings: enabled, title, overview document, security contact, default access level, blocked email domains (effective list + default flag + built-in list), privacy notice URL, `email_configured`, `sign_in_paused_until`, `overview_withheld`, `trust_domain` (read-only, set by the operator with `isms server org set-trust-domain`), `nda_document_id`, `nda_skip_domains`, `access_log_retention_years` (1-10, default 3), `nda_status` (none/approved/unavailable + `nda_version`, `nda_unavailable_reason`) (manager/admin)
PUT  /trust-center/settings — partial settings update, changelog per changed field; `blocked_email_domains` list/`[]` allow all/`null` built-in list, `privacy_notice_url` http(s) or `""`; 409 `trust_overview_not_public` for a gated/restricted overview document; `nda_document_id` null/`""` clears (404 unknown, 409 `trust_document_retired`; a never-approved draft is allowed and reads `unavailable`), `nda_skip_domains` list/`[]`/`null` (bad entry 400), `access_log_retention_years` integer 1-10, absent/`null` unchanged (else 400) (manager/admin)
GET  /trust-center/visitors — people who signed in to the trust center, most recently seen first with each visitor's `nda` status (none/required/accepted/skipped/unavailable, `accepted_version`) (manager/admin)
POST /trust-center/visitors/:id/revoke-sessions — end a visitor's sessions, returns `{revoked}` (manager/admin)
PUT  /trust-center/visitors/:id/blocked — block/unblock a visitor `{blocked}`; blocking ends their sessions (manager/admin)
DELETE /trust-center/visitors/:id — erase a visitor: removes the visitor and their sign-in links, sessions and NDA acceptances; their own access log rows are kept with the ip removed (manager-action rows keep the manager's ip); writes an `erased` row; 204 (manager/admin)
GET  /trust-center/access-log — access log of sign-ins, NDA acceptances, gated views/downloads and visitor actions, newest first; filters `visitor_id`, `item` (`document:<id>` or `certification:<id>`, as recorded, so it survives unpublish/republish), `action` (repeatable/comma), `from`/`to` (UTC days, inclusive), `limit` (default 100, max 500) + `cursor` (`next_cursor`); bad value 400; `format=csv` returns the same filter unpaged with a formula guard (leading `'`) (manager/admin)
GET  /trust-center/access-log/items — the items the log has rows for (kind, ref, latest title), for the item filter; includes unpublished ones (manager/admin)
GET  /trust-center/items — every published item incl. hidden, with document status per row (manager/admin)
PATCH /trust-center/items/:id — change an item's access level; `confirm_classification` needed to make a confidential/restricted document, card, FAQ or updates item public; `restricted` is a 400 for cards/FAQ/updates; manager rows of those kinds carry `content` (served version, `parse_error`, warnings, `entry_count`) (manager/admin)
GET  /trust-center/preview, /trust-center/preview/items, /trust-center/preview/documents/:id — what an anonymous visitor would get, for the session's org, even while the trust center is off (manager/admin)
POST /trust-center/content — create a card, FAQ or updates document (draft, starter body, picked `folder`) and its item in one request: `{kind: card|faq|update, folder, title, document_id?, access_level?}`; nothing is written on a refusal; 400 unknown folder / kind / level (public or gated only), 409 existing document id, `trust_content_exists` (one FAQ, one updates), `trust_card_limit` (50 cards) (manager/admin)
POST /trust-center/items/:id/republish — show a hidden card, FAQ or updates item again once its document is live; 409 `trust_document_retired` while it is retired or deleted (manager/admin)
DELETE /trust-center/items/:id — remove a card, FAQ or updates item (the document stays); 400 for other kinds (manager/admin)
PUT  /trust-center/items/order — set the display order of one kind of item; 409 trust_order_stale on an old list (manager/admin)
GET  /trust-center/certifications — every certification (published or not) with state, source and its item (manager/admin)
POST /trust-center/certifications — add one: multipart (fields + `file`, PDF/PNG/JPEG by content, up to 50 MB) or JSON (fields + `url`); `publish` + `access_level` publish it too; dates are `YYYY-MM-DD` text only (manager/admin)
PUT  /trust-center/certifications/:id — partial update; null clears a date (manager/admin)
POST /trust-center/certifications/:id/file — replace the file; the old blob goes after commit (manager/admin)
POST /trust-center/certifications/:id/verify — verified today, by the caller (manager/admin)
DELETE /trust-center/certifications/:id — removes the certification, its item and its file (manager/admin)
POST/DELETE /trust-center/certifications/:id/publish — publish (409 trust_certification_already_published) / unpublish (manager/admin)
GET  /trust-center/certifications/:id/file — download at any level or validity, streamed as an attachment (manager/admin)
GET  /trust-center/preview/certifications/:id/file — exactly what the public file route answers, ignoring the on/off setting (manager/admin)
GET  /api/v1/trust/:slug/certifications/:id/file — public: a published, not hidden, not expired certification at level public, or gated with a signed-in visitor cookie and the NDA step when one is set (same rule as documents; the preview stays anonymous); otherwise the standard 404
GET  /trust-center/subprocessors — suppliers with data access or a subprocessor item (deleted ones with an item too), with eligibility and item state, and `changed_at` (manager/admin)
POST /trust-center/subprocessors — publish a supplier as a subprocessor, always public (`access_level` other than public is a 400); 409 `trust_subprocessor_ineligible` (terminated or no data access) / `trust_subprocessor_already_published`; a hidden one is published again with the same id (manager/admin)
DELETE /trust-center/subprocessors/:supplierId — unpublish; terminating, removing data access from, or deleting a published supplier hides it in the same transaction and a restore does not bring it back (manager/admin)
GET  /trust-center/requests — access requests for restricted items, newest first: `status=open` (default, an actionable pending item) | `all`, `visitor_id`, `limit` 1-200 (default 50), `before` (request id) → `{requests, next_before}`; per item the effective status (approved past its end date = `expired`, pending on an unpublished/hidden/non-restricted item = `unavailable`) (manager/admin)
POST /trust-center/requests/:id/decide — `{decisions: [{item, decision: approve|deny, expires_on: "YYYY-MM-DD"|null}]}`, all or nothing: an approval needs `expires_on` (null = no end date; valid THROUGH that UTC day, stored as the next 00:00 UTC; before today 400); 409 `trust_request_item_not_pending` / `trust_request_item_unavailable` (approve only); logs approved/denied with the actor; one English email to the visitor per call (failures logged only) (manager/admin, never an agent identity: 403)
POST /trust-center/requests/items/:id/revoke — end an active grant now, logs `revoked`; 409 `trust_grant_not_active`; no email. A grant also ends (revoked, logged) when its item stops being restricted (level change or show-again at another level) and is not revived by making it restricted again (manager/admin, not agents)
GET  /trust/:slug/visitor — the signed-in trust center visitor from the cookie, or null (public)
POST /trust/:slug/visitor/link — email a one-time sign-in link; same 202 for known/unknown/blocked/throttled addresses, 503 without SMTP (public)
POST /trust/:slug/visitor/link/inspect, /visitor/session, /visitor/sign-out — check a link without using it, redeem it by POST (sets the HttpOnly cookie; gated documents then readable, after the NDA step when one is set), sign out (public, JSON only)
GET  /trust/:slug/nda — the current NDA (version, content_hash, title, html, company) for a signed-in visitor when the org set an NDA document; 404 otherwise, also while the NDA cannot be served (then gated items are locked for everyone) (public)
POST /trust/:slug/nda/accept — accept the current NDA `{content_hash}`; 200, or 409 `trust_nda_outdated` with the current NDA for an old/empty hash; gated items need sign-in AND this (or a skip-listed email domain) once an NDA is set (public, JSON only)
GET  /trust/:slug/requests — the signed-in visitor's own access requests, newest first, per-item effective status (pending/approved/denied/revoked/expired/unavailable) and derived request status; the single 404 when not signed in (public)
POST /trust/:slug/requests — ask for restricted items `{reason, message, items}` (1-20 public ids, each a published, visible, restricted, servable document/certification, else 400 `trust_request_item_not_requestable`): signed in creates it (201 `created`; 200 `merged`/`already_granted` for items already pending/granted; 409 `trust_request_limit` at 5 open); not signed in adds `{email, name, company}`, validates first, then follows `visitor/link` (same uniform 202, 503 without SMTP) and keeps a draft beside the link that becomes a request when the link is redeemed (the session answer then carries `request`) (public, JSON only)
GET  /templates/available        — list available templates
POST /templates                  — scaffold template into org
```

## CLI

```bash
isms document list               # list all documents
isms document list --folder X    # list documents in folder X
isms document show <id>          # show document details + content
isms document cat <id>           # print document body only
isms init --template iso27001    # scaffold new repo from template
isms sync                        # push/pull git
isms review send <id> --to email # send for review
isms status                      # show overdue reviews
isms server org set-trust-domain --org <slug> --domain <host>   # serve the trust center on its own host (--clear removes)
```

## Roles

admin > manager > contributor > reader

Review assignment grants approve/comment rights to any role.

## Entity Suggestions

Generic suggestion primitive — one `suggestions` table serves all modules. AI or human proposes change → manager reviews and applies atomically.

- 22 apply handlers across 11 entity types (risk, incident, supplier, legal, change, CA, task, objective, system, asset, audit_finding)
- Atomic apply via `WithOrgTx` — entity mutation + changelog + suggestion mark in one transaction
- Stale detection via `entity_updated_at` snapshot
- RBAC: any user can create, only manager/admin can apply/reject

## MCP Server

`isms server mcp` — 22 tools over stdio. Agents read entities, suggest changes, review documents.

Key tools: `get_isms_overview`, `create_suggestion`, `comment_on_review`, `approve_review`, `merge_review`, `edit_review_content`, `confirm_document_review`, `get_pending_actions`.

## Agent Identity

- `users.is_agent` boolean — set via `isms server user create --agent`
- `suggested_by_type: agent` on suggestions — auto-set by MCP
- `ai_enabled` org setting — kill switch blocks all agent API tokens
- Approval policies: `require_human` and `auto_merge` flags

## Project Structure

```
cmd/isms/           CLI commands + MCP server
internal/isms/
  api/              REST API (Echo)
  db/               PostgreSQL (pgx)
  mcp/              MCP server (stdio JSON-RPC)
  model/            Data types
  store/            Git document storage
  scaffold/         Template scaffolding
  tui/              Terminal UI
  notify/           Slack + Matrix
  mail/             SMTP email
web/                Vue 3 + Vite + Tailwind
migrations/         PostgreSQL schema
docs/               Architecture, AI strategy, specs
```
