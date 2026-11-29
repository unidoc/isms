package db

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// Access requests for restricted trust center items (#527): a visitor asks for
// items, a manager decides per item, an approval is a grant with an optional end
// date. A grant is a row of trust_access_request_items.

// Why a visitor asks.
const (
	TrustReasonExistingCustomer    = "existing_customer"
	TrustReasonProspectiveCustomer = "prospective_customer"
	TrustReasonAuditor             = "auditor"
	TrustReasonOther               = "other"
)

// Stored status of a request item. TrustItemUnavailable exists only as a derived
// status (see TrustAccessRequestItem.EffectiveStatus).
const (
	TrustItemPending     = "pending"
	TrustItemApproved    = "approved"
	TrustItemDenied      = "denied"
	TrustItemRevoked     = "revoked"
	TrustItemExpired     = "expired"
	TrustItemUnavailable = "unavailable"
)

// Derived status of a request (see TrustAccessRequest.Status).
const (
	TrustRequestPending        = "pending"
	TrustRequestApproved       = "approved"
	TrustRequestPartlyApproved = "partly_approved"
	TrustRequestDenied         = "denied"
	TrustRequestRevoked        = "revoked"
	TrustRequestExpired        = "expired"
	TrustRequestUnavailable    = "unavailable"
)

// What CreateTrustAccessRequest did.
const (
	TrustRequestCreated        = "created"
	TrustRequestMerged         = "merged"
	TrustRequestAlreadyGranted = "already_granted"
)

// Limits.
const (
	// TrustRequestOpenLimit is how many open requests a visitor may have.
	TrustRequestOpenLimit = 5
	// TrustRequestDefaultDays is the end date a manager's approval starts from.
	TrustRequestDefaultDays = 90
	// TrustRequestMaxItems is how many items one request may name.
	TrustRequestMaxItems = 20
	// TrustRequestMaxMessage is the longest message, in characters.
	TrustRequestMaxMessage = 2000
)

var (
	ErrTrustRequestNotFound = errors.New("trust access request not found")
	// ErrTrustRequestLimit: the visitor already has TrustRequestOpenLimit open requests.
	ErrTrustRequestLimit = errors.New("too many open trust access requests")
	// ErrTrustRequestItemNotRequestable: an item is unknown, hidden, or not restricted.
	ErrTrustRequestItemNotRequestable = errors.New("trust center item cannot be requested")
	// ErrTrustRequestItemNotPending: an item was decided already.
	ErrTrustRequestItemNotPending = errors.New("trust access request item is not pending")
	// ErrTrustRequestItemUnavailable: an approval of an item that is no longer published, visible and restricted.
	ErrTrustRequestItemUnavailable = errors.New("trust center item is no longer available")
	// ErrTrustGrantNotActive: a revoke of something that is not an active grant.
	ErrTrustGrantNotActive = errors.New("trust access grant is not active")
)

// TrustRequestItemInput names an item to request by its public id. Title is the
// title to snapshot (the served document title or the certification label): only
// the caller knows it, since the document store is not the database's. The
// caller also checks that the item can be served (a retired or unservable
// document); this layer refuses what it can see: an item that is unknown,
// hidden or not restricted.
type TrustRequestItemInput struct {
	PublicID string
	Title    string
}

// TrustAccessRequestItem is one requested item. Status is what is stored;
// EffectiveStatus is what every reader should act on, derived at read time:
// an approved item past its end date reads "expired" before any sweep has
// marked it, an approved item whose trust item was unpublished reads
// "unavailable" (a hidden one is a temporary state and keeps reading approved),
// and a pending item whose trust item is gone, hidden or no longer
// restricted reads "unavailable".
type TrustAccessRequestItem struct {
	ID        int64
	RequestID int64
	VisitorID int64
	// ItemID is nil once the item was unpublished; ItemPublicID is then "".
	ItemID          *int64
	ItemPublicID    string
	Kind, Ref       string
	Title           string
	Status          string
	EffectiveStatus string
	ExpiresAt       *time.Time
	DecidedBy       *string
	DecidedAt       *time.Time
	RevokedBy       *string
	RevokedAt       *time.Time
	ExpiredAt       *time.Time
}

// TrustAccessRequest is a request with its items. Status is derived from the
// items' effective statuses, see DeriveTrustRequestStatus.
type TrustAccessRequest struct {
	ID             int64
	VisitorID      int64
	VisitorEmail   string
	VisitorName    string
	VisitorCompany string
	VisitorBlocked bool
	Reason         string
	Message        string
	CreatedAt      time.Time
	Items          []TrustAccessRequestItem
	Status         string
}

// TrustAccessRequestResult is the outcome of CreateTrustAccessRequest: Status is
// created (Request is set), merged (every item was already pending; nothing was
// written) or already_granted (every item was already pending or actively
// granted, at least one granted and none pending). Skipped lists the public ids
// that were dropped because the visitor had them pending or granted already;
// ExistingRequestIDs the requests holding the pending ones.
type TrustAccessRequestResult struct {
	Status             string
	Request            *TrustAccessRequest
	Skipped            []string
	ExistingRequestIDs []int64
}

// TrustGrant is an active approval.
type TrustGrant struct {
	RequestItemID int64
	ItemID        int64
	ExpiresAt     *time.Time
}

// TrustRequestDecision decides one request item. ExpiresAt is the end of an
// approval (nil = no end date) and is ignored for a denial.
type TrustRequestDecision struct {
	ItemID    int64
	Approve   bool
	ExpiresAt *time.Time
}

// TrustAccessRequestFilter selects requests, newest first (by id). OpenOnly keeps the
// requests with a pending item that is still available.
type TrustAccessRequestFilter struct {
	VisitorID int64
	OpenOnly  bool
	// BeforeID keeps only the requests with a smaller id (a page cursor).
	BeforeID int64
	Limit    int
}

// trustRequestItemSelect reads request items with their effective status and the
// live public id of the trust item.
const trustRequestItemSelect = `
	SELECT ri.id, ri.request_id, ri.visitor_id, ri.item_id, COALESCE(i.public_id::text, ''),
	       ri.item_kind, ri.item_ref, ri.item_title, ri.status,
	       CASE WHEN ri.status = 'approved' AND ri.expires_at IS NOT NULL AND ri.expires_at <= now() THEN 'expired'
	            WHEN ri.status = 'approved' AND ri.item_id IS NULL THEN 'unavailable'
	            WHEN ri.status = 'pending' AND (i.id IS NULL OR i.hidden_at IS NOT NULL OR i.access_level <> 'restricted') THEN 'unavailable'
	            ELSE ri.status END,
	       ri.expires_at, ri.decided_by, ri.decided_at, ri.revoked_by, ri.revoked_at, ri.expired_at
	FROM trust_access_request_items ri
	LEFT JOIN trust_center_items i ON i.id = ri.item_id`

// trustQueryer is what a pool and a transaction both are.
type trustQueryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func loadTrustRequestItems(ctx context.Context, q trustQueryer, where string, args ...any) ([]TrustAccessRequestItem, error) {
	rows, err := q.Query(ctx, trustRequestItemSelect+" WHERE "+where+" ORDER BY ri.id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TrustAccessRequestItem{}
	for rows.Next() {
		var it TrustAccessRequestItem
		if err := rows.Scan(&it.ID, &it.RequestID, &it.VisitorID, &it.ItemID, &it.ItemPublicID, &it.Kind, &it.Ref, &it.Title,
			&it.Status, &it.EffectiveStatus, &it.ExpiresAt, &it.DecidedBy, &it.DecidedAt, &it.RevokedBy, &it.RevokedAt, &it.ExpiredAt); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// loadTrustRequests reads the organization's requests matching where (a
// condition on r, the request, and v, its visitor), newest first, with their
// items and derived status.
func loadTrustRequests(ctx context.Context, q trustQueryer, orgID int, where string, limit int, args ...any) ([]TrustAccessRequest, error) {
	args = append([]any{orgID}, args...)
	sql := `
		SELECT r.id, r.visitor_id, v.email, v.name, v.company, v.blocked, r.reason, r.message, r.created_at
		FROM trust_access_requests r
		JOIN trust_visitors v ON v.organization_id = r.organization_id AND v.id = r.visitor_id
		WHERE r.organization_id = $1 ` + where + `
		ORDER BY r.id DESC`
	if limit > 0 {
		sql += fmt.Sprintf(" LIMIT %d", limit)
	}
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	reqs := []TrustAccessRequest{}
	var ids []int64
	for rows.Next() {
		var r TrustAccessRequest
		if err := rows.Scan(&r.ID, &r.VisitorID, &r.VisitorEmail, &r.VisitorName, &r.VisitorCompany, &r.VisitorBlocked, &r.Reason, &r.Message, &r.CreatedAt); err != nil {
			rows.Close()
			return nil, err
		}
		reqs = append(reqs, r)
		ids = append(ids, r.ID)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(reqs) == 0 {
		return reqs, nil
	}
	items, err := loadTrustRequestItems(ctx, q, `ri.organization_id = $1 AND ri.request_id = ANY($2)`, orgID, ids)
	if err != nil {
		return nil, err
	}
	byReq := map[int64][]TrustAccessRequestItem{}
	for _, it := range items {
		byReq[it.RequestID] = append(byReq[it.RequestID], it)
	}
	for i := range reqs {
		reqs[i].Items = byReq[reqs[i].ID]
		reqs[i].Status = DeriveTrustRequestStatus(reqs[i].Items)
	}
	return reqs, nil
}

// DeriveTrustRequestStatus is the status of a request from its items' effective
// statuses; it is never stored. In order of precedence:
//
//	pending          any item is pending (a decision is still to be made)
//	approved         every item is approved and active
//	partly_approved  at least one item is approved and active, but not all
//	revoked          none active, at least one revoked
//	expired          none active, none revoked, at least one expired
//	denied           none of the above, at least one denied
//	unavailable      nothing else: every item is unavailable (or there are none)
func DeriveTrustRequestStatus(items []TrustAccessRequestItem) string {
	var n = map[string]int{}
	for _, it := range items {
		n[it.EffectiveStatus]++
	}
	switch {
	case n[TrustItemPending] > 0:
		return TrustRequestPending
	case n[TrustItemApproved] > 0 && n[TrustItemApproved] == len(items):
		return TrustRequestApproved
	case n[TrustItemApproved] > 0:
		return TrustRequestPartlyApproved
	case n[TrustItemRevoked] > 0:
		return TrustRequestRevoked
	case n[TrustItemExpired] > 0:
		return TrustRequestExpired
	case n[TrustItemDenied] > 0:
		return TrustRequestDenied
	}
	return TrustRequestUnavailable
}

// lockTrustVisitor takes the visitor row FOR UPDATE. Every mutation of requests
// and grants does it first, which is the order an erasure and a sign-in use for
// the same row; it also serialises one visitor's requests, so the open limit
// cannot be passed by two at once. ErrTrustVisitorNotFound when the visitor is gone.
func lockTrustVisitor(ctx context.Context, tx pgx.Tx, orgID int, visitorID int64) error {
	var id int64
	err := tx.QueryRow(ctx, `SELECT id FROM trust_visitors WHERE organization_id = $1 AND id = $2 FOR UPDATE`, orgID, visitorID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrTrustVisitorNotFound
	}
	return err
}

// CreateTrustAccessRequest records a request by a signed-in visitor for the
// given restricted items. The whole request is refused, and nothing written, for
// an invalid reason or message, none or more than TrustRequestMaxItems items, or
// an item that is unknown, hidden or not restricted
// (ErrTrustRequestItemNotRequestable). Items the visitor already has pending (in
// any request) or actively granted are dropped; when nothing is left the result
// says "merged" or "already_granted" and writes nothing. Otherwise it refuses
// with ErrTrustRequestLimit when the visitor already has TrustRequestOpenLimit
// open requests (a request is open while it has a pending item that is still
// available), else inserts the request and writes one `requested` log row per
// item. ErrTrustVisitorNotFound when the visitor is gone.
func (d *DB) CreateTrustAccessRequest(ctx context.Context, orgID int, visitorID int64, reason, message string, items []TrustRequestItemInput, ip string) (*TrustAccessRequestResult, error) {
	reason, message, err := validateTrustRequest(reason, message, items)
	if err != nil {
		return nil, err
	}
	var res *TrustAccessRequestResult
	err = d.WithOrgTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		if err := lockTrustVisitor(ctx, tx, orgID, visitorID); err != nil {
			return err
		}
		var err error
		res, err = createTrustAccessRequestLocked(ctx, tx, orgID, visitorID, reason, message, items, ip)
		return err
	})
	if err != nil {
		return nil, err
	}
	return res, nil
}

// validateTrustRequest checks and normalises the free input of a request.
func validateTrustRequest(reason, message string, items []TrustRequestItemInput) (string, string, error) {
	switch reason {
	case TrustReasonExistingCustomer, TrustReasonProspectiveCustomer, TrustReasonAuditor, TrustReasonOther:
	default:
		return "", "", trustInvalid("reason %q", reason)
	}
	if n := len(items); n < 1 || n > TrustRequestMaxItems {
		return "", "", trustInvalid("a request names 1 to %d items", TrustRequestMaxItems)
	}
	if strings.ContainsRune(message, 0) {
		return "", "", trustInvalid("message contains a NUL character")
	}
	message = strings.TrimSpace(strings.ToValidUTF8(message, ""))
	if utf8.RuneCountInString(message) > TrustRequestMaxMessage {
		return "", "", trustInvalid("message is longer than %d characters", TrustRequestMaxMessage)
	}
	return reason, message, nil
}

// createTrustAccessRequestLocked is CreateTrustAccessRequest for a caller that
// already holds the visitor row FOR UPDATE in tx (a sign-in turning a draft into
// a request does) and has validated reason, message and the item count.
func createTrustAccessRequestLocked(ctx context.Context, tx pgx.Tx, orgID int, visitorID int64, reason, message string, items []TrustRequestItemInput, ip string) (*TrustAccessRequestResult, error) {
	// Resolve the items, keeping the first of a repeated id.
	type resolved struct {
		id                  int64
		publicID, kind, ref string
		title               string
	}
	var want []resolved
	seen := map[string]bool{}
	var publicIDs []string
	titles := map[string]string{}
	for _, in := range items {
		id := strings.ToLower(strings.TrimSpace(in.PublicID))
		if !trustUUID.MatchString(id) {
			return nil, ErrTrustRequestItemNotRequestable
		}
		if !seen[id] {
			seen[id] = true
			publicIDs = append(publicIDs, id)
			titles[id] = in.Title
		}
	}
	rows, err := tx.Query(ctx, `
		SELECT id, public_id::text, kind, reference, access_level, hidden_at IS NOT NULL
		FROM trust_center_items WHERE organization_id = $1 AND public_id = ANY($2::uuid[])`, orgID, publicIDs)
	if err != nil {
		return nil, err
	}
	found := map[string]resolved{}
	for rows.Next() {
		var r resolved
		var level string
		var hidden bool
		if err := rows.Scan(&r.id, &r.publicID, &r.kind, &r.ref, &level, &hidden); err != nil {
			rows.Close()
			return nil, err
		}
		if level == TrustAccessRestricted && !hidden && (r.kind == TrustKindDocument || r.kind == TrustKindCertification) {
			found[r.publicID] = r
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, id := range publicIDs {
		r, ok := found[id]
		if !ok {
			return nil, ErrTrustRequestItemNotRequestable
		}
		r.title = clampText(strings.TrimSpace(titles[id]), 500)
		if r.title == "" {
			r.title = r.ref
		}
		want = append(want, r)
	}

	// What the visitor has already: a pending row (any request) or an active grant.
	pending := map[int64]int64{} // item id -> request id
	granted := map[int64]bool{}
	var itemIDs []int64
	for _, w := range want {
		itemIDs = append(itemIDs, w.id)
	}
	prow, err := tx.Query(ctx, `
		SELECT item_id, request_id, status FROM trust_access_request_items
		WHERE organization_id = $1 AND visitor_id = $2 AND item_id = ANY($3)
		  AND (status = 'pending' OR (status = 'approved' AND (expires_at IS NULL OR expires_at > now())))`,
		orgID, visitorID, itemIDs)
	if err != nil {
		return nil, err
	}
	for prow.Next() {
		var itemID, reqID int64
		var status string
		if err := prow.Scan(&itemID, &reqID, &status); err != nil {
			prow.Close()
			return nil, err
		}
		if status == TrustItemPending {
			pending[itemID] = reqID
		} else {
			granted[itemID] = true
		}
	}
	prow.Close()
	if err := prow.Err(); err != nil {
		return nil, err
	}
	res := &TrustAccessRequestResult{Skipped: []string{}, ExistingRequestIDs: []int64{}}
	var fresh []resolved
	seenReq := map[int64]bool{}
	for _, w := range want {
		if reqID, ok := pending[w.id]; ok {
			res.Skipped = append(res.Skipped, w.publicID)
			if !seenReq[reqID] {
				seenReq[reqID] = true
				res.ExistingRequestIDs = append(res.ExistingRequestIDs, reqID)
			}
		} else if granted[w.id] {
			res.Skipped = append(res.Skipped, w.publicID)
		} else {
			fresh = append(fresh, w)
		}
	}
	if len(fresh) == 0 {
		res.Status = TrustRequestAlreadyGranted
		if len(res.ExistingRequestIDs) > 0 {
			res.Status = TrustRequestMerged
		}
		return res, nil
	}

	var open int
	if err := tx.QueryRow(ctx, `
		SELECT count(DISTINCT ri.request_id)
		FROM trust_access_request_items ri
		JOIN trust_center_items i ON i.id = ri.item_id
		WHERE ri.organization_id = $1 AND ri.visitor_id = $2 AND ri.status = 'pending'
		  AND i.hidden_at IS NULL AND i.access_level = 'restricted'`, orgID, visitorID).Scan(&open); err != nil {
		return nil, err
	}
	if open >= TrustRequestOpenLimit {
		return nil, ErrTrustRequestLimit
	}

	var reqID int64
	if err := tx.QueryRow(ctx, `
		INSERT INTO trust_access_requests (organization_id, visitor_id, reason, message)
		VALUES ($1, $2, $3, $4) RETURNING id`, orgID, visitorID, reason, message).Scan(&reqID); err != nil {
		return nil, err
	}
	for _, w := range fresh {
		if _, err := tx.Exec(ctx, `
			INSERT INTO trust_access_request_items (request_id, organization_id, visitor_id, item_id, item_kind, item_ref, item_title)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`, reqID, orgID, visitorID, w.id, w.kind, w.ref, w.title); err != nil {
			return nil, err
		}
		if err := insertTrustAccessOrFail(ctx, tx, orgID, &TrustAccessEntry{
			VisitorID: visitorID, Action: TrustLogRequested, ItemKind: w.kind, ItemPublicID: w.publicID,
			ItemRef: w.ref, ItemTitle: w.title, IP: ip}); err != nil {
			return nil, err
		}
	}
	got, err := loadTrustRequests(ctx, tx, orgID, `AND r.id = $2`, 0, reqID)
	if err != nil || len(got) != 1 {
		return nil, fmt.Errorf("reading back access request %d: %v", reqID, err)
	}
	res.Status, res.Request = TrustRequestCreated, &got[0]
	return res, nil
}

// ActiveTrustGrants returns the visitor's grants keyed by trust item id: the
// approved request items with no end date or one still ahead. The end date is
// read here, so a grant stops working at its end date with no sweep (the sweep
// only marks the row and logs it). Items whose trust item was unpublished have
// no id and are not grants.
func (d *DB) ActiveTrustGrants(ctx context.Context, orgID int, visitorID int64) (map[int64]TrustGrant, error) {
	rows, err := d.pool.Query(ctx, `
		SELECT id, item_id, expires_at FROM trust_access_request_items
		WHERE organization_id = $1 AND visitor_id = $2 AND status = 'approved' AND item_id IS NOT NULL
		  AND (expires_at IS NULL OR expires_at > now())`, orgID, visitorID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]TrustGrant{}
	for rows.Next() {
		var g TrustGrant
		if err := rows.Scan(&g.RequestItemID, &g.ItemID, &g.ExpiresAt); err != nil {
			return nil, err
		}
		out[g.ItemID] = g
	}
	return out, rows.Err()
}

// DecideTrustAccessItems approves or denies request items, all of one request,
// in one transaction, and writes an `approved` or `denied` log row for each. Every
// item must be pending (ErrTrustRequestItemNotPending, nothing written); an
// approval of an item that is no longer published, visible and restricted is
// refused (ErrTrustRequestItemUnavailable) while a denial closes it either way.
// An end date must be in the future. It returns the request's visitor and the
// decided items. Lock order: the visitor first, then the items.
func (d *DB) DecideTrustAccessItems(ctx context.Context, orgID int, decisions []TrustRequestDecision, actor, ip string) (int64, []TrustAccessRequestItem, error) {
	if len(decisions) == 0 {
		return 0, nil, trustInvalid("no decisions")
	}
	if actor == "" {
		return 0, nil, trustInvalid("actor is required")
	}
	byID := map[int64]TrustRequestDecision{}
	ids := make([]int64, 0, len(decisions))
	for _, dec := range decisions {
		if _, dup := byID[dec.ItemID]; dup {
			return 0, nil, trustInvalid("item %d is decided twice", dec.ItemID)
		}
		if dec.Approve && dec.ExpiresAt != nil && !dec.ExpiresAt.After(time.Now()) {
			return 0, nil, trustInvalid("the end date of an approval must be in the future")
		}
		byID[dec.ItemID] = dec
		ids = append(ids, dec.ItemID)
	}
	var visitorID int64
	var out []TrustAccessRequestItem
	err := d.WithOrgTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		// The request's visitor, read without a lock; the lock follows.
		vrows, err := tx.Query(ctx, `SELECT DISTINCT request_id, visitor_id FROM trust_access_request_items
			WHERE organization_id = $1 AND id = ANY($2)`, orgID, ids)
		if err != nil {
			return err
		}
		var reqs int
		for vrows.Next() {
			var reqID int64
			if err := vrows.Scan(&reqID, &visitorID); err != nil {
				vrows.Close()
				return err
			}
			reqs++
		}
		vrows.Close()
		if err := vrows.Err(); err != nil {
			return err
		}
		if reqs == 0 {
			return ErrTrustRequestNotFound
		}
		if reqs > 1 {
			return trustInvalid("the decisions belong to different requests")
		}
		if err := lockTrustVisitor(ctx, tx, orgID, visitorID); err != nil {
			return err
		}
		type locked struct {
			id                              int64
			itemID                          *int64
			status, kind, ref, title, pubID string
			available                       bool
		}
		lrows, err := tx.Query(ctx, `
			SELECT ri.id, ri.item_id, ri.status, ri.item_kind, ri.item_ref, ri.item_title
			FROM trust_access_request_items ri
			WHERE ri.organization_id = $1 AND ri.id = ANY($2)
			ORDER BY ri.id
			FOR UPDATE OF ri`, orgID, ids)
		if err != nil {
			return err
		}
		var items []locked
		var trustIDs []int64
		for lrows.Next() {
			var l locked
			if err := lrows.Scan(&l.id, &l.itemID, &l.status, &l.kind, &l.ref, &l.title); err != nil {
				lrows.Close()
				return err
			}
			if l.itemID != nil {
				trustIDs = append(trustIDs, *l.itemID)
			}
			items = append(items, l)
		}
		lrows.Close()
		if err := lrows.Err(); err != nil {
			return err
		}
		if len(items) != len(ids) {
			return ErrTrustRequestNotFound
		}
		// Availability is read with the trust items share-locked (visitor, then
		// request items, then trust items: the order a request being made takes).
		// A level change holds the item row FOR UPDATE until it commits, so this
		// either waits for it and sees the new level, or commits first and the
		// level change then finds and ends the approval. Reading the level
		// without the lock could approve an item that is being made unrestricted
		// and leave a grant that revives when it is made restricted again.
		avail := map[int64]bool{}
		pub := map[int64]string{}
		if len(trustIDs) > 0 {
			irows, err := tx.Query(ctx, `
				SELECT id, public_id::text, hidden_at IS NULL AND access_level = 'restricted'
				FROM trust_center_items WHERE organization_id = $1 AND id = ANY($2)
				ORDER BY id FOR SHARE`, orgID, trustIDs)
			if err != nil {
				return err
			}
			for irows.Next() {
				var id int64
				var p string
				var ok bool
				if err := irows.Scan(&id, &p, &ok); err != nil {
					irows.Close()
					return err
				}
				avail[id], pub[id] = ok, p
			}
			irows.Close()
			if err := irows.Err(); err != nil {
				return err
			}
		}
		for i := range items {
			if items[i].itemID != nil {
				items[i].available, items[i].pubID = avail[*items[i].itemID], pub[*items[i].itemID]
			}
		}
		for _, l := range items {
			if l.status != TrustItemPending {
				return ErrTrustRequestItemNotPending
			}
			if byID[l.id].Approve && !l.available {
				return ErrTrustRequestItemUnavailable
			}
		}
		for _, l := range items {
			dec := byID[l.id]
			status, action, exp := TrustItemDenied, TrustLogDenied, (*time.Time)(nil)
			if dec.Approve {
				status, action, exp = TrustItemApproved, TrustLogApproved, dec.ExpiresAt
			}
			if _, err := tx.Exec(ctx, `
				UPDATE trust_access_request_items SET status = $2, decided_by = $3, decided_at = now(), expires_at = $4
				WHERE id = $1`, l.id, status, actor, exp); err != nil {
				return err
			}
			if err := insertTrustAccessOrFail(ctx, tx, orgID, &TrustAccessEntry{
				VisitorID: visitorID, Action: action, Actor: actor, ItemKind: l.kind, ItemPublicID: l.pubID,
				ItemRef: l.ref, ItemTitle: l.title, IP: ip}); err != nil {
				return err
			}
		}
		out, err = loadTrustRequestItems(ctx, tx, `ri.organization_id = $1 AND ri.id = ANY($2)`, orgID, ids)
		return err
	})
	if err != nil {
		return 0, nil, err
	}
	return visitorID, out, nil
}

// RevokeTrustGrant ends an active grant (approved, not past its end date) now
// and writes a `revoked` log row. ErrTrustRequestNotFound for an unknown id,
// ErrTrustGrantNotActive for an item that is not an active grant.
func (d *DB) RevokeTrustGrant(ctx context.Context, orgID int, requestItemID int64, actor, ip string) (*TrustAccessRequestItem, error) {
	if actor == "" {
		return nil, trustInvalid("actor is required")
	}
	var out *TrustAccessRequestItem
	err := d.WithOrgTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		var visitorID int64
		err := tx.QueryRow(ctx, `SELECT visitor_id FROM trust_access_request_items WHERE organization_id = $1 AND id = $2`,
			orgID, requestItemID).Scan(&visitorID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTrustRequestNotFound
		}
		if err != nil {
			return err
		}
		if err := lockTrustVisitor(ctx, tx, orgID, visitorID); err != nil {
			return err
		}
		var kind, ref, title, pubID string
		err = tx.QueryRow(ctx, `
			UPDATE trust_access_request_items ri SET status = 'revoked', revoked_by = $3, revoked_at = now()
			WHERE ri.organization_id = $1 AND ri.id = $2 AND ri.status = 'approved' AND ri.item_id IS NOT NULL
			  AND (ri.expires_at IS NULL OR ri.expires_at > now())
			RETURNING ri.item_kind, ri.item_ref, ri.item_title,
			          COALESCE((SELECT i.public_id::text FROM trust_center_items i WHERE i.id = ri.item_id), '')`,
			orgID, requestItemID, actor).Scan(&kind, &ref, &title, &pubID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTrustGrantNotActive
		}
		if err != nil {
			return err
		}
		if err := insertTrustAccessOrFail(ctx, tx, orgID, &TrustAccessEntry{
			VisitorID: visitorID, Action: TrustLogRevoked, Actor: actor, ItemKind: kind, ItemPublicID: pubID,
			ItemRef: ref, ItemTitle: title, IP: ip}); err != nil {
			return err
		}
		got, err := loadTrustRequestItems(ctx, tx, `ri.organization_id = $1 AND ri.id = $2`, orgID, requestItemID)
		if err != nil || len(got) != 1 {
			return fmt.Errorf("reading back request item %d: %v", requestItemID, err)
		}
		out = &got[0]
		return nil
	})
	return out, err
}

// ExpireTrustGrants marks every approved item of the organization that is past
// its end date as expired and writes one `expired` log row for each (no actor),
// returning how many it marked. It is bookkeeping only: a grant stops working at
// its end date whether or not this has run. It works one visitor at a time, in
// the same lock order as every other mutation; a failure for one visitor is
// reported in the joined error and does not stop the rest.
func (d *DB) ExpireTrustGrants(ctx context.Context, orgID int) (int, error) {
	rows, err := d.pool.Query(ctx, `
		SELECT DISTINCT visitor_id FROM trust_access_request_items
		WHERE organization_id = $1 AND status = 'approved' AND expires_at IS NOT NULL AND expires_at <= now()
		ORDER BY visitor_id`, orgID)
	if err != nil {
		return 0, err
	}
	var visitors []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		visitors = append(visitors, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	total := 0
	var errs []error
	for _, vid := range visitors {
		n := 0
		err := d.WithOrgTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
			n = 0
			if err := lockTrustVisitor(ctx, tx, orgID, vid); err != nil {
				return err
			}
			urows, err := tx.Query(ctx, `
				UPDATE trust_access_request_items ri SET status = 'expired', expired_at = now()
				WHERE ri.organization_id = $1 AND ri.visitor_id = $2 AND ri.status = 'approved'
				  AND ri.expires_at IS NOT NULL AND ri.expires_at <= now()
				RETURNING ri.item_kind, ri.item_ref, ri.item_title,
				          COALESCE((SELECT i.public_id::text FROM trust_center_items i WHERE i.id = ri.item_id), '')`, orgID, vid)
			if err != nil {
				return err
			}
			var entries []TrustAccessEntry
			for urows.Next() {
				e := TrustAccessEntry{VisitorID: vid, Action: TrustLogExpired}
				if err := urows.Scan(&e.ItemKind, &e.ItemRef, &e.ItemTitle, &e.ItemPublicID); err != nil {
					urows.Close()
					return err
				}
				entries = append(entries, e)
			}
			urows.Close()
			if err := urows.Err(); err != nil {
				return err
			}
			for i := range entries {
				if err := insertTrustAccessOrFail(ctx, tx, orgID, &entries[i]); err != nil {
					return err
				}
			}
			n = len(entries)
			return nil
		})
		if errors.Is(err, ErrTrustVisitorNotFound) {
			continue // erased meanwhile; its rows went with it
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("visitor %d: %w", vid, err))
			continue
		}
		total += n
	}
	return total, errors.Join(errs...)
}

// ListTrustAccessRequests returns the organization's requests matching f,
// newest first, each with its items (effective status included) and derived status.
func (d *DB) ListTrustAccessRequests(ctx context.Context, orgID int, f TrustAccessRequestFilter) ([]TrustAccessRequest, error) {
	where := ""
	var args []any
	if f.VisitorID > 0 {
		args = append(args, f.VisitorID)
		where += fmt.Sprintf(" AND r.visitor_id = $%d", len(args)+1)
	}
	if f.BeforeID > 0 {
		args = append(args, f.BeforeID)
		where += fmt.Sprintf(" AND r.id < $%d", len(args)+1)
	}
	if f.OpenOnly {
		where += ` AND EXISTS (
			SELECT 1 FROM trust_access_request_items ri
			JOIN trust_center_items i ON i.id = ri.item_id
			WHERE ri.request_id = r.id AND ri.status = 'pending' AND i.hidden_at IS NULL AND i.access_level = 'restricted')`
	}
	return loadTrustRequests(ctx, d.pool, orgID, where, f.Limit, args...)
}

// ListVisitorTrustAccessRequests returns one visitor's requests, newest first.
func (d *DB) ListVisitorTrustAccessRequests(ctx context.Context, orgID int, visitorID int64) ([]TrustAccessRequest, error) {
	return d.ListTrustAccessRequests(ctx, orgID, TrustAccessRequestFilter{VisitorID: visitorID})
}

// TrustAccessDraft is an access request made before the visitor's address was
// verified. It is stored with the sign-in link it was sent with and becomes a
// request only when that link is redeemed (RedeemTrustVisitorLinkWithDraft).
// Name and company are the profile the visitor gave in the same form.
type TrustAccessDraft struct {
	Name, Company string
	Reason        string
	Message       string
	ItemPublicIDs []string
}

// normalize checks and cleans a draft. Item ids are lower-cased and de-duplicated.
func (dr *TrustAccessDraft) normalize() error {
	reason, message, err := validateTrustRequest(dr.Reason, dr.Message, make([]TrustRequestItemInput, len(dr.ItemPublicIDs)))
	if err != nil {
		return err
	}
	dr.Reason, dr.Message = reason, message
	dr.Name, dr.Company = strings.TrimSpace(strings.ToValidUTF8(dr.Name, "")), strings.TrimSpace(strings.ToValidUTF8(dr.Company, ""))
	if dr.Name == "" || dr.Company == "" || utf8.RuneCountInString(dr.Name) > 200 || utf8.RuneCountInString(dr.Company) > 200 {
		return trustInvalid("name and company are required, at most 200 characters each")
	}
	if HasControlCharacter(dr.Name) || HasControlCharacter(dr.Company) {
		return trustInvalid("name and company must not contain control characters")
	}
	seen := map[string]bool{}
	var ids []string
	for _, id := range dr.ItemPublicIDs {
		id = strings.ToLower(strings.TrimSpace(id))
		if !trustUUID.MatchString(id) {
			return trustInvalid("item id %q", id)
		}
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	dr.ItemPublicIDs = ids
	return nil
}

// What converting a draft did, besides the results of CreateTrustAccessRequest.
const (
	// TrustRequestLimit: the visitor already had TrustRequestOpenLimit open requests.
	TrustRequestLimit = "limit"
	// TrustRequestNotRequestable: none of the draft's items could still be requested.
	TrustRequestNotRequestable = "not_requestable"
)

// TrustDraftOutcome is what redeeming a link with a draft did: Status is
// created (Request is set), merged, already_granted, limit or not_requestable.
type TrustDraftOutcome struct {
	Status  string
	Request *TrustAccessRequest
}

// convertTrustDraftLocked turns the draft of linkID into a request for the
// visitor and deletes it, inside the redeem transaction. The caller holds the
// visitor row FOR UPDATE. Items outside servable, or no longer published,
// visible and restricted, are dropped; none left is not_requestable.
func convertTrustDraftLocked(ctx context.Context, tx pgx.Tx, orgID int, visitorID, linkID int64, dr *TrustAccessDraft, servable map[string]string, ip string) (*TrustDraftOutcome, error) {
	var ids []string
	for _, id := range dr.ItemPublicIDs {
		if _, ok := servable[id]; ok {
			ids = append(ids, id)
		}
	}
	live := map[string]bool{}
	if len(ids) > 0 {
		rows, err := tx.Query(ctx, `
			SELECT public_id::text FROM trust_center_items
			WHERE organization_id = $1 AND public_id = ANY($2::uuid[]) AND access_level = 'restricted'
			  AND hidden_at IS NULL AND kind IN ('document', 'certification')`, orgID, ids)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			live[id] = true
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	var items []TrustRequestItemInput
	for _, id := range ids {
		if live[id] {
			items = append(items, TrustRequestItemInput{PublicID: id, Title: servable[id]})
		}
	}
	out := &TrustDraftOutcome{Status: TrustRequestNotRequestable}
	if len(items) > 0 {
		res, err := createTrustAccessRequestLocked(ctx, tx, orgID, visitorID, dr.Reason, dr.Message, items, ip)
		switch {
		case errors.Is(err, ErrTrustRequestLimit):
			out.Status = TrustRequestLimit
		case errors.Is(err, ErrTrustRequestItemNotRequestable):
		case err != nil:
			return nil, err
		default:
			out.Status, out.Request = res.Status, res.Request
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM trust_access_request_drafts WHERE organization_id = $1 AND link_id = $2`, orgID, linkID); err != nil {
		return nil, err
	}
	return out, nil
}

// GetTrustAccessRequest returns one request of the organization with its items,
// or ErrTrustRequestNotFound (also for another organization's request).
func (d *DB) GetTrustAccessRequest(ctx context.Context, orgID int, id int64) (*TrustAccessRequest, error) {
	got, err := loadTrustRequests(ctx, d.pool, orgID, ` AND r.id = $2`, 0, id)
	if err != nil {
		return nil, err
	}
	if len(got) != 1 {
		return nil, ErrTrustRequestNotFound
	}
	return &got[0], nil
}

// lockTrustGrantHolders locks FOR UPDATE, in ascending id, the visitors that hold
// an active grant for the item, recording them in held. It runs before the
// item's own row is locked: a request being made holds its visitor and then
// takes a share lock on the item, so the other order could deadlock.
func lockTrustGrantHolders(ctx context.Context, tx pgx.Tx, orgID int, itemID int64, held map[int64]bool) error {
	rows, err := tx.Query(ctx, `
		SELECT DISTINCT visitor_id FROM trust_access_request_items
		WHERE organization_id = $1 AND item_id = $2 AND status = 'approved' AND (expires_at IS NULL OR expires_at > now())
		ORDER BY visitor_id`, orgID, itemID)
	if err != nil {
		return err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		if held[id] {
			continue
		}
		if err := lockTrustVisitor(ctx, tx, orgID, id); err != nil && !errors.Is(err, ErrTrustVisitorNotFound) {
			return err
		}
		held[id] = true
	}
	return nil
}

// endTrustItemGrants revokes every active grant for the item, by actor, and
// writes one `revoked` log row each. Called when an item stops being restricted:
// a grant is for a restricted item, and switching the level back later must not
// revive it. The caller has locked the grant holders (lockTrustGrantHolders) and
// the item row; a holder that appeared since is locked here, out of order, which
// can only happen to a decision racing the level change. Pending requests need
// no write: they already read as unavailable.
func endTrustItemGrants(ctx context.Context, tx pgx.Tx, orgID int, itemID int64, actor string, held map[int64]bool) error {
	if err := lockTrustGrantHolders(ctx, tx, orgID, itemID, held); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `
		UPDATE trust_access_request_items ri SET status = 'revoked', revoked_by = $3, revoked_at = now()
		WHERE ri.organization_id = $1 AND ri.item_id = $2 AND ri.status = 'approved'
		  AND (ri.expires_at IS NULL OR ri.expires_at > now())
		RETURNING ri.visitor_id, ri.item_kind, ri.item_ref, ri.item_title,
		          COALESCE((SELECT i.public_id::text FROM trust_center_items i WHERE i.id = ri.item_id), '')`,
		orgID, itemID, actor)
	if err != nil {
		return err
	}
	var entries []TrustAccessEntry
	for rows.Next() {
		e := TrustAccessEntry{Action: TrustLogRevoked, Actor: actor}
		if err := rows.Scan(&e.VisitorID, &e.ItemKind, &e.ItemRef, &e.ItemTitle, &e.ItemPublicID); err != nil {
			rows.Close()
			return err
		}
		entries = append(entries, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range entries {
		if err := insertTrustAccessOrFail(ctx, tx, orgID, &entries[i]); err != nil {
			return err
		}
	}
	return nil
}

// HasControlCharacter reports whether s holds a C0 control character or DEL
// (NUL included, which the database refuses). A name or a company needs none.
func HasControlCharacter(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}
