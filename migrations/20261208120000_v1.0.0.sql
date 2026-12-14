-- v1.0.0 schema changes. Every statement is re-runnable (IF NOT EXISTS,
-- guarded policies, DROP IF EXISTS then ADD) so a second run changes nothing.

-- #517: the trust center, the first feature that serves an organization's data
-- to people who are not signed in.
--
-- trust_center_settings holds one row per organization. A missing row means
-- the trust center was never set up, which the application reads as disabled;
-- `enabled` defaults to false so nothing becomes public by creating the row.
-- default_access_level is the level a newly published item starts with.
CREATE TABLE IF NOT EXISTS trust_center_settings (
    organization_id      INTEGER PRIMARY KEY REFERENCES organizations(id) ON DELETE CASCADE,
    enabled              BOOLEAN NOT NULL DEFAULT false,
    title                TEXT NOT NULL DEFAULT '' CHECK (length(title) <= 200),
    overview_document_id TEXT,
    security_contact     TEXT NOT NULL DEFAULT '' CHECK (length(security_contact) <= 320),
    default_access_level TEXT NOT NULL DEFAULT 'gated'
                         CHECK (default_access_level IN ('public','gated','restricted')),
    updated_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_by           TEXT
);

-- trust_center_items is what an organization chose to publish. `reference`
-- points at the thing published (a document_id, a register id, ...), whose
-- meaning depends on `kind`; the public API never returns it. public_id is
-- the only identifier shown to the outside, so the serial id (which reveals
-- how many items exist) stays internal.
CREATE TABLE IF NOT EXISTS trust_center_items (
    id              BIGSERIAL PRIMARY KEY,
    public_id       UUID NOT NULL UNIQUE DEFAULT gen_random_uuid(),
    organization_id INTEGER NOT NULL REFERENCES organizations(id) ON DELETE CASCADE,
    kind            TEXT NOT NULL
                    CHECK (kind IN ('document','certification','subprocessor','card','faq','update')),
    reference       TEXT NOT NULL CHECK (length(reference) BETWEEN 1 AND 200),
    access_level    TEXT NOT NULL CHECK (access_level IN ('public','gated','restricted')),
    section         TEXT NOT NULL DEFAULT '' CHECK (length(section) <= 100),
    sort_order      INTEGER NOT NULL DEFAULT 0,
    published_by    TEXT NOT NULL,
    published_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (organization_id, kind, reference)
);
CREATE INDEX IF NOT EXISTS idx_trust_center_items_org_section
    ON trust_center_items(organization_id, section, sort_order);

ALTER TABLE trust_center_settings ENABLE ROW LEVEL SECURITY;
DO $$ BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_policies
                    WHERE tablename = 'trust_center_settings' AND policyname = 'tenant_isolation') THEN
        CREATE POLICY tenant_isolation ON trust_center_settings
            USING (organization_id = current_setting('app.current_org_id', true)::INTEGER)
            WITH CHECK (organization_id = current_setting('app.current_org_id', true)::INTEGER);
    END IF;
END $$;

ALTER TABLE trust_center_items ENABLE ROW LEVEL SECURITY;
DO $$ BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_policies
                    WHERE tablename = 'trust_center_items' AND policyname = 'tenant_isolation') THEN
        CREATE POLICY tenant_isolation ON trust_center_items
            USING (organization_id = current_setting('app.current_org_id', true)::INTEGER)
            WITH CHECK (organization_id = current_setting('app.current_org_id', true)::INTEGER);
    END IF;
END $$;

-- #517: publishing, unpublishing and changing the access level of a trust
-- center item are recorded in the entity changelog as create / delete / update
-- (field access_level). The entity_type CHECK has to allow 'trust_center_item'
-- (#517) and 'trust_center_settings' (#519: clearing the overview document when
-- it is retired or deleted is recorded under it); it is widened once, with the
-- final list, further down. It is deliberately NOT re-added here with a shorter
-- list: the runner records migrations by file name, so a database that already
-- ran an earlier name of this file runs the whole file again, and a shorter
-- list would be violated by rows written since.

-- #518: a published document stays published across edits, but a document that
-- is retired or deleted must not come back by itself when it is un-retired or
-- re-created with the same id. The item is hidden instead of deleted; only
-- publishing it again clears the flag. hidden_reason says why.
ALTER TABLE trust_center_items ADD COLUMN IF NOT EXISTS hidden_at TIMESTAMPTZ;
ALTER TABLE trust_center_items ADD COLUMN IF NOT EXISTS hidden_reason TEXT;
-- The hidden_reason CHECK is set once, with its final list, at the end of this
-- file (see the note on entity_type above for why it is not added here).

-- #521: certifications and audit reports shown in the trust center. A
-- certification is a record in its own right (it can exist unpublished);
-- publishing it adds a trust_center_items row of kind 'certification' with
-- reference = this table's id, and that row owns the access level, the order
-- and the public id, so there is no access_level column here.
--
-- The source is exactly one of a url or an uploaded file. The file's key, name,
-- type, size and sha256 are set together or not at all, and the type is limited
-- to what the server accepts after sniffing the bytes. valid_from / valid_until
-- / verified_at are DATE columns: the certificate is valid through its
-- valid_until day, and expiry is always judged by Postgres's CURRENT_DATE.
CREATE TABLE IF NOT EXISTS trust_center_certifications (
    id                BIGSERIAL PRIMARY KEY,
    organization_id   INTEGER NOT NULL REFERENCES organizations(id) ON DELETE CASCADE,
    label             TEXT NOT NULL CHECK (length(label) BETWEEN 1 AND 200),
    link_type         TEXT NOT NULL
                      CHECK (link_type IN ('certificate','audit_report','penetration_test','attestation','other')),
    issuer            TEXT NOT NULL DEFAULT '' CHECK (length(issuer) <= 200),
    valid_from        DATE,
    valid_until       DATE,
    url               TEXT CHECK (url IS NULL OR length(url) BETWEEN 1 AND 2048),
    file_key          TEXT,
    file_name         TEXT CHECK (file_name IS NULL OR length(file_name) <= 255),
    file_content_type TEXT CHECK (file_content_type IS NULL
                      OR file_content_type IN ('application/pdf','image/png','image/jpeg')),
    file_size         BIGINT,
    file_sha256       TEXT,
    verified_at       DATE,
    verified_by_id    INTEGER REFERENCES users(id) ON DELETE SET NULL,
    created_by        TEXT NOT NULL,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT trust_center_certifications_dates_check
        CHECK (valid_from IS NULL OR valid_until IS NULL OR valid_from <= valid_until),
    CONSTRAINT trust_center_certifications_source_check
        CHECK ((url IS NOT NULL) <> (file_key IS NOT NULL)),
    CONSTRAINT trust_center_certifications_file_check
        CHECK ((file_key IS NULL AND file_name IS NULL AND file_content_type IS NULL
                AND file_size IS NULL AND file_sha256 IS NULL)
            OR (file_key IS NOT NULL AND file_name IS NOT NULL AND file_content_type IS NOT NULL
                AND file_size IS NOT NULL AND file_sha256 IS NOT NULL))
);
CREATE INDEX IF NOT EXISTS idx_trust_center_certifications_org
    ON trust_center_certifications(organization_id);

ALTER TABLE trust_center_certifications ENABLE ROW LEVEL SECURITY;
DO $$ BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_policies
                    WHERE tablename = 'trust_center_certifications' AND policyname = 'tenant_isolation') THEN
        CREATE POLICY tenant_isolation ON trust_center_certifications
            USING (organization_id = current_setting('app.current_org_id', true)::INTEGER)
            WITH CHECK (organization_id = current_setting('app.current_org_id', true)::INTEGER);
    END IF;
END $$;

-- #521: creating, editing, verifying and deleting a certification is recorded
-- in the entity changelog under 'trust_center_certification'. Widen the
-- entity_type CHECK to every type it already allowed plus that one; it only
-- adds a value, so no existing row can violate it.
ALTER TABLE entity_changelog DROP CONSTRAINT IF EXISTS entity_changelog_entity_type_check;
ALTER TABLE entity_changelog ADD CONSTRAINT entity_changelog_entity_type_check
    CHECK (entity_type IN ('risk','supplier','incident','legal_requirement','change_request','corrective_action','objective','task','system','asset','audit','audit_finding','audit_programme','program','checkin','access_review','document','review','trust_center_item','trust_center_settings','trust_center_certification'));

-- #524: trust center visitor sign-in by one-time email link.
--
-- A visitor (prospect, auditor) is NOT an ISMS user: never a row in users or
-- organization_members. A visitor belongs to one organization; the same email
-- at two organizations is two visitors. Name and company are asked once, at
-- the first sign-in. blocked stops sign-in and revokes the sessions.
CREATE TABLE IF NOT EXISTS trust_visitors (
    id              BIGSERIAL PRIMARY KEY,
    organization_id INTEGER NOT NULL REFERENCES organizations(id) ON DELETE CASCADE,
    email           TEXT NOT NULL CHECK (email = lower(email) AND length(email) <= 320),
    name            TEXT NOT NULL DEFAULT '' CHECK (length(name) <= 200),
    company         TEXT NOT NULL DEFAULT '' CHECK (length(company) <= 200),
    verified_at     TIMESTAMPTZ,
    first_seen      TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_seen       TIMESTAMPTZ NOT NULL DEFAULT now(),
    blocked         BOOLEAN NOT NULL DEFAULT false,
    blocked_at      TIMESTAMPTZ,
    blocked_by      TEXT,
    UNIQUE (organization_id, email)
);
-- (organization_id, id) is unique so a session can reference its visitor
-- together with the organization: a session can never belong to another
-- organization's visitor.
CREATE UNIQUE INDEX IF NOT EXISTS trust_visitors_org_id_uq ON trust_visitors(organization_id, id);

-- Sign-in links. Only the sha256 of the token is stored. A link is valid
-- until expires_at and until used_at is set; redeeming sets used_at in one
-- atomic UPDATE. The indexes serve the per-email and per-organization send caps.
CREATE TABLE IF NOT EXISTS trust_visitor_links (
    id              BIGSERIAL PRIMARY KEY,
    organization_id INTEGER NOT NULL REFERENCES organizations(id) ON DELETE CASCADE,
    email           TEXT NOT NULL,
    token_hash      TEXT NOT NULL UNIQUE,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at      TIMESTAMPTZ NOT NULL,
    used_at         TIMESTAMPTZ
);
ALTER TABLE trust_visitor_links DROP CONSTRAINT IF EXISTS trust_visitor_links_email_check;
ALTER TABLE trust_visitor_links ADD CONSTRAINT trust_visitor_links_email_check
    CHECK (email = lower(email) AND length(email) <= 320);
CREATE INDEX IF NOT EXISTS idx_trust_visitor_links_org_email
    ON trust_visitor_links(organization_id, email, created_at);
CREATE INDEX IF NOT EXISTS idx_trust_visitor_links_org_created
    ON trust_visitor_links(organization_id, created_at);
-- The per-address cap across all organizations counts by email alone.
CREATE INDEX IF NOT EXISTS idx_trust_visitor_links_email_created
    ON trust_visitor_links(email, created_at);

-- Visitor sessions: opaque token stored hashed, revocable at once.
CREATE TABLE IF NOT EXISTS trust_visitor_sessions (
    id              BIGSERIAL PRIMARY KEY,
    organization_id INTEGER NOT NULL REFERENCES organizations(id) ON DELETE CASCADE,
    visitor_id      BIGINT NOT NULL,
    token_hash      TEXT NOT NULL UNIQUE,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at      TIMESTAMPTZ NOT NULL,
    revoked_at      TIMESTAMPTZ,
    last_seen_at    TIMESTAMPTZ
);
-- The visitor reference carries the organization, replacing the single-column
-- foreign key an earlier version of this file created.
ALTER TABLE trust_visitor_sessions DROP CONSTRAINT IF EXISTS trust_visitor_sessions_visitor_id_fkey;
ALTER TABLE trust_visitor_sessions DROP CONSTRAINT IF EXISTS trust_visitor_sessions_visitor_fk;
ALTER TABLE trust_visitor_sessions ADD CONSTRAINT trust_visitor_sessions_visitor_fk
    FOREIGN KEY (organization_id, visitor_id) REFERENCES trust_visitors(organization_id, id) ON DELETE CASCADE;
CREATE INDEX IF NOT EXISTS idx_trust_visitor_sessions_visitor
    ON trust_visitor_sessions(visitor_id);

-- blocked_email_domains: NULL = the built-in list of personal providers, an
-- array = the organization's own list, an empty array = allow every domain.
ALTER TABLE trust_center_settings ADD COLUMN IF NOT EXISTS blocked_email_domains TEXT[];
ALTER TABLE trust_center_settings ADD COLUMN IF NOT EXISTS privacy_notice_url TEXT NOT NULL DEFAULT '';
ALTER TABLE trust_center_settings DROP CONSTRAINT IF EXISTS trust_center_settings_privacy_notice_url_check;
ALTER TABLE trust_center_settings ADD CONSTRAINT trust_center_settings_privacy_notice_url_check
    CHECK (length(privacy_notice_url) <= 2000);

ALTER TABLE trust_visitors ENABLE ROW LEVEL SECURITY;
DO $$ BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_policies
                    WHERE tablename = 'trust_visitors' AND policyname = 'tenant_isolation') THEN
        CREATE POLICY tenant_isolation ON trust_visitors
            USING (organization_id = current_setting('app.current_org_id', true)::INTEGER)
            WITH CHECK (organization_id = current_setting('app.current_org_id', true)::INTEGER);
    END IF;
END $$;

ALTER TABLE trust_visitor_links ENABLE ROW LEVEL SECURITY;
DO $$ BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_policies
                    WHERE tablename = 'trust_visitor_links' AND policyname = 'tenant_isolation') THEN
        CREATE POLICY tenant_isolation ON trust_visitor_links
            USING (organization_id = current_setting('app.current_org_id', true)::INTEGER)
            WITH CHECK (organization_id = current_setting('app.current_org_id', true)::INTEGER);
    END IF;
END $$;

ALTER TABLE trust_visitor_sessions ENABLE ROW LEVEL SECURITY;
DO $$ BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_policies
                    WHERE tablename = 'trust_visitor_sessions' AND policyname = 'tenant_isolation') THEN
        CREATE POLICY tenant_isolation ON trust_visitor_sessions
            USING (organization_id = current_setting('app.current_org_id', true)::INTEGER)
            WITH CHECK (organization_id = current_setting('app.current_org_id', true)::INTEGER);
    END IF;
END $$;

-- Suppliers: public-facing fields for the trust center subprocessor list (#522).
-- All free text; empty means "not set". trust_public_changed_at is internal: it
-- moves only when the visible projection (public name falling back to name,
-- purpose, location, data categories) changes, and is written by the UPDATE SQL.
ALTER TABLE suppliers ADD COLUMN IF NOT EXISTS public_name TEXT NOT NULL DEFAULT '';
ALTER TABLE suppliers ADD COLUMN IF NOT EXISTS public_purpose TEXT NOT NULL DEFAULT '';
ALTER TABLE suppliers ADD COLUMN IF NOT EXISTS processing_location TEXT NOT NULL DEFAULT '';
ALTER TABLE suppliers ADD COLUMN IF NOT EXISTS data_categories TEXT NOT NULL DEFAULT '';
ALTER TABLE suppliers ADD COLUMN IF NOT EXISTS trust_public_changed_at TIMESTAMPTZ;
UPDATE suppliers SET trust_public_changed_at = COALESCE(updated_at, now()) WHERE trust_public_changed_at IS NULL;

-- #522: subprocessors are published from the Suppliers register. An item whose
-- supplier is terminated, loses data access or is deleted is hidden with its own
-- reason (it is not served until a manager publishes it again). Widen the CHECK
-- to the reasons already allowed plus these two.
ALTER TABLE trust_center_items DROP CONSTRAINT IF EXISTS trust_center_items_hidden_reason_check;
ALTER TABLE trust_center_items ADD CONSTRAINT trust_center_items_hidden_reason_check
    CHECK (hidden_reason IN ('retired','deleted','terminated','no_data_access'));

-- When a visitor-visible change to the subprocessor list last happened and is not
-- derivable from the items or the suppliers: unpublishing and reordering.
ALTER TABLE trust_center_settings ADD COLUMN IF NOT EXISTS subprocessors_changed_at TIMESTAMPTZ;

-- #528: an organization's trust center can be served on its own host
-- (trust.company.com). The server operator sets trust_domain; it is a bare
-- lowercase hostname, so the CHECK refuses a scheme, port, path or upper case.
ALTER TABLE organizations ADD COLUMN IF NOT EXISTS trust_domain TEXT;

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conname = 'organizations_trust_domain_check'
          AND conrelid = 'organizations'::regclass
    ) THEN
        ALTER TABLE organizations ADD CONSTRAINT organizations_trust_domain_check
            CHECK (trust_domain IS NULL OR trust_domain ~ '^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$');
    END IF;
END $$;

CREATE UNIQUE INDEX IF NOT EXISTS uq_organizations_trust_domain
    ON organizations (lower(trust_domain))
    WHERE trust_domain IS NOT NULL AND deleted_at IS NULL;

-- The app domain (organizations.domain) may be stored with a scheme and a
-- trailing slash, so hosts are compared through this normaliser: lower case,
-- no leading scheme://, no trailing slash or dot; NULL or empty gives NULL.
CREATE OR REPLACE FUNCTION isms_org_host(h text) RETURNS text AS $$
    SELECT NULLIF(
        regexp_replace(regexp_replace(lower(btrim(h)), '^[a-z][a-z0-9+.-]*://', ''), '[/.]+$', ''),
        '')
$$ LANGUAGE sql IMMUTABLE;

-- A host belongs to one live organization, as its app domain or its trust
-- domain: the unique indexes cover each column, this covers the two columns
-- against each other and against the other organization's scheme-tolerant
-- values. The advisory lock serialises concurrent writers so two transactions
-- cannot each pass the check. Soft-deleted organizations never block anyone.
CREATE OR REPLACE FUNCTION organizations_host_unique() RETURNS trigger AS $$
DECLARE
    app_host   text;
    trust_host text;
    fresh      boolean;  -- a new row, or a deleted one being restored
    new_app    boolean;
    new_trust  boolean;
BEGIN
    IF NEW.deleted_at IS NOT NULL THEN
        RETURN NEW;
    END IF;

    app_host := isms_org_host(NEW.domain);
    trust_host := isms_org_host(NEW.trust_domain);
    -- Only a host that is new on this row is checked against the other
    -- organizations: older data the app-domain index tolerates (two domains that
    -- differ only by scheme) must not block an unrelated change, and clearing a
    -- trust domain is never refused.
    fresh := TG_OP = 'INSERT' OR OLD.deleted_at IS NOT NULL;
    new_app := app_host IS NOT NULL AND (fresh OR NEW.domain IS DISTINCT FROM OLD.domain);
    new_trust := trust_host IS NOT NULL AND (fresh OR NEW.trust_domain IS DISTINCT FROM OLD.trust_domain);
    IF NOT (new_app OR new_trust) THEN
        RETURN NEW;
    END IF;

    PERFORM pg_advisory_xact_lock(5280000528);

    IF trust_host IS NOT NULL AND trust_host = app_host THEN
        RAISE EXCEPTION 'host % is already used by an organization''s app or trust domain', trust_host
            USING ERRCODE = 'unique_violation', CONSTRAINT = 'organizations_host_unique';
    END IF;
    IF EXISTS (
        SELECT 1 FROM organizations o
        WHERE o.id <> NEW.id AND o.deleted_at IS NULL
          AND ((new_app AND app_host IN (isms_org_host(o.domain), isms_org_host(o.trust_domain)))
               OR (new_trust AND trust_host IN (isms_org_host(o.domain), isms_org_host(o.trust_domain))))
    ) THEN
        RAISE EXCEPTION 'host is already used by an organization''s app or trust domain'
            USING ERRCODE = 'unique_violation', CONSTRAINT = 'organizations_host_unique';
    END IF;
    RETURN NEW;
END
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS organizations_host_unique ON organizations;
CREATE TRIGGER organizations_host_unique
    BEFORE INSERT OR UPDATE OF domain, trust_domain, deleted_at ON organizations
    FOR EACH ROW EXECUTE FUNCTION organizations_host_unique();

-- #528: the resolver looks up every request host that is not the apex; back the
-- app-domain half of that lookup with an index (the trust domain has its own).
CREATE INDEX IF NOT EXISTS ix_organizations_app_host
    ON organizations (isms_org_host(domain))
    WHERE deleted_at IS NULL;

-- #525: click-through NDA for gated items. nda_document_id names the document
-- whose last approved version a visitor accepts before reading a gated item
-- (NULL = no NDA, signing in is enough). It is never cleared when the document
-- is retired or deleted: an NDA that is set but cannot be served locks gated
-- items for everyone. nda_skip_domains lists email domains that do not need to
-- accept: "example.com" matches that domain only, "*.example.com" any subdomain.
ALTER TABLE trust_center_settings ADD COLUMN IF NOT EXISTS nda_document_id TEXT;
ALTER TABLE trust_center_settings ADD COLUMN IF NOT EXISTS nda_skip_domains TEXT[] NOT NULL DEFAULT '{}';

-- One row per visitor, NDA version (content_hash of the served document_versions
-- row, version_id is its id; commit_hash and file_path locate the accepted bytes
-- in git, which stay provable if that row is overwritten later) and method. 'accepted' is a click-through;
-- 'domain_skip' is a log row written the first time a visitor is let in by the
-- skip list. A skip row is never a grant: the skip list is evaluated on every
-- request. company, ip and user_agent are snapshots taken at that moment.
CREATE TABLE IF NOT EXISTS trust_nda_acceptances (
    id              BIGSERIAL PRIMARY KEY,
    organization_id INTEGER NOT NULL REFERENCES organizations(id) ON DELETE CASCADE,
    visitor_id      BIGINT NOT NULL,
    document_id     TEXT NOT NULL,
    version_id      BIGINT NOT NULL,
    version         TEXT NOT NULL DEFAULT '',
    content_hash    TEXT NOT NULL CHECK (content_hash <> ''),
    commit_hash     TEXT NOT NULL DEFAULT '',
    file_path       TEXT NOT NULL DEFAULT '',
    method          TEXT NOT NULL CHECK (method IN ('accepted','domain_skip')),
    company         TEXT NOT NULL DEFAULT '',
    ip              TEXT NOT NULL DEFAULT '',
    user_agent      TEXT NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (organization_id, visitor_id, content_hash, method)
);
ALTER TABLE trust_nda_acceptances DROP CONSTRAINT IF EXISTS trust_nda_acceptances_visitor_fk;
ALTER TABLE trust_nda_acceptances ADD CONSTRAINT trust_nda_acceptances_visitor_fk
    FOREIGN KEY (organization_id, visitor_id) REFERENCES trust_visitors(organization_id, id) ON DELETE CASCADE;
CREATE INDEX IF NOT EXISTS idx_trust_nda_acceptances_visitor
    ON trust_nda_acceptances(organization_id, visitor_id, created_at);

ALTER TABLE trust_nda_acceptances ENABLE ROW LEVEL SECURITY;
DO $$ BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_policies
                    WHERE tablename = 'trust_nda_acceptances' AND policyname = 'tenant_isolation') THEN
        CREATE POLICY tenant_isolation ON trust_nda_acceptances
            USING (organization_id = current_setting('app.current_org_id', true)::INTEGER)
            WITH CHECK (organization_id = current_setting('app.current_org_id', true)::INTEGER);
    END IF;
END $$;

-- ═══════════════════════════════════════════════════════════════════════
-- Versions of a document that no longer exists
-- ═══════════════════════════════════════════════════════════════════════
-- A deleted document keeps its document_versions rows for audit, but they must
-- never be read again, and a new document that reuses the id must not inherit
-- or overwrite them. A row is archived (archived_at set) when its document id
-- leaves the repository; every reader ignores archived rows, and the unique
-- key on (organization, document, version) applies to active rows only.
ALTER TABLE document_versions ADD COLUMN IF NOT EXISTS archived_at TIMESTAMPTZ;
ALTER TABLE document_versions DROP CONSTRAINT IF EXISTS document_versions_organization_id_document_id_version_key;
CREATE UNIQUE INDEX IF NOT EXISTS document_versions_active_key
    ON document_versions (organization_id, document_id, version) WHERE archived_at IS NULL;

-- One-time archiving of the versions of documents that were deleted before
-- versions were archived: the server does it once per organization at start and
-- records it here.
CREATE TABLE IF NOT EXISTS document_version_backfill (
    organization_id INTEGER PRIMARY KEY REFERENCES organizations(id) ON DELETE CASCADE,
    done_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE document_version_backfill ENABLE ROW LEVEL SECURITY;
DO $$ BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_policies
                    WHERE tablename = 'document_version_backfill' AND policyname = 'tenant_isolation') THEN
        CREATE POLICY tenant_isolation ON document_version_backfill
            USING (organization_id = current_setting('app.current_org_id', true)::INTEGER)
            WITH CHECK (organization_id = current_setting('app.current_org_id', true)::INTEGER);
    END IF;
END $$;

-- #526: access log of the trust center. One append-only row per sign-in, NDA
-- acceptance, gated view or download, and per manager action on a visitor.
-- visitor_id has no foreign key: the row outlives the visitor (erasing a
-- visitor blanks the ip and keeps the rest). The item and the version served are
-- snapshots, so the row stays true after an unpublish or a delete; commit_hash
-- and file_path locate the served bytes in git, which stay provable if the
-- document_versions row is overwritten later under the same label. There is
-- deliberately no user_agent column. The last five actions are written by the
-- access request flow (#527); they are listed now so the CHECK never widens.
ALTER TABLE trust_center_settings ADD COLUMN IF NOT EXISTS access_log_retention_years INTEGER NOT NULL DEFAULT 3;
ALTER TABLE trust_center_settings DROP CONSTRAINT IF EXISTS trust_center_settings_access_log_retention_years_check;
ALTER TABLE trust_center_settings ADD CONSTRAINT trust_center_settings_access_log_retention_years_check
    CHECK (access_log_retention_years BETWEEN 1 AND 10);

CREATE TABLE IF NOT EXISTS trust_access_log (
    id              BIGSERIAL PRIMARY KEY,
    organization_id INTEGER NOT NULL REFERENCES organizations(id) ON DELETE CASCADE,
    visitor_id      BIGINT,
    action          TEXT NOT NULL,
    actor           TEXT,
    item_kind       TEXT NOT NULL DEFAULT '',
    item_public_id  UUID,
    item_ref        TEXT NOT NULL DEFAULT '',
    item_title      TEXT NOT NULL DEFAULT '',
    version_id      BIGINT,
    version         TEXT NOT NULL DEFAULT '',
    content_hash    TEXT NOT NULL DEFAULT '',
    commit_hash     TEXT NOT NULL DEFAULT '',
    file_path       TEXT NOT NULL DEFAULT '',
    file_name       TEXT NOT NULL DEFAULT '',
    file_sha256     TEXT NOT NULL DEFAULT '',
    ip              TEXT NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE trust_access_log DROP CONSTRAINT IF EXISTS trust_access_log_action_check;
ALTER TABLE trust_access_log ADD CONSTRAINT trust_access_log_action_check
    CHECK (action IN ('signed_in','nda_accepted','nda_skipped','viewed','downloaded','blocked','unblocked',
                      'sessions_revoked','erased','requested','approved','denied','expired','revoked'));
CREATE INDEX IF NOT EXISTS idx_trust_access_log_org_time
    ON trust_access_log(organization_id, created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_trust_access_log_visitor
    ON trust_access_log(organization_id, visitor_id);

ALTER TABLE trust_access_log ENABLE ROW LEVEL SECURITY;
DO $$ BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_policies
                    WHERE tablename = 'trust_access_log' AND policyname = 'tenant_isolation') THEN
        CREATE POLICY tenant_isolation ON trust_access_log
            USING (organization_id = current_setting('app.current_org_id', true)::INTEGER)
            WITH CHECK (organization_id = current_setting('app.current_org_id', true)::INTEGER);
    END IF;
END $$;

-- The one definition of "older than the retention": the organization's
-- access_log_retention_years (3 without a settings row). The append-only trigger
-- below and the purge both use it, so they share one definition of "old". (Each
-- evaluation reads the setting with its own snapshot: a retention changed while
-- a purge runs can make the trigger refuse a row the purge selected; the next run
-- deletes it.)
CREATE OR REPLACE FUNCTION trust_access_log_cutoff(p_org INTEGER) RETURNS timestamptz AS $$
    SELECT now() - make_interval(years => COALESCE(
        (SELECT access_log_retention_years FROM trust_center_settings WHERE organization_id = p_org), 3));
$$ LANGUAGE sql STABLE;

-- Append-only. An UPDATE may only blank the ip (erasing a visitor); every other
-- column must stay as it is. A DELETE is allowed for a row past the retention,
-- and when the organization row is gone (ON DELETE CASCADE from an organization
-- delete); anything else is refused. Raises insufficient_privilege (42501).
CREATE OR REPLACE FUNCTION trust_access_log_append_only() RETURNS trigger AS $$
BEGIN
    IF TG_OP = 'UPDATE' THEN
        IF NEW.ip = '' AND
           (NEW.id, NEW.organization_id, NEW.visitor_id, NEW.action, NEW.actor, NEW.item_kind,
            NEW.item_public_id, NEW.item_ref, NEW.item_title, NEW.version_id, NEW.version,
            NEW.content_hash, NEW.commit_hash, NEW.file_path, NEW.file_name, NEW.file_sha256, NEW.created_at)
           IS NOT DISTINCT FROM
           (OLD.id, OLD.organization_id, OLD.visitor_id, OLD.action, OLD.actor, OLD.item_kind,
            OLD.item_public_id, OLD.item_ref, OLD.item_title, OLD.version_id, OLD.version,
            OLD.content_hash, OLD.commit_hash, OLD.file_path, OLD.file_name, OLD.file_sha256, OLD.created_at) THEN
            RETURN NEW;
        END IF;
        RAISE EXCEPTION 'trust_access_log is append-only: only ip may be blanked'
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    IF OLD.created_at < trust_access_log_cutoff(OLD.organization_id)
       OR NOT EXISTS (SELECT 1 FROM organizations WHERE id = OLD.organization_id) THEN
        RETURN OLD;
    END IF;
    RAISE EXCEPTION 'trust_access_log is append-only: rows are deleted only after the retention'
        USING ERRCODE = 'insufficient_privilege';
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS trust_access_log_append_only ON trust_access_log;
CREATE TRIGGER trust_access_log_append_only
    BEFORE UPDATE OR DELETE ON trust_access_log
    FOR EACH ROW EXECUTE FUNCTION trust_access_log_append_only();

-- TRUNCATE skips row triggers, so the log needs a statement trigger of its own.
CREATE OR REPLACE FUNCTION trust_access_log_no_truncate() RETURNS trigger AS $$
BEGIN
    RAISE EXCEPTION 'trust_access_log is append-only: it cannot be truncated'
        USING ERRCODE = 'insufficient_privilege';
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS trust_access_log_no_truncate ON trust_access_log;
CREATE TRIGGER trust_access_log_no_truncate
    BEFORE TRUNCATE ON trust_access_log
    FOR EACH STATEMENT EXECUTE FUNCTION trust_access_log_no_truncate();

-- #527: access requests for restricted trust center items. A visitor asks for
-- one or more restricted items; a manager approves or denies each item on its
-- own, an approval may carry an end date. The request row holds the visitor's
-- reason and message, so it references the visitor with a composite key and
-- goes with them when they are erased. Each requested item is a row of its own
-- (trust_access_request_items): its status is where the decision lives, and the
-- request's own status is derived from its items, never stored. The item
-- reference is ON DELETE SET NULL: unpublishing an item orphans the request item
-- (a grant stops working), and publishing the same document again mints a new
-- item that no old grant covers. The kind, reference and title are snapshots
-- taken when the request was made, so the row still reads after that.
-- expires_at is only meaningful for an approved item (NULL = no end date). It
-- is checked at read time; a cron only marks the row expired and logs it.
CREATE TABLE IF NOT EXISTS trust_access_requests (
    id              BIGSERIAL PRIMARY KEY,
    organization_id INTEGER NOT NULL REFERENCES organizations(id) ON DELETE CASCADE,
    visitor_id      BIGINT NOT NULL,
    reason          TEXT NOT NULL,
    message         TEXT NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE trust_access_requests DROP CONSTRAINT IF EXISTS trust_access_requests_visitor_fk;
ALTER TABLE trust_access_requests ADD CONSTRAINT trust_access_requests_visitor_fk
    FOREIGN KEY (organization_id, visitor_id) REFERENCES trust_visitors(organization_id, id) ON DELETE CASCADE;
ALTER TABLE trust_access_requests DROP CONSTRAINT IF EXISTS trust_access_requests_reason_check;
ALTER TABLE trust_access_requests ADD CONSTRAINT trust_access_requests_reason_check
    CHECK (reason IN ('existing_customer','prospective_customer','auditor','other'));
ALTER TABLE trust_access_requests DROP CONSTRAINT IF EXISTS trust_access_requests_message_check;
ALTER TABLE trust_access_requests ADD CONSTRAINT trust_access_requests_message_check
    CHECK (length(message) <= 2000);
CREATE INDEX IF NOT EXISTS idx_trust_access_requests_org_created
    ON trust_access_requests(organization_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_trust_access_requests_org_visitor
    ON trust_access_requests(organization_id, visitor_id);

CREATE TABLE IF NOT EXISTS trust_access_request_items (
    id              BIGSERIAL PRIMARY KEY,
    request_id      BIGINT NOT NULL REFERENCES trust_access_requests(id) ON DELETE CASCADE,
    organization_id INTEGER NOT NULL REFERENCES organizations(id) ON DELETE CASCADE,
    -- Copied from the request: the grant lookup and the one-pending-per-item
    -- index work on the visitor without a join.
    visitor_id      BIGINT NOT NULL,
    item_id         BIGINT REFERENCES trust_center_items(id) ON DELETE SET NULL,
    item_kind       TEXT NOT NULL DEFAULT '',
    item_ref        TEXT NOT NULL DEFAULT '',
    item_title      TEXT NOT NULL DEFAULT '',
    status          TEXT NOT NULL DEFAULT 'pending',
    expires_at      TIMESTAMPTZ,
    decided_by      TEXT,
    decided_at      TIMESTAMPTZ,
    revoked_by      TEXT,
    revoked_at      TIMESTAMPTZ,
    expired_at      TIMESTAMPTZ
);
ALTER TABLE trust_access_request_items DROP CONSTRAINT IF EXISTS trust_access_request_items_status_check;
ALTER TABLE trust_access_request_items ADD CONSTRAINT trust_access_request_items_status_check
    CHECK (status IN ('pending','approved','denied','revoked','expired'));
-- A visitor has at most one pending row per item, across all their requests: a
-- repeat request for a pending item merges into it.
CREATE UNIQUE INDEX IF NOT EXISTS uq_trust_access_request_items_pending
    ON trust_access_request_items(organization_id, visitor_id, item_id) WHERE status = 'pending';
CREATE INDEX IF NOT EXISTS idx_trust_access_request_items_grant
    ON trust_access_request_items(organization_id, visitor_id, item_id) WHERE status = 'approved';
CREATE INDEX IF NOT EXISTS idx_trust_access_request_items_request
    ON trust_access_request_items(request_id);
CREATE INDEX IF NOT EXISTS idx_trust_access_request_items_item
    ON trust_access_request_items(item_id) WHERE item_id IS NOT NULL;
-- The expiry sweep looks for approved rows past their end date.
CREATE INDEX IF NOT EXISTS idx_trust_access_request_items_expiry
    ON trust_access_request_items(expires_at) WHERE status = 'approved' AND expires_at IS NOT NULL;

-- A request made before the visitor's address is verified. It lives exactly as
-- long as the sign-in link it was sent with (the link prune deletes it with the
-- link) and turns into a real request only when that link is redeemed. It is
-- never read as a request: nothing lists it and it creates no visitor.
CREATE TABLE IF NOT EXISTS trust_access_request_drafts (
    id               BIGSERIAL PRIMARY KEY,
    organization_id  INTEGER NOT NULL REFERENCES organizations(id) ON DELETE CASCADE,
    link_id          BIGINT NOT NULL UNIQUE REFERENCES trust_visitor_links(id) ON DELETE CASCADE,
    email            TEXT NOT NULL,
    name             TEXT NOT NULL DEFAULT '',
    company          TEXT NOT NULL DEFAULT '',
    reason           TEXT NOT NULL,
    message          TEXT NOT NULL DEFAULT '',
    item_public_ids  UUID[] NOT NULL,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE trust_access_request_drafts DROP CONSTRAINT IF EXISTS trust_access_request_drafts_email_check;
ALTER TABLE trust_access_request_drafts ADD CONSTRAINT trust_access_request_drafts_email_check
    CHECK (email = lower(email) AND length(email) <= 320);
ALTER TABLE trust_access_request_drafts DROP CONSTRAINT IF EXISTS trust_access_request_drafts_text_check;
ALTER TABLE trust_access_request_drafts ADD CONSTRAINT trust_access_request_drafts_text_check
    CHECK (length(name) <= 200 AND length(company) <= 200 AND length(message) <= 2000);
ALTER TABLE trust_access_request_drafts DROP CONSTRAINT IF EXISTS trust_access_request_drafts_reason_check;
ALTER TABLE trust_access_request_drafts ADD CONSTRAINT trust_access_request_drafts_reason_check
    CHECK (reason IN ('existing_customer','prospective_customer','auditor','other'));
ALTER TABLE trust_access_request_drafts DROP CONSTRAINT IF EXISTS trust_access_request_drafts_items_check;
ALTER TABLE trust_access_request_drafts ADD CONSTRAINT trust_access_request_drafts_items_check
    CHECK (cardinality(item_public_ids) BETWEEN 1 AND 20);

ALTER TABLE trust_access_requests ENABLE ROW LEVEL SECURITY;
DO $$ BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_policies
                    WHERE tablename = 'trust_access_requests' AND policyname = 'tenant_isolation') THEN
        CREATE POLICY tenant_isolation ON trust_access_requests
            USING (organization_id = current_setting('app.current_org_id', true)::INTEGER)
            WITH CHECK (organization_id = current_setting('app.current_org_id', true)::INTEGER);
    END IF;
END $$;

ALTER TABLE trust_access_request_items ENABLE ROW LEVEL SECURITY;
DO $$ BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_policies
                    WHERE tablename = 'trust_access_request_items' AND policyname = 'tenant_isolation') THEN
        CREATE POLICY tenant_isolation ON trust_access_request_items
            USING (organization_id = current_setting('app.current_org_id', true)::INTEGER)
            WITH CHECK (organization_id = current_setting('app.current_org_id', true)::INTEGER);
    END IF;
END $$;

ALTER TABLE trust_access_request_drafts ENABLE ROW LEVEL SECURITY;
DO $$ BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_policies
                    WHERE tablename = 'trust_access_request_drafts' AND policyname = 'tenant_isolation') THEN
        CREATE POLICY tenant_isolation ON trust_access_request_drafts
            USING (organization_id = current_setting('app.current_org_id', true)::INTEGER)
            WITH CHECK (organization_id = current_setting('app.current_org_id', true)::INTEGER);
    END IF;
END $$;

-- #571: which logo variant (svg or png) the web shows when an organization has
-- both. Set by the branding upload; any other value is ignored when reading.
INSERT INTO settings (key, description, category, default_value, sensitive) VALUES
    ('branding_logo_active', 'Logo variant shown on the web when both svg and png are stored (svg or png)', 'branding', NULL, false)
ON CONFLICT (key) DO NOTHING;
