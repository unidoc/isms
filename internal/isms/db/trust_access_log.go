package db

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// Access log of the trust center (#526): an append-only row per sign-in, NDA
// acceptance, gated view or download, and per manager action on a visitor. The
// table's trigger refuses every UPDATE except blanking the ip and every DELETE
// of a row still inside the retention.

// Actions of a trust_access_log row. The last five belong to the access request
// flow and are only listed here: the table's CHECK allows them already.
const (
	TrustLogSignedIn        = "signed_in"
	TrustLogNDAAccepted     = "nda_accepted"
	TrustLogNDASkipped      = "nda_skipped"
	TrustLogViewed          = "viewed"
	TrustLogDownloaded      = "downloaded"
	TrustLogBlocked         = "blocked"
	TrustLogUnblocked       = "unblocked"
	TrustLogSessionsRevoked = "sessions_revoked"
	TrustLogErased          = "erased"
	TrustLogRequested       = "requested"
	TrustLogApproved        = "approved"
	TrustLogDenied          = "denied"
	TrustLogExpired         = "expired"
	TrustLogRevoked         = "revoked"
)

// ErrTrustAccessVisitorGone is returned when a log row for a visitor was not
// written because the visitor row no longer exists (erased meanwhile). A caller
// that was about to serve something fails closed on it.
var ErrTrustAccessVisitorGone = errors.New("trust access log: visitor no longer exists")

// TrustAccessEntry is one row to append. The item and version fields are
// snapshots of what was served; the visitor's identity is not copied into the
// row (the log view joins trust_visitors).
type TrustAccessEntry struct {
	VisitorID int64
	Action    string
	Actor     string // member email for a manager action
	ItemKind  string // 'document' | 'certification' | ''
	// ItemPublicID is the trust center item's public id (a UUID), or ""; ItemRef
	// is the document id or the certification id as text.
	ItemPublicID string
	ItemRef      string
	ItemTitle    string
	// VersionID is the document_versions row served (0 = none). CommitHash and
	// FilePath locate the served bytes in git, which stay provable if that row
	// is overwritten later under the same label.
	VersionID   int64
	Version     string
	ContentHash string
	CommitHash  string
	FilePath    string
	// FileName and FileSHA256 describe a certification's file.
	FileName   string
	FileSHA256 string
	IP         string
}

// insertTrustAccess appends e inside tx and reports whether it wrote a row. The
// insert is conditional on the visitor row still existing and takes a FOR KEY
// SHARE lock on it in the same statement, so an erasure (which locks the visitor
// FOR UPDATE) either waits for this row or finds the visitor gone first: no row
// with an ip appears after an erasure. false means the visitor is gone.
func insertTrustAccess(ctx context.Context, tx pgx.Tx, orgID int, e *TrustAccessEntry) (bool, error) {
	tag, err := tx.Exec(ctx, `
		INSERT INTO trust_access_log
			(organization_id, visitor_id, action, actor, item_kind, item_public_id, item_ref, item_title,
			 version_id, version, content_hash, commit_hash, file_path, file_name, file_sha256, ip)
		SELECT v.organization_id, v.id, $3::text, NULLIF($4::text, ''), $5::text, NULLIF($6::text, '')::uuid, $7::text, $8::text,
		       NULLIF($9::bigint, 0), $10::text, $11::text, $12::text, $13::text, $14::text, $15::text, $16::text
		FROM trust_visitors v
		WHERE v.organization_id = $1 AND v.id = $2
		FOR KEY SHARE OF v
	`, orgID, e.VisitorID, e.Action, e.Actor, e.ItemKind, e.ItemPublicID, e.ItemRef, e.ItemTitle,
		e.VersionID, e.Version, e.ContentHash, e.CommitHash, e.FilePath, e.FileName, e.FileSHA256,
		clampText(e.IP, maxNDAIP))
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// insertTrustAccessOrFail is insertTrustAccess for a caller whose transaction
// must roll back when the visitor is gone.
func insertTrustAccessOrFail(ctx context.Context, tx pgx.Tx, orgID int, e *TrustAccessEntry) error {
	ok, err := insertTrustAccess(ctx, tx, orgID, e)
	if err != nil {
		return err
	}
	if !ok {
		return ErrTrustAccessVisitorGone
	}
	return nil
}

// RecordTrustAccess appends one row in its own transaction, for the write
// points outside a db transaction (a gated read). It returns
// ErrTrustAccessVisitorGone when the visitor no longer exists.
func (d *DB) RecordTrustAccess(ctx context.Context, orgID int, e *TrustAccessEntry) error {
	return d.WithOrgTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		return insertTrustAccessOrFail(ctx, tx, orgID, e)
	})
}

// PruneTrustAccessLog deletes every row older than its organization's
// retention and returns how many it removed. The cutoff is the SQL function the
// append-only trigger also uses, so a row selected here is always deletable.
func (d *DB) PruneTrustAccessLog(ctx context.Context) (int64, error) {
	tag, err := d.pool.Exec(ctx, `DELETE FROM trust_access_log WHERE created_at < trust_access_log_cutoff(organization_id)`)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// EraseTrustVisitor removes a visitor and what identifies them, in one
// transaction: the visitor row (sessions and NDA acceptances go with it by
// cascade), their sign-in links (keyed by email, no foreign key), and the ip of
// every access log row they have, which are otherwise kept. It writes one
// `erased` row with the actor and no ip. The visitor is locked first, so a log
// insert in flight for them finishes before the ip is blanked and a later one
// finds the visitor gone. ErrTrustVisitorNotFound for an unknown id or another
// organization's visitor.
func (d *DB) EraseTrustVisitor(ctx context.Context, orgID int, visitorID int64, actor string) error {
	return d.WithOrgTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		var email string
		err := tx.QueryRow(ctx, `
			SELECT email FROM trust_visitors WHERE organization_id = $1 AND id = $2 FOR UPDATE
		`, orgID, visitorID).Scan(&email)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTrustVisitorNotFound
		}
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `
			UPDATE trust_access_log SET ip = ''
			WHERE organization_id = $1 AND visitor_id = $2 AND ip <> ''
		`, orgID, visitorID); err != nil {
			return err
		}
		if err = insertTrustAccessOrFail(ctx, tx, orgID, &TrustAccessEntry{
			VisitorID: visitorID, Action: TrustLogErased, Actor: actor}); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `
			DELETE FROM trust_visitor_links WHERE organization_id = $1 AND email = $2
		`, orgID, email); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM trust_visitors WHERE organization_id = $1 AND id = $2`, orgID, visitorID)
		return err
	})
}
