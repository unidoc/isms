package db

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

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
// retention and returns how many it removed. It works one organization at a
// time, so a failure in one (reported in the returned error, which joins the
// failures) does not stop the others. Each DELETE uses
// trust_access_log_cutoff, the SQL function the append-only trigger also uses,
// so the purge and the trigger share one definition of "old". The trigger reads
// the retention setting with its own snapshot, so a retention raised while the
// statement runs can still make it refuse a row; that row is deleted by the next
// run, and the error says so.
func (d *DB) PruneTrustAccessLog(ctx context.Context) (int64, error) {
	rows, err := d.pool.Query(ctx, `SELECT DISTINCT organization_id FROM trust_access_log`)
	if err != nil {
		return 0, err
	}
	var orgs []int
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		orgs = append(orgs, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	var total int64
	var errs []error
	for _, id := range orgs {
		tag, err := d.pool.Exec(ctx, `DELETE FROM trust_access_log WHERE organization_id = $1 AND created_at < trust_access_log_cutoff($1)`, id)
		if err != nil {
			errs = append(errs, fmt.Errorf("organization %d: %w", id, err))
			continue
		}
		total += tag.RowsAffected()
	}
	return total, errors.Join(errs...)
}

// EraseTrustVisitor removes a visitor and what identifies them, in one
// transaction: the visitor row (sessions and NDA acceptances go with it by
// cascade), their sign-in links (keyed by email, no foreign key), and the ip of
// every access log row of their own (the rows a manager's action wrote carry
// the manager's address, which is not the visitor's data and stays); the rows
// are otherwise kept. It writes one `erased` row with the actor and no ip.
// ErrTrustVisitorNotFound for an unknown id or another organization's visitor.
//
// Lock order: a sign-in (RedeemTrustVisitorLink) takes the link row and then the
// visitor, so this does the same: it reads the email without a lock, deletes the
// links, and only then locks the visitor FOR UPDATE (and checks it is still
// there). Taking the visitor first would deadlock with a sign-in using one of
// the links. The lock also waits for any log insert in flight for the visitor
// and blocks later ones, so no row with an ip appears after the erasure.
func (d *DB) EraseTrustVisitor(ctx context.Context, orgID int, visitorID int64, actor string) error {
	return d.WithOrgTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		var email string
		err := tx.QueryRow(ctx, `SELECT email FROM trust_visitors WHERE organization_id = $1 AND id = $2`, orgID, visitorID).Scan(&email)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTrustVisitorNotFound
		}
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `DELETE FROM trust_visitor_links WHERE organization_id = $1 AND email = $2`, orgID, email); err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `SELECT email FROM trust_visitors WHERE organization_id = $1 AND id = $2 FOR UPDATE`, orgID, visitorID).Scan(&email)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTrustVisitorNotFound // erased by someone else meanwhile
		}
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `
			UPDATE trust_access_log SET ip = ''
			WHERE organization_id = $1 AND visitor_id = $2 AND actor IS NULL AND ip <> ''
		`, orgID, visitorID); err != nil {
			return err
		}
		if err = insertTrustAccessOrFail(ctx, tx, orgID, &TrustAccessEntry{
			VisitorID: visitorID, Action: TrustLogErased, Actor: actor}); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM trust_visitors WHERE organization_id = $1 AND id = $2`, orgID, visitorID)
		return err
	})
}

// TrustAccessFilter selects access log rows. Zero fields do not filter.
type TrustAccessFilter struct {
	VisitorID int64
	// ItemKind and ItemRef select one item by what the row snapshotted (not by
	// its public id, which changes when the item is unpublished and published
	// again); both or neither.
	ItemKind, ItemRef string
	Actions           []string
	// From is the first instant included, Before the first one excluded (UTC
	// day boundaries are the caller's business).
	From, Before *time.Time
	// Limit caps the rows (0 = all). After continues a page: only rows older than
	// (AfterAt, AfterID) in the newest-first order, set both or neither.
	Limit   int
	AfterAt *time.Time
	AfterID int64
}

// TrustAccessRow is one log row with the visitor joined live: VisitorFound is
// false when the row has a visitor id whose visitor is gone (erased).
type TrustAccessRow struct {
	ID           int64
	CreatedAt    time.Time
	Action       string
	Actor        *string
	IP           string
	VisitorID    *int64
	VisitorFound bool
	Email        string
	Name         string
	Company      string
	ItemKind     string
	ItemPublicID *string
	ItemRef      string
	ItemTitle    string
	VersionID    *int64
	Version      string
	ContentHash  string
	CommitHash   string
	FilePath     string
	FileName     string
	FileSHA256   string
}

// TrustAccessRows iterates the rows OpenTrustAccess selected. Close it when done.
type TrustAccessRows struct {
	rows pgx.Rows
	row  TrustAccessRow
	err  error
}

// Next advances to the next row; false at the end or on an error (see Err).
func (r *TrustAccessRows) Next() bool {
	if r.err != nil || !r.rows.Next() {
		return false
	}
	x := &r.row
	if err := r.rows.Scan(&x.ID, &x.CreatedAt, &x.Action, &x.Actor, &x.IP, &x.VisitorID, &x.VisitorFound,
		&x.Email, &x.Name, &x.Company, &x.ItemKind, &x.ItemPublicID, &x.ItemRef, &x.ItemTitle, &x.VersionID,
		&x.Version, &x.ContentHash, &x.CommitHash, &x.FilePath, &x.FileName, &x.FileSHA256); err != nil {
		r.err = err
		return false
	}
	return true
}

// Row is the current row, valid until the next call to Next.
func (r *TrustAccessRows) Row() *TrustAccessRow { return &r.row }

// Err is the error that ended the iteration, nil at a clean end.
func (r *TrustAccessRows) Err() error {
	if r.err != nil {
		return r.err
	}
	return r.rows.Err()
}

// Close releases the connection.
func (r *TrustAccessRows) Close() { r.rows.Close() }

// OpenTrustAccess starts the query for the organization's matching rows, newest
// first (created_at, then id, descending), and returns an iterator that
// streams them. An error here means the query could not start, which a caller
// that streams a response can still answer as an error; the first Next
// reports a failure of the first fetch.
func (d *DB) OpenTrustAccess(ctx context.Context, orgID int, f TrustAccessFilter) (*TrustAccessRows, error) {
	where := []string{"l.organization_id = $1"}
	args := []any{orgID}
	arg := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}
	if f.VisitorID > 0 {
		where = append(where, "l.visitor_id = "+arg(f.VisitorID))
	}
	if f.ItemKind != "" {
		where = append(where, "l.item_kind = "+arg(f.ItemKind), "l.item_ref = "+arg(f.ItemRef))
	}
	if len(f.Actions) > 0 {
		where = append(where, "l.action = ANY("+arg(f.Actions)+"::text[])")
	}
	if f.From != nil {
		where = append(where, "l.created_at >= "+arg(*f.From))
	}
	if f.Before != nil {
		where = append(where, "l.created_at < "+arg(*f.Before))
	}
	if f.AfterAt != nil {
		where = append(where, "(l.created_at, l.id) < ("+arg(*f.AfterAt)+"::timestamptz, "+arg(f.AfterID)+"::bigint)")
	}
	q := `
		SELECT l.id, l.created_at, l.action, l.actor, l.ip, l.visitor_id, v.id IS NOT NULL,
		       COALESCE(v.email, ''), COALESCE(v.name, ''), COALESCE(v.company, ''),
		       l.item_kind, l.item_public_id::text, l.item_ref, l.item_title, l.version_id, l.version,
		       l.content_hash, l.commit_hash, l.file_path, l.file_name, l.file_sha256
		FROM trust_access_log l
		LEFT JOIN trust_visitors v ON v.organization_id = l.organization_id AND v.id = l.visitor_id
		WHERE ` + strings.Join(where, " AND ") + `
		ORDER BY l.created_at DESC, l.id DESC`
	if f.Limit > 0 {
		q += " LIMIT " + arg(f.Limit)
	}
	rows, err := d.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	return &TrustAccessRows{rows: rows}, nil
}

// EachTrustAccess calls each for every matching row (see OpenTrustAccess); a
// non-nil error from each stops the walk and is returned.
func (d *DB) EachTrustAccess(ctx context.Context, orgID int, f TrustAccessFilter, each func(*TrustAccessRow) error) error {
	rows, err := d.OpenTrustAccess(ctx, orgID, f)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := each(rows.Row()); err != nil {
			return err
		}
	}
	return rows.Err()
}

// TrustAccessActions is every value the action column allows.
func TrustAccessActions() []string {
	return []string{TrustLogSignedIn, TrustLogNDAAccepted, TrustLogNDASkipped, TrustLogViewed, TrustLogDownloaded,
		TrustLogBlocked, TrustLogUnblocked, TrustLogSessionsRevoked, TrustLogErased, TrustLogRequested,
		TrustLogApproved, TrustLogDenied, TrustLogExpired, TrustLogRevoked}
}

// TrustAccessItem is an item the log has rows for, with the title of its latest row.
type TrustAccessItem struct {
	Kind  string `json:"kind"`
	Ref   string `json:"ref"`
	Title string `json:"title"`
}

// ListTrustAccessItems returns the distinct (kind, ref) items in the
// organization's log, each with the latest title seen (by created_at), sorted
// by title. Unpublished and deleted items are included: the log outlives them.
func (d *DB) ListTrustAccessItems(ctx context.Context, orgID int) ([]TrustAccessItem, error) {
	rows, err := d.pool.Query(ctx, `
		SELECT kind, ref, title FROM (
			SELECT DISTINCT ON (item_kind, item_ref) item_kind AS kind, item_ref AS ref, item_title AS title
			FROM trust_access_log WHERE organization_id = $1 AND item_kind <> ''
			ORDER BY item_kind, item_ref, created_at DESC, id DESC
		) latest ORDER BY title, kind, ref
	`, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TrustAccessItem{}
	for rows.Next() {
		var it TrustAccessItem
		if err := rows.Scan(&it.Kind, &it.Ref, &it.Title); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}
