package db

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Trust center access levels. public items are readable by anyone, gated ones
// after the visitor identifies themselves, restricted ones only with an
// explicit grant. This layer stores the level; enforcement belongs to the
// handlers that serve item content.
const (
	TrustAccessPublic     = "public"
	TrustAccessGated      = "gated"
	TrustAccessRestricted = "restricted"
)

// Trust center item kinds.
const (
	TrustKindDocument      = "document"
	TrustKindCertification = "certification"
	TrustKindSubprocessor  = "subprocessor"
	TrustKindCard          = "card"
	TrustKindFAQ           = "faq"
	TrustKindUpdate        = "update"
)

var trustAccessLevels = map[string]bool{
	TrustAccessPublic: true, TrustAccessGated: true, TrustAccessRestricted: true,
}

var trustKinds = map[string]bool{
	TrustKindDocument: true, TrustKindCertification: true, TrustKindSubprocessor: true,
	TrustKindCard: true, TrustKindFAQ: true, TrustKindUpdate: true,
}

var (
	// ErrTrustItemAlreadyPublished: the (kind, reference) pair is already
	// published in the organization.
	ErrTrustItemAlreadyPublished = errors.New("this item is already published in the trust center")
	// ErrTrustItemNotFound: no item with that id in the organization.
	ErrTrustItemNotFound = errors.New("trust center item not found")
	// ErrTrustCenterInvalid wraps every validation failure, so callers can map
	// it to a 400 with errors.Is.
	ErrTrustCenterInvalid = errors.New("invalid trust center value")
)

// TrustCenterSettings is an organization's trust center configuration. The
// zero value for an organization that never configured it is disabled.
type TrustCenterSettings struct {
	OrganizationID     int
	Enabled            bool
	Title              string
	OverviewDocumentID *string
	SecurityContact    string
	DefaultAccessLevel string
	UpdatedAt          Epoch
	UpdatedBy          *string
	// BlockedEmailDomains: nil = the built-in list of personal providers, a
	// list = the organization's own, empty = every domain may sign in.
	BlockedEmailDomains []string
	// PrivacyNoticeURL is shown to visitors who sign in; empty = none.
	PrivacyNoticeURL string
	// NDADocumentID names the document whose last approved version a visitor
	// accepts before reading a gated item; nil = no NDA (#525). It is never
	// cleared when the document is retired or deleted.
	NDADocumentID *string
	// NDASkipDomains are the email domains that need not accept the NDA:
	// "example.com" is that domain only, "*.example.com" any subdomain.
	NDASkipDomains []string
	// AccessLogRetentionYears is how long access log rows are kept, 1 to 10
	// (#526); 3 when the organization never set it.
	AccessLogRetentionYears int
}

// Bounds of the access log retention, in years; the default is the column's.
const (
	TrustAccessLogRetentionDefault = 3
	TrustAccessLogRetentionMin     = 1
	TrustAccessLogRetentionMax     = 10
)

// TrustCenterItem is one published item. Reference is internal (a document_id,
// a register id, ...) and must not be shown to anonymous visitors; PublicID is
// the identifier safe to expose.
type TrustCenterItem struct {
	ID             int64
	PublicID       string
	OrganizationID int
	Kind           string
	Reference      string
	AccessLevel    string
	Section        string
	SortOrder      int
	PublishedBy    string
	PublishedAt    Epoch
	UpdatedAt      Epoch
	// HiddenAt is set when the item's source was retired or deleted; a hidden
	// item is not served until it is published again.
	HiddenAt     *Epoch
	HiddenReason string
}

// Reasons an item can be hidden.
const (
	TrustHiddenRetired = "retired"
	TrustHiddenDeleted = "deleted"
	// A subprocessor's supplier was terminated, or no longer has data access (#522).
	TrustHiddenTerminated   = "terminated"
	TrustHiddenNoDataAccess = "no_data_access"
)

const trustItemColumns = `id, public_id::text, organization_id, kind, reference, access_level,
		       section, sort_order, published_by, published_at, updated_at,
		       hidden_at, COALESCE(hidden_reason, '')`

func scanTrustItem(row pgx.Row) (*TrustCenterItem, error) {
	var it TrustCenterItem
	var hidden *time.Time
	if err := row.Scan(&it.ID, &it.PublicID, &it.OrganizationID, &it.Kind, &it.Reference,
		&it.AccessLevel, &it.Section, &it.SortOrder, &it.PublishedBy, &it.PublishedAt, &it.UpdatedAt,
		&hidden, &it.HiddenReason); err != nil {
		return nil, err
	}
	if hidden != nil {
		it.HiddenAt = &Epoch{Time: *hidden}
	}
	return &it, nil
}

func trustInvalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrTrustCenterInvalid, fmt.Sprintf(format, args...))
}

// GetTrustCenterSettings returns the organization's settings. An organization
// with no row gets the defaults (disabled), not an error.
func (d *DB) GetTrustCenterSettings(ctx context.Context, orgID int) (*TrustCenterSettings, error) {
	s := &TrustCenterSettings{OrganizationID: orgID}
	err := d.pool.QueryRow(ctx, `
		SELECT enabled, title, overview_document_id, security_contact,
		       default_access_level, updated_at, updated_by,
		       blocked_email_domains, privacy_notice_url,
		       nda_document_id, nda_skip_domains, access_log_retention_years
		FROM trust_center_settings WHERE organization_id = $1
	`, orgID).Scan(&s.Enabled, &s.Title, &s.OverviewDocumentID, &s.SecurityContact,
		&s.DefaultAccessLevel, &s.UpdatedAt, &s.UpdatedBy,
		&s.BlockedEmailDomains, &s.PrivacyNoticeURL,
		&s.NDADocumentID, &s.NDASkipDomains, &s.AccessLogRetentionYears)
	if errors.Is(err, pgx.ErrNoRows) {
		return &TrustCenterSettings{OrganizationID: orgID, DefaultAccessLevel: TrustAccessGated, AccessLogRetentionYears: TrustAccessLogRetentionDefault}, nil
	}
	if err != nil {
		return nil, err
	}
	return s, nil
}

// UpsertTrustCenterSettings creates or replaces the organization's settings.
func (d *DB) UpsertTrustCenterSettings(ctx context.Context, orgID int, s *TrustCenterSettings, actor string) error {
	if !trustAccessLevels[s.DefaultAccessLevel] {
		return trustInvalid("default_access_level %q", s.DefaultAccessLevel)
	}
	if len(s.Title) > 200 {
		return trustInvalid("title is longer than 200 characters")
	}
	if len(s.SecurityContact) > 320 {
		return trustInvalid("security_contact is longer than 320 characters")
	}
	return d.WithOrgTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			INSERT INTO trust_center_settings
				(organization_id, enabled, title, overview_document_id, security_contact,
				 default_access_level, updated_at, updated_by)
			VALUES ($1, $2, $3, $4, $5, $6, now(), $7)
			ON CONFLICT (organization_id) DO UPDATE SET
				enabled = EXCLUDED.enabled, title = EXCLUDED.title,
				overview_document_id = EXCLUDED.overview_document_id,
				security_contact = EXCLUDED.security_contact,
				default_access_level = EXCLUDED.default_access_level,
				updated_at = now(), updated_by = EXCLUDED.updated_by
			RETURNING updated_at
		`, orgID, s.Enabled, s.Title, s.OverviewDocumentID, s.SecurityContact,
			s.DefaultAccessLevel, nilIfEmpty(actor)).Scan(&s.UpdatedAt)
	})
}

// PublishTrustCenterItem publishes an item and records it in the changelog in
// the same transaction. Publishing a (kind, reference) pair that is already
// published returns ErrTrustItemAlreadyPublished. A new item goes last among
// the organization's items of its kind: item.SortOrder is ignored and set to
// the stored value.
func (d *DB) PublishTrustCenterItem(ctx context.Context, orgID int, item *TrustCenterItem, actor string) error {
	if !trustKinds[item.Kind] {
		return trustInvalid("kind %q", item.Kind)
	}
	if !trustAccessLevels[item.AccessLevel] {
		return trustInvalid("access_level %q", item.AccessLevel)
	}
	if n := len(item.Reference); n < 1 || n > 200 {
		return trustInvalid("reference must be 1 to 200 characters")
	}
	if len(item.Section) > 100 {
		return trustInvalid("section is longer than 100 characters")
	}
	if actor == "" {
		return trustInvalid("actor is required")
	}
	err := d.WithOrgTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		return publishTrustCenterItemTx(ctx, tx, orgID, item, actor)
	})
	return mapTrustAlreadyPublished(err)
}

// mapTrustAlreadyPublished turns the unique-violation of (org, kind, reference)
// into ErrTrustItemAlreadyPublished.
func mapTrustAlreadyPublished(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "trust_center_items_organization_id_kind_reference_key" {
		return ErrTrustItemAlreadyPublished
	}
	return err
}

// publishTrustCenterItemTx inserts the item and its changelog row inside tx,
// for callers that must lock the thing being published in the same transaction.
func publishTrustCenterItemTx(ctx context.Context, tx pgx.Tx, orgID int, item *TrustCenterItem, actor string) error {
	err := tx.QueryRow(ctx, `
		INSERT INTO trust_center_items
			(organization_id, kind, reference, access_level, section, sort_order, published_by)
		VALUES ($1, $2, $3, $4, $5,
			(SELECT COALESCE(MAX(sort_order), 0) + 1 FROM trust_center_items
			 WHERE organization_id = $1 AND kind = $2), $6)
		RETURNING id, public_id::text, published_at, updated_at, sort_order
	`, orgID, item.Kind, item.Reference, item.AccessLevel, item.Section,
		actor).Scan(&item.ID, &item.PublicID, &item.PublishedAt, &item.UpdatedAt, &item.SortOrder)
	if err != nil {
		return err
	}
	item.OrganizationID = orgID
	item.PublishedBy = actor
	ref := item.Kind + ":" + item.Reference
	return LogChangeTx(ctx, tx, orgID, &ChangelogEntry{
		EntityType: "trust_center_item", EntityID: item.ID, Action: "create",
		NewValue: &ref, ChangedBy: actor,
	})
}

// TrustMaxCards is the most card items an organization can have.
const TrustMaxCards = 50

var (
	// ErrTrustContentExists: the organization already has a FAQ or updates item.
	ErrTrustContentExists = errors.New("the trust center already has an item of this kind")
	// ErrTrustCardLimit: the organization already has TrustMaxCards card items.
	ErrTrustCardLimit = errors.New("the trust center has the most card items it can have")
	// ErrTrustContentIDTaken: the document id has active recorded versions or a
	// trust item of some kind, so a new document must not reuse it.
	ErrTrustContentIDTaken = errors.New("the document id is already in use")
)

type trustRowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// trustDocIDInUse reports whether docID has active recorded versions or any
// trust item (of any kind, hidden included) in the organization. Archived
// versions do not count: they belong to a document that left the repository and
// no reader serves them. Active versions under an id with no document are
// refused rather than archived here, so a new document is never served them.
func trustDocIDInUse(ctx context.Context, q trustRowQuerier, orgID int, docID string) (bool, error) {
	var used bool
	err := q.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM document_versions WHERE organization_id = $1 AND lower(document_id) = lower($2) AND archived_at IS NULL)
		    OR EXISTS (SELECT 1 FROM trust_center_items WHERE organization_id = $1 AND lower(reference) = lower($2))
	`, orgID, docID).Scan(&used)
	return used, err
}

// TrustDocIDInUse is trustDocIDInUse for callers outside a transaction.
func (d *DB) TrustDocIDInUse(ctx context.Context, orgID int, docID string) (bool, error) {
	return trustDocIDInUse(ctx, d.pool, orgID, docID)
}

// CreateTrustContentItem inserts a card, FAQ or updates item and then calls
// write, all in one transaction: when write fails the item is rolled back, and
// a failed commit afterwards is the only way write's effect can outlive the
// item. A FAQ and an updates item are one per organization and cards are capped
// at TrustMaxCards; both are counted under a lock, so two requests cannot both
// pass. Hidden items count: remove one to make room.
func (d *DB) CreateTrustContentItem(ctx context.Context, orgID int, item *TrustCenterItem, actor string, write func(ctx context.Context) error) error {
	switch item.Kind {
	case TrustKindCard, TrustKindFAQ, TrustKindUpdate:
	default:
		return trustInvalid("kind %q", item.Kind)
	}
	if !trustAccessLevels[item.AccessLevel] {
		return trustInvalid("access_level %q", item.AccessLevel)
	}
	if n := len(item.Reference); n < 1 || n > 200 {
		return trustInvalid("reference must be 1 to 200 characters")
	}
	if actor == "" {
		return trustInvalid("actor is required")
	}
	err := d.WithOrgTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('trust_content_items'), $1::int)`, orgID); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM trust_center_items WHERE organization_id = $1 AND kind = $2`,
			orgID, item.Kind).Scan(&n); err != nil {
			return err
		}
		switch {
		case item.Kind == TrustKindCard && n >= TrustMaxCards:
			return ErrTrustCardLimit
		case item.Kind != TrustKindCard && n > 0:
			return ErrTrustContentExists
		}
		// Checked again under the lock: another request may have used the id
		// since the caller looked.
		if used, err := trustDocIDInUse(ctx, tx, orgID, item.Reference); err != nil {
			return err
		} else if used {
			return ErrTrustContentIDTaken
		}
		if err := publishTrustCenterItemTx(ctx, tx, orgID, item, actor); err != nil {
			return err
		}
		return write(ctx)
	})
	return mapTrustAlreadyPublished(err)
}

// UnpublishTrustCenterItem removes an item and records it in the changelog in
// the same transaction. An id that does not belong to orgID is not found.
func (d *DB) UnpublishTrustCenterItem(ctx context.Context, orgID int, itemID int64, actor string) error {
	return d.WithOrgTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		var kind, reference string
		err := tx.QueryRow(ctx, `
			DELETE FROM trust_center_items WHERE id = $1 AND organization_id = $2
			RETURNING kind, reference
		`, itemID, orgID).Scan(&kind, &reference)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTrustItemNotFound
		}
		if err != nil {
			return err
		}
		ref := kind + ":" + reference
		return LogChangeTx(ctx, tx, orgID, &ChangelogEntry{
			EntityType: "trust_center_item", EntityID: itemID, Action: "delete",
			OldValue: &ref, ChangedBy: actor,
		})
	})
}

// SetTrustCenterItemAccessLevel changes an item's access level and records the
// change in the same transaction. Setting the level it already has writes
// nothing, not even a changelog row.
func (d *DB) SetTrustCenterItemAccessLevel(ctx context.Context, orgID int, itemID int64, level, actor string) error {
	if !trustAccessLevels[level] {
		return trustInvalid("access_level %q", level)
	}
	return d.WithOrgTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		// An item that stops being restricted ends the grants for it. The
		// visitors holding them are locked before the item row (see
		// lockTrustGrantHolders), so the level is read once without a lock first.
		held, err := lockGrantHoldersIfLeavingRestricted(ctx, tx, orgID, itemID, level)
		if err != nil {
			return err
		}
		var old string
		err = tx.QueryRow(ctx, `
			SELECT access_level FROM trust_center_items
			WHERE id = $1 AND organization_id = $2 FOR UPDATE
		`, itemID, orgID).Scan(&old)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTrustItemNotFound
		}
		if err != nil {
			return err
		}
		if old == level {
			return nil
		}
		if old == TrustAccessRestricted {
			if err := endTrustItemGrants(ctx, tx, orgID, itemID, actor, held); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `
			UPDATE trust_center_items SET access_level = $3, updated_at = now()
			WHERE id = $1 AND organization_id = $2
		`, itemID, orgID, level); err != nil {
			return err
		}
		return LogChangeTx(ctx, tx, orgID, &ChangelogEntry{
			EntityType: "trust_center_item", EntityID: itemID, Action: "update",
			Field: "access_level", OldValue: &old, NewValue: &level, ChangedBy: actor,
		})
	})
}

// lockGrantHoldersIfLeavingRestricted reads the item's level without a lock and,
// when the item is restricted and level is not, locks the visitors holding an
// active grant for it. The returned set is empty otherwise; a level that has
// changed by the time the item row is locked is handled by the caller.
func lockGrantHoldersIfLeavingRestricted(ctx context.Context, tx pgx.Tx, orgID int, itemID int64, level string) (map[int64]bool, error) {
	held := map[int64]bool{}
	var cur string
	err := tx.QueryRow(ctx, `SELECT access_level FROM trust_center_items WHERE id = $1 AND organization_id = $2`, itemID, orgID).Scan(&cur)
	if errors.Is(err, pgx.ErrNoRows) {
		return held, nil // the caller answers not found
	}
	if err != nil {
		return nil, err
	}
	if cur == TrustAccessRestricted && level != TrustAccessRestricted {
		if err := lockTrustGrantHolders(ctx, tx, orgID, itemID, held); err != nil {
			return nil, err
		}
	}
	return held, nil
}

// ListPublishedTrustCenterItems returns every item the organization has
// published, whatever its access level, in display order. Hidden items are
// included with their hidden state set; callers that serve visitors skip them.
func (d *DB) ListPublishedTrustCenterItems(ctx context.Context, orgID int) ([]TrustCenterItem, error) {
	rows, err := d.pool.Query(ctx, `
		SELECT `+trustItemColumns+`
		FROM trust_center_items
		WHERE organization_id = $1
		ORDER BY section, sort_order, published_at, id
	`, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []TrustCenterItem{}
	for rows.Next() {
		it, err := scanTrustItem(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, *it)
	}
	return items, rows.Err()
}

var trustUUID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// GetTrustCenterItemByPublicID returns the item of the given kind with that
// public id in the organization. An id that is not a UUID, or that belongs to
// another organization, is ErrTrustItemNotFound.
func (d *DB) GetTrustCenterItemByPublicID(ctx context.Context, orgID int, kind, publicID string) (*TrustCenterItem, error) {
	if !trustUUID.MatchString(publicID) {
		return nil, ErrTrustItemNotFound
	}
	it, err := scanTrustItem(d.pool.QueryRow(ctx, `
		SELECT `+trustItemColumns+`
		FROM trust_center_items
		WHERE organization_id = $1 AND kind = $2 AND public_id = $3::uuid
	`, orgID, kind, publicID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrTrustItemNotFound
	}
	return it, err
}

// GetTrustCenterItem returns the organization's item with that public id, of
// any kind. An id that is not a UUID, or belongs to another organization, is
// ErrTrustItemNotFound.
func (d *DB) GetTrustCenterItem(ctx context.Context, orgID int, publicID string) (*TrustCenterItem, error) {
	if !trustUUID.MatchString(publicID) {
		return nil, ErrTrustItemNotFound
	}
	it, err := scanTrustItem(d.pool.QueryRow(ctx, `
		SELECT `+trustItemColumns+`
		FROM trust_center_items
		WHERE organization_id = $1 AND public_id = $2::uuid
	`, orgID, publicID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrTrustItemNotFound
	}
	return it, err
}

// GetTrustCenterItemByReference returns the item of the given kind published
// for reference (for a document, its lowercase document_id).
func (d *DB) GetTrustCenterItemByReference(ctx context.Context, orgID int, kind, reference string) (*TrustCenterItem, error) {
	it, err := scanTrustItem(d.pool.QueryRow(ctx, `
		SELECT `+trustItemColumns+`
		FROM trust_center_items
		WHERE organization_id = $1 AND kind = $2 AND reference = $3
	`, orgID, kind, reference))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrTrustItemNotFound
	}
	return it, err
}

// HideTrustCenterItem marks an item hidden (a Trust center hidden reason) and
// records it in the changelog in the same transaction. An item that is already
// hidden is left alone and writes nothing. actor may be "system" when a read
// path notices the source is gone.
func (d *DB) HideTrustCenterItem(ctx context.Context, orgID int, itemID int64, reason, actor string) error {
	switch reason {
	case TrustHiddenRetired, TrustHiddenDeleted, TrustHiddenTerminated, TrustHiddenNoDataAccess:
	default:
		return trustInvalid("hidden reason %q", reason)
	}
	return d.WithOrgTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		var exists bool
		if err := tx.QueryRow(ctx, `
			SELECT true FROM trust_center_items WHERE id = $1 AND organization_id = $2 FOR UPDATE
		`, itemID, orgID).Scan(&exists); errors.Is(err, pgx.ErrNoRows) {
			return ErrTrustItemNotFound
		} else if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `
			UPDATE trust_center_items SET hidden_at = now(), hidden_reason = $3, updated_at = now()
			WHERE id = $1 AND organization_id = $2 AND hidden_at IS NULL
		`, itemID, orgID, reason)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return nil
		}
		empty := ""
		return LogChangeTx(ctx, tx, orgID, &ChangelogEntry{
			EntityType: "trust_center_item", EntityID: itemID, Action: "update",
			Field: "hidden", OldValue: &empty, NewValue: &reason, ChangedBy: actor,
		})
	})
}

// RepublishTrustCenterItem clears an item's hidden state and makes it live
// again at level, as published now by actor. The public id is kept. The
// changelog records the fields that changed.
func (d *DB) RepublishTrustCenterItem(ctx context.Context, orgID int, itemID int64, level, actor string) error {
	if !trustAccessLevels[level] {
		return trustInvalid("access_level %q", level)
	}
	if actor == "" {
		return trustInvalid("actor is required")
	}
	return d.WithOrgTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		return republishTrustCenterItemTx(ctx, tx, orgID, itemID, level, actor)
	})
}

// republishTrustCenterItemTx is RepublishTrustCenterItem inside a caller's
// transaction, for callers that must lock the thing being published first.
func republishTrustCenterItemTx(ctx context.Context, tx pgx.Tx, orgID int, itemID int64, level, actor string) error {
	held, err := lockGrantHoldersIfLeavingRestricted(ctx, tx, orgID, itemID, level)
	if err != nil {
		return err
	}
	var oldLevel, oldHidden string
	err = tx.QueryRow(ctx, `
		SELECT access_level, COALESCE(hidden_reason, '') FROM trust_center_items
		WHERE id = $1 AND organization_id = $2 FOR UPDATE
	`, itemID, orgID).Scan(&oldLevel, &oldHidden)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrTrustItemNotFound
	}
	if err != nil {
		return err
	}
	if oldLevel == TrustAccessRestricted && level != TrustAccessRestricted {
		if err := endTrustItemGrants(ctx, tx, orgID, itemID, actor, held); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `
		UPDATE trust_center_items
		SET hidden_at = NULL, hidden_reason = NULL, access_level = $3,
		    published_at = now(), published_by = $4, updated_at = now()
		WHERE id = $1 AND organization_id = $2
	`, itemID, orgID, level, actor); err != nil {
		return err
	}
	if oldHidden != "" {
		empty := ""
		if err := LogChangeTx(ctx, tx, orgID, &ChangelogEntry{
			EntityType: "trust_center_item", EntityID: itemID, Action: "update",
			Field: "hidden", OldValue: &oldHidden, NewValue: &empty, ChangedBy: actor,
		}); err != nil {
			return err
		}
	}
	if oldLevel != level {
		return LogChangeTx(ctx, tx, orgID, &ChangelogEntry{
			EntityType: "trust_center_item", EntityID: itemID, Action: "update",
			Field: "access_level", OldValue: &oldLevel, NewValue: &level, ChangedBy: actor,
		})
	}
	return nil
}

// ClearTrustCenterOverviewDocument clears the overview document setting when it
// names docID (compared case-insensitively) and records the change in the
// changelog in the same transaction. It reports whether it cleared anything: a
// setting that names another document, or none, is left alone and writes
// nothing, so a repeat call is a no-op. reason is retired or deleted; actor
// may be "system" when a read path notices the document is gone.
func (d *DB) ClearTrustCenterOverviewDocument(ctx context.Context, orgID int, docID, reason, actor string) (bool, error) {
	if reason != TrustHiddenRetired && reason != TrustHiddenDeleted {
		return false, trustInvalid("clear reason %q", reason)
	}
	cleared := false
	err := d.WithOrgTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		var old string
		err := tx.QueryRow(ctx, `
			SELECT overview_document_id FROM trust_center_settings
			WHERE organization_id = $1 AND overview_document_id IS NOT NULL
			  AND lower(overview_document_id) = lower($2) FOR UPDATE
		`, orgID, docID).Scan(&old)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE trust_center_settings
			SET overview_document_id = NULL, updated_at = now(), updated_by = $2
			WHERE organization_id = $1
		`, orgID, nilIfEmpty(actor)); err != nil {
			return err
		}
		cleared = true
		empty := ""
		return LogChangeTx(ctx, tx, orgID, &ChangelogEntry{
			EntityType: "trust_center_settings", EntityID: int64(orgID), Action: "update",
			Field: "overview_document_id", OldValue: &old, NewValue: &empty,
			ChangedBy: actor, Reason: reason,
		})
	})
	if err != nil {
		return false, err
	}
	return cleared, nil
}

// ErrTrustOrderStale: the ids given for a reorder are not exactly the
// organization's items of that kind, so the caller worked from an old list.
var ErrTrustOrderStale = errors.New("the trust center items changed since the list was read")

// ReorderTrustCenterItems sets sort_order to 1..n following publicIDs for the
// organization's items of kind, hidden ones included. publicIDs must be exactly
// that set with no duplicates, else ErrTrustOrderStale and nothing is written.
// The rows are locked for the check and the write, so a concurrent publish or
// unpublish cannot slip between them. Reordering is not logged.
func (d *DB) ReorderTrustCenterItems(ctx context.Context, orgID int, kind string, publicIDs []string) error {
	if !trustKinds[kind] {
		return trustInvalid("kind %q", kind)
	}
	return d.WithOrgTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT id, public_id::text, sort_order, hidden_at IS NOT NULL FROM trust_center_items
			WHERE organization_id = $1 AND kind = $2 ORDER BY id FOR UPDATE
		`, orgID, kind)
		if err != nil {
			return err
		}
		byPublic := map[string]int64{}
		oldOrder := map[int64]int{}
		hidden := map[int64]bool{}
		for rows.Next() {
			var id int64
			var pub string
			var order int
			var isHidden bool
			if err := rows.Scan(&id, &pub, &order, &isHidden); err != nil {
				rows.Close()
				return err
			}
			byPublic[pub] = id
			oldOrder[id] = order
			hidden[id] = isHidden
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(publicIDs) != len(byPublic) {
			return ErrTrustOrderStale
		}
		internal := make([]int64, 0, len(publicIDs))
		seen := map[string]bool{}
		for _, pub := range publicIDs {
			pub = strings.ToLower(pub)
			id, ok := byPublic[pub]
			if !ok || seen[pub] {
				return ErrTrustOrderStale
			}
			seen[pub] = true
			internal = append(internal, id)
		}
		if len(internal) == 0 {
			return nil
		}
		// Visitors only see the visible items, so only a change in their relative
		// order counts: not moving hidden items, not closing gaps in sort_order.
		visibleBefore := make([]int64, 0, len(internal))
		for id := range oldOrder {
			if !hidden[id] {
				visibleBefore = append(visibleBefore, id)
			}
		}
		sort.Slice(visibleBefore, func(i, j int) bool {
			a, b := visibleBefore[i], visibleBefore[j]
			if oldOrder[a] != oldOrder[b] {
				return oldOrder[a] < oldOrder[b]
			}
			return a < b
		})
		visibleAfter := make([]int64, 0, len(visibleBefore))
		for _, id := range internal {
			if !hidden[id] {
				visibleAfter = append(visibleAfter, id)
			}
		}
		changed := !slices.Equal(visibleBefore, visibleAfter)
		if _, err = tx.Exec(ctx, `
			UPDATE trust_center_items AS t SET sort_order = o.pos
			FROM unnest($3::bigint[]) WITH ORDINALITY AS o(id, pos)
			WHERE t.id = o.id AND t.organization_id = $1 AND t.kind = $2
		`, orgID, kind, internal); err != nil {
			return err
		}
		// The subprocessor order is visible to visitors, so a real change moves
		// "last changed" (#522).
		if kind == TrustKindSubprocessor && changed {
			return bumpSubprocessorsChangedTx(ctx, tx, orgID)
		}
		return nil
	})
}

// TrustCenterSettingsPatch is a partial update of the settings: a nil field is
// left alone. OverviewDocumentID is set when SetOverview is true; a nil value
// then clears it.
type TrustCenterSettingsPatch struct {
	Enabled            *bool
	Title              *string
	SecurityContact    *string
	DefaultAccessLevel *string
	SetOverview        bool
	OverviewDocumentID *string
	// SetBlockedEmailDomains applies BlockedEmailDomains: nil then means "back
	// to the built-in list" (column NULL), an empty list allows every domain.
	// The list must already be normalised (NormalizeBlockedEmailDomains).
	SetBlockedEmailDomains bool
	BlockedEmailDomains    []string
	// PrivacyNoticeURL is validated here; "" clears it.
	PrivacyNoticeURL *string
	// SetNDA applies NDADocumentID: nil (or "") then clears the NDA (#525).
	SetNDA        bool
	NDADocumentID *string
	// SetNDASkipDomains applies NDASkipDomains (normalised here); nil or an
	// empty list clears it.
	SetNDASkipDomains bool
	NDASkipDomains    []string
	// AccessLogRetentionYears (1 to 10) is applied when not nil.
	AccessLogRetentionYears *int
}

// maxBlockedEmailDomains caps an organization's own domain list.
const maxBlockedEmailDomains = 500

// NormalizeBlockedEmailDomains trims, lower-cases, strips a leading "@",
// de-duplicates and sorts the entries. It refuses an empty entry, one with an
// "@", whitespace or "/" in it, one without a dot or longer than 253
// characters, and a list of more than 500. The result is never nil, so an
// empty input stays "allow every domain" rather than "built-in list".
func NormalizeBlockedEmailDomains(in []string) ([]string, error) {
	if len(in) > maxBlockedEmailDomains {
		return nil, trustInvalid("more than %d blocked email domains", maxBlockedEmailDomains)
	}
	seen := map[string]bool{}
	out := []string{}
	for _, raw := range in {
		d := strings.ToLower(strings.TrimSpace(raw))
		d = strings.TrimPrefix(d, "@")
		if d == "" || len(d) > 253 || !strings.Contains(d, ".") || strings.ContainsAny(d, "@/") ||
			strings.IndexFunc(d, unicode.IsSpace) >= 0 {
			return nil, trustInvalid("blocked email domain %q", raw)
		}
		if !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	sort.Strings(out)
	return out, nil
}

// validatePrivacyNoticeURL accepts "" or an absolute http(s) URL with a host.
func validatePrivacyNoticeURL(u string) error {
	if u == "" {
		return nil
	}
	if len(u) > 2000 {
		return trustInvalid("privacy_notice_url is longer than 2000 characters")
	}
	p, err := url.Parse(u)
	if err != nil || (p.Scheme != "http" && p.Scheme != "https") || p.Hostname() == "" || strings.IndexFunc(u, unicode.IsSpace) >= 0 {
		return trustInvalid("privacy_notice_url must be an absolute http or https URL")
	}
	return nil
}

// domainsLog renders a domain list for the changelog; nil is the built-in list.
func domainsLog(l []string) string {
	if l == nil {
		return "(default)"
	}
	return strings.Join(l, ",")
}

// UpdateTrustCenterSettings applies patch to the organization's settings and
// returns the result. It reads, compares and writes under a row lock in one
// transaction and writes one changelog row per changed field (field name =
// column name, values as strings). A patch that changes nothing writes nothing,
// not even a row for an organization that never configured the trust center.
func (d *DB) UpdateTrustCenterSettings(ctx context.Context, orgID int, p TrustCenterSettingsPatch, actor string) (*TrustCenterSettings, error) {
	if p.DefaultAccessLevel != nil && !trustAccessLevels[*p.DefaultAccessLevel] {
		return nil, trustInvalid("default_access_level %q", *p.DefaultAccessLevel)
	}
	if p.Title != nil && len(*p.Title) > 200 {
		return nil, trustInvalid("title is longer than 200 characters")
	}
	if p.SecurityContact != nil && len(*p.SecurityContact) > 320 {
		return nil, trustInvalid("security_contact is longer than 320 characters")
	}
	if p.PrivacyNoticeURL != nil {
		if err := validatePrivacyNoticeURL(*p.PrivacyNoticeURL); err != nil {
			return nil, err
		}
	}
	if p.SetBlockedEmailDomains && p.BlockedEmailDomains != nil {
		norm, err := NormalizeBlockedEmailDomains(p.BlockedEmailDomains)
		if err != nil {
			return nil, err
		}
		p.BlockedEmailDomains = norm
	}
	if p.SetNDASkipDomains {
		norm, err := NormalizeNDASkipDomains(p.NDASkipDomains)
		if err != nil {
			return nil, err
		}
		p.NDASkipDomains = norm
	}
	if p.SetNDA && p.NDADocumentID != nil && len(*p.NDADocumentID) > 200 {
		return nil, trustInvalid("nda_document_id is longer than 200 characters")
	}
	if p.AccessLogRetentionYears != nil &&
		(*p.AccessLogRetentionYears < TrustAccessLogRetentionMin || *p.AccessLogRetentionYears > TrustAccessLogRetentionMax) {
		return nil, trustInvalid("access_log_retention_years %d is not between %d and %d",
			*p.AccessLogRetentionYears, TrustAccessLogRetentionMin, TrustAccessLogRetentionMax)
	}
	type change struct{ field, old, new string }
	boolStr := func(b bool) string {
		if b {
			return "true"
		}
		return "false"
	}
	// diff compares the patch with cur and returns the settings after it.
	diff := func(cur *TrustCenterSettings) (*TrustCenterSettings, []change) {
		var changes []change
		next := *cur
		if p.Enabled != nil && *p.Enabled != cur.Enabled {
			changes = append(changes, change{"enabled", boolStr(cur.Enabled), boolStr(*p.Enabled)})
			next.Enabled = *p.Enabled
		}
		if p.Title != nil && *p.Title != cur.Title {
			changes = append(changes, change{"title", cur.Title, *p.Title})
			next.Title = *p.Title
		}
		if p.SecurityContact != nil && *p.SecurityContact != cur.SecurityContact {
			changes = append(changes, change{"security_contact", cur.SecurityContact, *p.SecurityContact})
			next.SecurityContact = *p.SecurityContact
		}
		if p.DefaultAccessLevel != nil && *p.DefaultAccessLevel != cur.DefaultAccessLevel {
			changes = append(changes, change{"default_access_level", cur.DefaultAccessLevel, *p.DefaultAccessLevel})
			next.DefaultAccessLevel = *p.DefaultAccessLevel
		}
		if p.SetOverview {
			oldOv, newOv := "", ""
			if cur.OverviewDocumentID != nil {
				oldOv = *cur.OverviewDocumentID
			}
			if p.OverviewDocumentID != nil {
				newOv = *p.OverviewDocumentID
			}
			if oldOv != newOv {
				changes = append(changes, change{"overview_document_id", oldOv, newOv})
				next.OverviewDocumentID = nilIfEmpty(newOv)
			}
		}
		if p.SetBlockedEmailDomains && ((p.BlockedEmailDomains == nil) != (cur.BlockedEmailDomains == nil) ||
			!slices.Equal(p.BlockedEmailDomains, cur.BlockedEmailDomains)) {
			changes = append(changes, change{"blocked_email_domains", domainsLog(cur.BlockedEmailDomains), domainsLog(p.BlockedEmailDomains)})
			next.BlockedEmailDomains = p.BlockedEmailDomains
		}
		if p.PrivacyNoticeURL != nil && *p.PrivacyNoticeURL != cur.PrivacyNoticeURL {
			changes = append(changes, change{"privacy_notice_url", cur.PrivacyNoticeURL, *p.PrivacyNoticeURL})
			next.PrivacyNoticeURL = *p.PrivacyNoticeURL
		}
		if p.SetNDA {
			oldNDA, newNDA := "", ""
			if cur.NDADocumentID != nil {
				oldNDA = *cur.NDADocumentID
			}
			if p.NDADocumentID != nil {
				newNDA = *p.NDADocumentID
			}
			if oldNDA != newNDA {
				changes = append(changes, change{"nda_document_id", oldNDA, newNDA})
				next.NDADocumentID = nilIfEmpty(newNDA)
			}
		}
		if p.SetNDASkipDomains && !slices.Equal(p.NDASkipDomains, cur.NDASkipDomains) {
			changes = append(changes, change{"nda_skip_domains", strings.Join(cur.NDASkipDomains, ","), strings.Join(p.NDASkipDomains, ",")})
			next.NDASkipDomains = p.NDASkipDomains
		}
		if p.AccessLogRetentionYears != nil && *p.AccessLogRetentionYears != cur.AccessLogRetentionYears {
			changes = append(changes, change{"access_log_retention_years", strconv.Itoa(cur.AccessLogRetentionYears), strconv.Itoa(*p.AccessLogRetentionYears)})
			next.AccessLogRetentionYears = *p.AccessLogRetentionYears
		}
		return &next, changes
	}

	var out *TrustCenterSettings
	err := d.WithOrgTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		// lock reads the row under FOR UPDATE; a missing row reads as defaults.
		lock := func() (cur *TrustCenterSettings, exists bool, err error) {
			cur = &TrustCenterSettings{OrganizationID: orgID}
			err = tx.QueryRow(ctx, `
				SELECT enabled, title, overview_document_id, security_contact,
				       default_access_level, updated_at, updated_by,
				       blocked_email_domains, privacy_notice_url,
				       nda_document_id, nda_skip_domains, access_log_retention_years
				FROM trust_center_settings WHERE organization_id = $1 FOR UPDATE
			`, orgID).Scan(&cur.Enabled, &cur.Title, &cur.OverviewDocumentID, &cur.SecurityContact,
				&cur.DefaultAccessLevel, &cur.UpdatedAt, &cur.UpdatedBy,
				&cur.BlockedEmailDomains, &cur.PrivacyNoticeURL,
				&cur.NDADocumentID, &cur.NDASkipDomains, &cur.AccessLogRetentionYears)
			if errors.Is(err, pgx.ErrNoRows) {
				return &TrustCenterSettings{OrganizationID: orgID, DefaultAccessLevel: TrustAccessGated, AccessLogRetentionYears: TrustAccessLogRetentionDefault}, false, nil
			}
			return cur, err == nil, err
		}
		cur, exists, err := lock()
		if err != nil {
			return err
		}
		next, changes := diff(cur)
		if len(changes) == 0 {
			out = cur
			return nil
		}
		if !exists {
			// Create the row with the defaults, then lock and compare against
			// whatever is there: another request may have created it first.
			if _, err := tx.Exec(ctx, `
				INSERT INTO trust_center_settings (organization_id) VALUES ($1)
				ON CONFLICT (organization_id) DO NOTHING
			`, orgID); err != nil {
				return err
			}
			if cur, _, err = lock(); err != nil {
				return err
			}
			if next, changes = diff(cur); len(changes) == 0 {
				out = cur
				return nil
			}
		}
		if err := tx.QueryRow(ctx, `
			UPDATE trust_center_settings
			SET enabled = $2, title = $3, overview_document_id = $4, security_contact = $5,
			    default_access_level = $6, updated_at = now(), updated_by = $7,
			    blocked_email_domains = $8, privacy_notice_url = $9,
			    nda_document_id = $10, nda_skip_domains = $11, access_log_retention_years = $12
			WHERE organization_id = $1
			RETURNING updated_at
		`, orgID, next.Enabled, next.Title, next.OverviewDocumentID, next.SecurityContact,
			next.DefaultAccessLevel, nilIfEmpty(actor), next.BlockedEmailDomains, next.PrivacyNoticeURL,
			next.NDADocumentID, nonNilStrings(next.NDASkipDomains), next.AccessLogRetentionYears).Scan(&next.UpdatedAt); err != nil {
			return err
		}
		next.UpdatedBy = nilIfEmpty(actor)
		for _, ch := range changes {
			old, nw := ch.old, ch.new
			if err := LogChangeTx(ctx, tx, orgID, &ChangelogEntry{
				EntityType: "trust_center_settings", EntityID: int64(orgID), Action: "update",
				Field: ch.field, OldValue: &old, NewValue: &nw, ChangedBy: actor,
			}); err != nil {
				return err
			}
		}
		out = next
		return nil
	})
	return out, err
}
