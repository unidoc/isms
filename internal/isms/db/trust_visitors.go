package db

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// Trust center visitors sign in with a one-time email link. A visitor is not
// an ISMS user: nothing here ever touches users or organization_members. A
// visitor belongs to one organization, so the same email at two organizations
// is two visitors. Every query filters by organization_id; row-level security
// is inert for the owner role, so the WHERE clause is the real isolation.
//
// Only token hashes (sha256 hex) reach this layer, never the tokens.

var (
	// ErrTrustLinkInvalid: the link is unknown, already used, expired, or
	// belongs to another organization. The cases are deliberately not told apart.
	ErrTrustLinkInvalid = errors.New("this sign-in link is not valid")
	// ErrTrustVisitorProfileRequired: a first sign-in needs a name and a company.
	// The link is not consumed, so the visitor can retry with both.
	ErrTrustVisitorProfileRequired = errors.New("name and company are required at the first sign-in")
	// ErrTrustVisitorBlocked: a manager blocked this visitor. The link is not consumed.
	ErrTrustVisitorBlocked = errors.New("this visitor is blocked")
	// ErrTrustVisitorNotFound is the one not-found answer of this file: no such
	// visitor in the organization, or a session that is unknown, expired,
	// revoked, of another organization, or whose visitor is blocked.
	ErrTrustVisitorNotFound = errors.New("trust center visitor not found")
)

// trustVisitorSeenEvery is how often a lookup refreshes the last-seen stamps.
const trustVisitorSeenEvery = 5 * time.Minute

// TrustVisitor is a person who signed in to an organization's trust center.
type TrustVisitor struct {
	ID             int64
	OrganizationID int
	Email          string
	Name           string
	Company        string
	VerifiedAt     *Epoch
	FirstSeen      Epoch
	LastSeen       Epoch
	Blocked        bool
	BlockedAt      *Epoch
	BlockedBy      *string
	// ActiveSessions counts sessions that are neither revoked nor expired.
	ActiveSessions int
}

const trustVisitorColumns = `v.id, v.organization_id, v.email, v.name, v.company, v.verified_at,
		       v.first_seen, v.last_seen, v.blocked, v.blocked_at, v.blocked_by,
		       (SELECT count(*) FROM trust_visitor_sessions s
		         WHERE s.visitor_id = v.id AND s.organization_id = v.organization_id
		           AND s.revoked_at IS NULL AND s.expires_at > now())`

func scanTrustVisitor(row pgx.Row) (*TrustVisitor, error) {
	var v TrustVisitor
	var verified, blockedAt *time.Time
	if err := row.Scan(&v.ID, &v.OrganizationID, &v.Email, &v.Name, &v.Company, &verified,
		&v.FirstSeen, &v.LastSeen, &v.Blocked, &blockedAt, &v.BlockedBy, &v.ActiveSessions); err != nil {
		return nil, err
	}
	if verified != nil {
		v.VerifiedAt = &Epoch{Time: *verified}
	}
	if blockedAt != nil {
		v.BlockedAt = &Epoch{Time: *blockedAt}
	}
	return &v, nil
}

func normalizeVisitorEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

// CreateTrustVisitorLink stores a sign-in link (by hash) valid for ttl. It
// does not invalidate older links of the same email: otherwise anyone who
// knows an address could keep killing that person's link. The send caps
// (CountTrustVisitorLinks) bound how many exist.
func (d *DB) CreateTrustVisitorLink(ctx context.Context, orgID int, email, tokenHash string, ttl time.Duration) error {
	email = normalizeVisitorEmail(email)
	if email == "" || len(email) > 320 {
		return trustInvalid("email is empty or longer than 320 characters")
	}
	if tokenHash == "" {
		return trustInvalid("token hash is empty")
	}
	return d.WithOrgTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO trust_visitor_links (organization_id, email, token_hash, expires_at)
			VALUES ($1, $2, $3, now() + make_interval(secs => $4))
		`, orgID, email, tokenHash, ttl.Seconds())
		return err
	})
}

// Why a capped link was not created.
const (
	TrustLinkCapEmail   = "email"   // too many links for this address in this organization
	TrustLinkCapOrg     = "org"     // the organization sent too many links
	TrustLinkCapAddress = "address" // this address got too many links across all organizations
)

// TrustLinkCaps are the send limits CreateTrustVisitorLinkCapped enforces. A
// zero count disables that cap.
type TrustLinkCaps struct {
	PerEmail      int
	EmailWindow   time.Duration
	PerOrg        int
	OrgWindow     time.Duration
	PerAddress    int // across every organization
	AddressWindow time.Duration
}

// Advisory-lock classes for CreateTrustVisitorLinkCapped (the first key of the
// two-int pg_advisory_xact_lock form). Locks are always taken organization
// first, then address, so two requests can never wait on each other in a cycle.
const (
	trustLinkLockOrg     = 524001
	trustLinkLockAddress = 524002
)

// The send caps look back at most trustLinkLongestWindow (the per-organization
// and per-address windows are one hour). A link older than that no longer
// counts for any cap or for TrustVisitorLinkPausedUntil, so PruneTrustVisitorData
// may delete it once it is used or expired. Keep this at least as long as the
// longest window the handler passes in TrustLinkCaps.
const trustLinkLongestWindow = time.Hour

// trustSessionKeep is how long a dead (expired or revoked) session row stays.
const trustSessionKeep = 30 * 24 * time.Hour

// PruneTrustVisitorData deletes what nothing reads any more: links older than
// the longest cap window that are used or expired, and sessions that expired or
// were revoked more than 30 days ago. Visitors themselves are kept (retention
// of visitor records is a separate decision). The manager cron runs it through
// CleanupExpired. Errors are returned for the caller to log or ignore.
func (d *DB) PruneTrustVisitorData(ctx context.Context) error {
	if _, err := d.pool.Exec(ctx, `
		DELETE FROM trust_visitor_links
		WHERE created_at < now() - make_interval(secs => $1)
		  AND (used_at IS NOT NULL OR expires_at < now())
	`, trustLinkLongestWindow.Seconds()); err != nil {
		return err
	}
	_, err := d.pool.Exec(ctx, `
		DELETE FROM trust_visitor_sessions
		WHERE (expires_at < now() - make_interval(secs => $1))
		   OR (revoked_at IS NOT NULL AND revoked_at < now() - make_interval(secs => $1))
	`, trustSessionKeep.Seconds())
	return err
}

// CreateTrustVisitorLinkCapped counts and inserts in ONE transaction, so
// parallel requests cannot all pass the counts before any of them inserts. It
// takes an advisory lock for the organization (so the per-address and
// per-organization counts are serialized) and then one for the address (so the
// all-organizations count is). The link is created only when every cap has
// room; otherwise created is false and reason says which cap (TrustLinkCap*)
// tripped, checked in the order address-in-org, organization, address overall.
//
// The per-address count across organizations deliberately has no
// organization_id filter: its point is to bound one inbox over every
// organization. It reads the owner role's full view; a role restricted by RLS
// would only see its own organization's rows.
func (d *DB) CreateTrustVisitorLinkCapped(ctx context.Context, orgID int, email, tokenHash string, ttl time.Duration, caps TrustLinkCaps) (created bool, reason string, err error) {
	return d.CreateTrustVisitorLinkCappedWithDraft(ctx, orgID, email, tokenHash, ttl, caps, nil)
}

// CreateTrustVisitorLinkCappedWithDraft is CreateTrustVisitorLinkCapped for a
// link that carries an access request made before the address was verified
// (draft, may be nil). The draft is stored in the same transaction as the link
// and only when the link is: a link a cap refused leaves no draft. The draft is
// invalid (ErrTrustCenterInvalid) when its reason, message, name, company or
// item count is.
func (d *DB) CreateTrustVisitorLinkCappedWithDraft(ctx context.Context, orgID int, email, tokenHash string, ttl time.Duration, caps TrustLinkCaps, draft *TrustAccessDraft) (created bool, reason string, err error) {
	email = normalizeVisitorEmail(email)
	if draft != nil {
		if err := draft.normalize(); err != nil {
			return false, "", err
		}
	}
	if email == "" || len(email) > 320 {
		return false, "", trustInvalid("email is empty or longer than 320 characters")
	}
	if tokenHash == "" {
		return false, "", trustInvalid("token hash is empty")
	}
	err = d.WithOrgTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, $2)`, trustLinkLockOrg, orgID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, hashtext($2))`, trustLinkLockAddress, email); err != nil {
			return err
		}
		count := func(query string, args ...any) (int, error) {
			var n int
			err := tx.QueryRow(ctx, query, args...).Scan(&n)
			return n, err
		}
		if caps.PerEmail > 0 {
			n, err := count(`SELECT count(*) FROM trust_visitor_links
				WHERE organization_id = $1 AND email = $2 AND created_at >= now() - make_interval(secs => $3)`,
				orgID, email, caps.EmailWindow.Seconds())
			if err != nil {
				return err
			}
			if n >= caps.PerEmail {
				reason = TrustLinkCapEmail
				return nil
			}
		}
		if caps.PerOrg > 0 {
			n, err := count(`SELECT count(*) FROM trust_visitor_links
				WHERE organization_id = $1 AND created_at >= now() - make_interval(secs => $2)`,
				orgID, caps.OrgWindow.Seconds())
			if err != nil {
				return err
			}
			if n >= caps.PerOrg {
				reason = TrustLinkCapOrg
				return nil
			}
		}
		if caps.PerAddress > 0 {
			n, err := count(`SELECT count(*) FROM trust_visitor_links
				WHERE email = $1 AND created_at >= now() - make_interval(secs => $2)`,
				email, caps.AddressWindow.Seconds())
			if err != nil {
				return err
			}
			if n >= caps.PerAddress {
				reason = TrustLinkCapAddress
				return nil
			}
		}
		var linkID int64
		if err := tx.QueryRow(ctx, `
			INSERT INTO trust_visitor_links (organization_id, email, token_hash, expires_at)
			VALUES ($1, $2, $3, now() + make_interval(secs => $4)) RETURNING id
		`, orgID, email, tokenHash, ttl.Seconds()).Scan(&linkID); err != nil {
			return err
		}
		if draft != nil {
			if _, err := tx.Exec(ctx, `
				INSERT INTO trust_access_request_drafts
					(organization_id, link_id, email, name, company, reason, message, item_public_ids)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8::uuid[])
			`, orgID, linkID, email, draft.Name, draft.Company, draft.Reason, draft.Message, draft.ItemPublicIDs); err != nil {
				return err
			}
		}
		created = true
		return nil
	})
	if err != nil {
		return false, "", err
	}
	return created, reason, nil
}

// TrustVisitorLinkPausedUntil reports when sign-in links are paused for the
// organization because it reached cap links within window, or nil when it has
// not. It keeps no state: it reads the links. The time is when the link that
// brings the count back under the cap turns window old (the oldest link, when
// the count is exactly cap). A cap of 0 never pauses.
func (d *DB) TrustVisitorLinkPausedUntil(ctx context.Context, orgID, cap int, window time.Duration) (*time.Time, error) {
	if cap <= 0 {
		return nil, nil
	}
	var n int
	if err := d.pool.QueryRow(ctx, `
		SELECT count(*) FROM trust_visitor_links
		WHERE organization_id = $1 AND created_at >= now() - make_interval(secs => $2)
	`, orgID, window.Seconds()).Scan(&n); err != nil || n < cap {
		return nil, err
	}
	var until time.Time
	err := d.pool.QueryRow(ctx, `
		SELECT created_at + make_interval(secs => $2) FROM trust_visitor_links
		WHERE organization_id = $1 AND created_at >= now() - make_interval(secs => $2)
		ORDER BY created_at, id OFFSET $3 LIMIT 1
	`, orgID, window.Seconds(), n-cap).Scan(&until)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil // the window moved between the two reads
	}
	if err != nil {
		return nil, err
	}
	return &until, nil
}

// CountTrustVisitorLinks counts the links created since the given time, for
// one email or, with an empty email, for the whole organization. Used and
// expired links count: the caps limit mail sent, not links still valid.
func (d *DB) CountTrustVisitorLinks(ctx context.Context, orgID int, email string, since time.Time) (int, error) {
	email = normalizeVisitorEmail(email)
	var n int
	err := d.pool.QueryRow(ctx, `
		SELECT count(*) FROM trust_visitor_links
		WHERE organization_id = $1 AND ($2 = '' OR email = $2) AND created_at >= $3
	`, orgID, email, since).Scan(&n)
	return n, err
}

// PeekTrustVisitorLink reads a valid link (unused, unexpired, this
// organization) without consuming it. It returns the link's email and the
// visitor already known for it, or nil for a new one. ErrTrustLinkInvalid
// otherwise.
func (d *DB) PeekTrustVisitorLink(ctx context.Context, orgID int, tokenHash string) (string, *TrustVisitor, error) {
	var email string
	err := d.pool.QueryRow(ctx, `
		SELECT email FROM trust_visitor_links
		WHERE organization_id = $1 AND token_hash = $2 AND used_at IS NULL AND expires_at > now()
	`, orgID, tokenHash).Scan(&email)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, ErrTrustLinkInvalid
	}
	if err != nil {
		return "", nil, err
	}
	v, err := d.GetTrustVisitorByEmail(ctx, orgID, email)
	if errors.Is(err, ErrTrustVisitorNotFound) {
		return email, nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	return email, v, nil
}

// PeekTrustVisitorLinkDraft returns the access request draft stored with a valid
// link (unused, unexpired, this organization), without consuming anything, or nil
// when the link has none or is not valid.
func (d *DB) PeekTrustVisitorLinkDraft(ctx context.Context, orgID int, tokenHash string) (*TrustAccessDraft, error) {
	var dr TrustAccessDraft
	err := d.pool.QueryRow(ctx, `
		SELECT dr.name, dr.company, dr.reason, dr.message, dr.item_public_ids::text[]
		FROM trust_access_request_drafts dr
		JOIN trust_visitor_links l ON l.id = dr.link_id
		WHERE l.organization_id = $1 AND l.token_hash = $2 AND l.used_at IS NULL AND l.expires_at > now()
	`, orgID, tokenHash).Scan(&dr.Name, &dr.Company, &dr.Reason, &dr.Message, &dr.ItemPublicIDs)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &dr, nil
}

// GetTrustVisitor returns the organization's visitor by id, or
// ErrTrustVisitorNotFound (also for another organization's visitor).
func (d *DB) GetTrustVisitor(ctx context.Context, orgID int, id int64) (*TrustVisitor, error) {
	v, err := scanTrustVisitor(d.pool.QueryRow(ctx, `
		SELECT `+trustVisitorColumns+`
		FROM trust_visitors v WHERE v.organization_id = $1 AND v.id = $2
	`, orgID, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrTrustVisitorNotFound
	}
	return v, err
}

// GetTrustVisitorByEmail returns the organization's visitor for an email, or
// ErrTrustVisitorNotFound.
func (d *DB) GetTrustVisitorByEmail(ctx context.Context, orgID int, email string) (*TrustVisitor, error) {
	v, err := scanTrustVisitor(d.pool.QueryRow(ctx, `
		SELECT `+trustVisitorColumns+`
		FROM trust_visitors v WHERE v.organization_id = $1 AND v.email = $2
	`, orgID, normalizeVisitorEmail(email)))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrTrustVisitorNotFound
	}
	return v, err
}

// RedeemTrustVisitorLink consumes a link and opens a session, in one
// transaction. The link is consumed by a single atomic UPDATE, so two
// concurrent redeems of one token yield exactly one session. A refusal
// (blocked visitor, missing profile, invalid profile) rolls everything back,
// leaving the link usable. The profile is written only when the visitor has
// none yet (asked once); a returning visitor's name and company are never
// overwritten.
func (d *DB) RedeemTrustVisitorLink(ctx context.Context, orgID int, tokenHash, name, company, sessionHash string, sessionTTL time.Duration, ip string) (*TrustVisitor, error) {
	v, _, err := d.RedeemTrustVisitorLinkWithDraft(ctx, orgID, tokenHash, name, company, sessionHash, sessionTTL, ip, nil)
	return v, err
}

// RedeemTrustVisitorLinkWithDraft is RedeemTrustVisitorLink for a link that may
// carry an access request draft. In the same transaction (lock order: link row,
// visitor, request rows) the draft's name and company fill the profile when the
// visitor has none and the redeem was given none, and the draft becomes a
// request through the usual rules (merge, open limit); it is then deleted. A
// refusal (blocked visitor, missing profile) rolls everything back and leaves the
// draft with its link.
//
// servable maps the public id of every item the caller found requestable and
// servable to the title to snapshot; draft items outside it are dropped, and
// with none left nothing is created. The outcome is nil when the link had no
// draft.
func (d *DB) RedeemTrustVisitorLinkWithDraft(ctx context.Context, orgID int, tokenHash, name, company, sessionHash string, sessionTTL time.Duration, ip string, servable map[string]string) (*TrustVisitor, *TrustDraftOutcome, error) {
	name, company = strings.TrimSpace(name), strings.TrimSpace(company)
	if utf8.RuneCountInString(name) > 200 {
		return nil, nil, trustInvalid("name is longer than 200 characters")
	}
	if utf8.RuneCountInString(company) > 200 {
		return nil, nil, trustInvalid("company is longer than 200 characters")
	}
	if HasControlCharacter(name) || HasControlCharacter(company) {
		return nil, nil, trustInvalid("name and company must not contain control characters")
	}
	if sessionHash == "" {
		return nil, nil, trustInvalid("session hash is empty")
	}
	var out *TrustVisitor
	var outcome *TrustDraftOutcome
	err := d.WithOrgTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		outcome = nil
		var email string
		var linkID int64
		err := tx.QueryRow(ctx, `
			UPDATE trust_visitor_links SET used_at = now()
			WHERE organization_id = $1 AND token_hash = $2 AND used_at IS NULL AND expires_at > now()
			RETURNING email, id
		`, orgID, tokenHash).Scan(&email, &linkID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTrustLinkInvalid
		}
		if err != nil {
			return err
		}
		// The draft sent with this link: its name and company are the profile of
		// a visitor who has none, so the request form is not followed by a second
		// question.
		var draft *TrustAccessDraft
		{
			var dr TrustAccessDraft
			err := tx.QueryRow(ctx, `
				SELECT name, company, reason, message, item_public_ids::text[]
				FROM trust_access_request_drafts WHERE organization_id = $1 AND link_id = $2
			`, orgID, linkID).Scan(&dr.Name, &dr.Company, &dr.Reason, &dr.Message, &dr.ItemPublicIDs)
			if err == nil {
				draft = &dr
				if name == "" {
					name = dr.Name
				}
				if company == "" {
					company = dr.Company
				}
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}

		var id int64
		var blocked bool
		var haveName string
		load := func() error {
			return tx.QueryRow(ctx, `
				SELECT id, blocked, name FROM trust_visitors
				WHERE organization_id = $1 AND email = $2 FOR UPDATE
			`, orgID, email).Scan(&id, &blocked, &haveName)
		}
		err = load()
		if errors.Is(err, pgx.ErrNoRows) {
			if name == "" || company == "" {
				return ErrTrustVisitorProfileRequired
			}
			// Two different links for one new visitor may race to here; the
			// loser's insert is a no-op and it loads the winner's row.
			if _, err = tx.Exec(ctx, `
				INSERT INTO trust_visitors (organization_id, email, name, company)
				VALUES ($1, $2, $3, $4) ON CONFLICT (organization_id, email) DO NOTHING
			`, orgID, email, name, company); err != nil {
				return err
			}
			err = load()
		}
		if err != nil {
			return err
		}
		if blocked {
			return ErrTrustVisitorBlocked
		}
		if haveName == "" {
			if name == "" || company == "" {
				return ErrTrustVisitorProfileRequired
			}
			if _, err = tx.Exec(ctx, `
				UPDATE trust_visitors SET name = $3, company = $4
				WHERE organization_id = $1 AND id = $2
			`, orgID, id, name, company); err != nil {
				return err
			}
		}
		if _, err = tx.Exec(ctx, `
			UPDATE trust_visitors
			SET verified_at = COALESCE(verified_at, now()), last_seen = now()
			WHERE organization_id = $1 AND id = $2
		`, orgID, id); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `
			INSERT INTO trust_visitor_sessions (organization_id, visitor_id, token_hash, expires_at, last_seen_at)
			VALUES ($1, $2, $3, now() + make_interval(secs => $4), now())
		`, orgID, id, sessionHash, sessionTTL.Seconds()); err != nil {
			return err
		}
		if err = insertTrustAccessOrFail(ctx, tx, orgID, &TrustAccessEntry{VisitorID: id, Action: TrustLogSignedIn, IP: ip}); err != nil {
			return err
		}
		if draft != nil {
			// The visitor row is locked (load above), as the request rules need.
			if outcome, err = convertTrustDraftLocked(ctx, tx, orgID, id, linkID, draft, servable, ip); err != nil {
				return err
			}
		}
		out, err = scanTrustVisitor(tx.QueryRow(ctx, `
			SELECT `+trustVisitorColumns+` FROM trust_visitors v
			WHERE v.organization_id = $1 AND v.id = $2
		`, orgID, id))
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	return out, outcome, nil
}

// GetTrustVisitorSession resolves a session token hash to its visitor. The
// session must be unrevoked, unexpired, of this organization, and its visitor
// not blocked; otherwise ErrTrustVisitorNotFound. The last-seen stamps are
// refreshed at most once every five minutes.
func (d *DB) GetTrustVisitorSession(ctx context.Context, orgID int, tokenHash string) (*TrustVisitor, error) {
	var sessionID int64
	var seen *time.Time
	var v TrustVisitor
	var verified, blockedAt *time.Time
	err := d.pool.QueryRow(ctx, `
		SELECT s.id, s.last_seen_at,
		       v.id, v.organization_id, v.email, v.name, v.company, v.verified_at,
		       v.first_seen, v.last_seen, v.blocked, v.blocked_at, v.blocked_by
		FROM trust_visitor_sessions s
		JOIN trust_visitors v ON v.id = s.visitor_id AND v.organization_id = s.organization_id
		WHERE s.organization_id = $1 AND s.token_hash = $2
		  AND s.revoked_at IS NULL AND s.expires_at > now() AND NOT v.blocked
	`, orgID, tokenHash).Scan(&sessionID, &seen,
		&v.ID, &v.OrganizationID, &v.Email, &v.Name, &v.Company, &verified,
		&v.FirstSeen, &v.LastSeen, &v.Blocked, &blockedAt, &v.BlockedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrTrustVisitorNotFound
	}
	if err != nil {
		return nil, err
	}
	if verified != nil {
		v.VerifiedAt = &Epoch{Time: *verified}
	}
	if blockedAt != nil {
		v.BlockedAt = &Epoch{Time: *blockedAt}
	}
	if seen == nil || time.Since(*seen) >= trustVisitorSeenEvery {
		err := d.WithOrgTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `
				UPDATE trust_visitor_sessions SET last_seen_at = now()
				WHERE organization_id = $1 AND id = $2
			`, orgID, sessionID); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `
				UPDATE trust_visitors SET last_seen = now()
				WHERE organization_id = $1 AND id = $2
				  AND last_seen < now() - make_interval(secs => $3)
			`, orgID, v.ID, trustVisitorSeenEvery.Seconds())
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	return &v, nil
}

// RevokeTrustVisitorSession ends one session (sign-out). An unknown, foreign
// or already revoked token is not an error.
func (d *DB) RevokeTrustVisitorSession(ctx context.Context, orgID int, tokenHash string) error {
	return d.WithOrgTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			UPDATE trust_visitor_sessions SET revoked_at = now()
			WHERE organization_id = $1 AND token_hash = $2 AND revoked_at IS NULL
		`, orgID, tokenHash)
		return err
	})
}

// RevokeTrustVisitorSessions ends every active session of a visitor and
// returns how many it ended. The manager action is logged (actor, ip) even when
// no session was active; for an unknown visitor or another organization's, it
// ends nothing and logs nothing.
func (d *DB) RevokeTrustVisitorSessions(ctx context.Context, orgID int, visitorID int64, actor, ip string) (int, error) {
	var n int
	err := d.WithOrgTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE trust_visitor_sessions SET revoked_at = now()
			WHERE organization_id = $1 AND visitor_id = $2 AND revoked_at IS NULL
		`, orgID, visitorID)
		if err != nil {
			return err
		}
		n = int(tag.RowsAffected())
		return insertTrustAccessOrFail(ctx, tx, orgID, &TrustAccessEntry{
			VisitorID: visitorID, Action: TrustLogSessionsRevoked, Actor: actor, IP: ip})
	})
	if errors.Is(err, ErrTrustAccessVisitorGone) {
		return 0, nil
	}
	return n, err
}

// SetTrustVisitorBlocked blocks or unblocks a visitor. Blocking also revokes
// every session; unblocking does not bring them back. ErrTrustVisitorNotFound
// for an unknown id or another organization's visitor.
func (d *DB) SetTrustVisitorBlocked(ctx context.Context, orgID int, visitorID int64, blocked bool, actor, ip string) (*TrustVisitor, error) {
	var out *TrustVisitor
	err := d.WithOrgTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		var tag int64
		if blocked {
			t, err := tx.Exec(ctx, `
				UPDATE trust_visitors SET blocked = true, blocked_at = now(), blocked_by = $3
				WHERE organization_id = $1 AND id = $2
			`, orgID, visitorID, actor)
			if err != nil {
				return err
			}
			tag = t.RowsAffected()
		} else {
			t, err := tx.Exec(ctx, `
				UPDATE trust_visitors SET blocked = false, blocked_at = NULL, blocked_by = NULL
				WHERE organization_id = $1 AND id = $2
			`, orgID, visitorID)
			if err != nil {
				return err
			}
			tag = t.RowsAffected()
		}
		if tag == 0 {
			return ErrTrustVisitorNotFound
		}
		if blocked {
			if _, err := tx.Exec(ctx, `
				UPDATE trust_visitor_sessions SET revoked_at = now()
				WHERE organization_id = $1 AND visitor_id = $2 AND revoked_at IS NULL
			`, orgID, visitorID); err != nil {
				return err
			}
		}
		action := TrustLogUnblocked
		if blocked {
			action = TrustLogBlocked
		}
		if err := insertTrustAccessOrFail(ctx, tx, orgID, &TrustAccessEntry{
			VisitorID: visitorID, Action: action, Actor: actor, IP: ip}); err != nil {
			return err
		}
		v, err := scanTrustVisitor(tx.QueryRow(ctx, `
			SELECT `+trustVisitorColumns+` FROM trust_visitors v
			WHERE v.organization_id = $1 AND v.id = $2
		`, orgID, visitorID))
		out = v
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ListTrustVisitors returns the organization's visitors, most recently seen
// first, each with its count of active sessions.
func (d *DB) ListTrustVisitors(ctx context.Context, orgID int) ([]TrustVisitor, error) {
	rows, err := d.pool.Query(ctx, `
		SELECT `+trustVisitorColumns+`
		FROM trust_visitors v WHERE v.organization_id = $1
		ORDER BY v.last_seen DESC, v.id DESC
	`, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TrustVisitor{}
	for rows.Next() {
		v, err := scanTrustVisitor(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *v)
	}
	return out, rows.Err()
}

// trustBuiltinBlockedEmailDomains are the personal mail providers refused when
// an organization has not set its own list. Exact domain match only.
var trustBuiltinBlockedEmailDomains = []string{
	"gmail.com", "googlemail.com", "outlook.com", "hotmail.com", "live.com", "msn.com",
	"yahoo.com", "ymail.com", "icloud.com", "me.com", "mac.com", "aol.com",
	"proton.me", "protonmail.com", "gmx.com", "gmx.de", "gmx.net", "mail.com",
	"yandex.com", "yandex.ru", "zoho.com",
}

// TrustBuiltinBlockedEmailDomains returns a copy of the built-in list.
func TrustBuiltinBlockedEmailDomains() []string {
	return append([]string(nil), trustBuiltinBlockedEmailDomains...)
}

// EffectiveBlockedEmailDomains is the list that applies: the built-in one when
// the organization never set its own (nil), otherwise its list as stored (an
// empty list allows every domain).
func (s *TrustCenterSettings) EffectiveBlockedEmailDomains() []string {
	if s.BlockedEmailDomains == nil {
		return TrustBuiltinBlockedEmailDomains()
	}
	return s.BlockedEmailDomains
}

// DomainBlocked reports whether the email's domain is on the effective list.
// The match is exact and case-insensitive; a subdomain is a different domain.
func (s *TrustCenterSettings) DomainBlocked(email string) bool {
	email = normalizeVisitorEmail(email)
	at := strings.LastIndex(email, "@")
	if at < 0 {
		return false
	}
	domain := email[at+1:]
	for _, b := range s.EffectiveBlockedEmailDomains() {
		if strings.ToLower(strings.TrimSpace(b)) == domain {
			return true
		}
	}
	return false
}
