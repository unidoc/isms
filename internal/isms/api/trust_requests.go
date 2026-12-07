package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/labstack/echo/v4"
	"isms.sh/internal/isms/db"
)

// Access requests for restricted trust center items, the visitor side (#527).
//
// A signed-in visitor's request is created at once. Anyone else sends the one
// form (name, work email, company, reason, items, message): the answer is the
// same 202 as a sign-in link request, a link goes out through the same capped
// path, and the unverified request is kept as a draft beside that link. It
// becomes a real request only when the link is redeemed (see
// db.RedeemTrustVisitorLinkWithDraft), so nothing a manager can see exists
// before the address is verified.

// trustRequestBodyLimit is larger than the sign-in bodies': a message may be
// 2000 characters of any script.
const trustRequestBodyLimit = 16 << 10

var trustRequestReasons = map[string]bool{
	db.TrustReasonExistingCustomer: true, db.TrustReasonProspectiveCustomer: true,
	db.TrustReasonAuditor: true, db.TrustReasonOther: true,
}

// trustRequestableItems returns every item a visitor may ask for: published,
// visible, restricted, and servable (a document with an approved version that is
// not retired, a certification that is not expired). The map is keyed by the
// item's public id and holds the title to snapshot, the served document title or
// the certification's label.
func (s *Server) trustRequestableItems(c echo.Context, org *db.Organization) (map[string]string, error) {
	ctx := c.Request().Context()
	rows, err := s.db.ListPublishedTrustCenterItems(ctx, org.ID)
	if err != nil {
		return nil, err
	}
	docs, err := s.trustServableDocuments(ctx, org.ID, rows)
	if err != nil {
		return nil, err
	}
	servable, err := s.db.ListServableTrustCertifications(ctx, org.ID)
	if err != nil {
		return nil, err
	}
	certs := make(map[string]*db.TrustCertification, len(servable))
	for i := range servable {
		certs[strconv.FormatInt(servable[i].ID, 10)] = &servable[i]
	}
	out := map[string]string{}
	for _, it := range rows {
		if it.HiddenAt != nil || it.AccessLevel != db.TrustAccessRestricted {
			continue
		}
		switch it.Kind {
		case db.TrustKindDocument:
			if info := docs[it.Reference]; info != nil {
				out[it.PublicID] = info.Served.Title
			}
		case db.TrustKindCertification:
			if cert := certs[it.Reference]; cert != nil && cert.Item != nil && cert.Item.ID == it.ID {
				out[it.PublicID] = cert.Label
			}
		}
	}
	return out, nil
}

// trustRequestInput is a request's fields after validation.
type trustRequestInput struct {
	reason, message string
	items           []db.TrustRequestItemInput
}

// parseTrustRequest validates the fields every request carries and resolves the
// items. It returns the error answer for the caller to send. An item that is not
// a requestable restricted item is one answer whatever the reason (unknown,
// another organization's, hidden, not restricted, unservable).
func (s *Server) parseTrustRequest(c echo.Context, org *db.Organization, body trustVisitorBody) (*trustRequestInput, *echo.HTTPError, error) {
	bad := apiError(http.StatusBadRequest, CodeInvalidRequest)
	if !trustRequestReasons[body.Reason] || strings.ContainsRune(body.Message, 0) ||
		utf8.RuneCountInString(strings.TrimSpace(body.Message)) > db.TrustRequestMaxMessage ||
		len(body.Items) < 1 || len(body.Items) > db.TrustRequestMaxItems {
		return nil, bad, nil
	}
	requestable, err := s.trustRequestableItems(c, org)
	if err != nil {
		return nil, nil, err
	}
	in := &trustRequestInput{reason: body.Reason, message: body.Message}
	seen := map[string]bool{}
	for _, raw := range body.Items {
		id := strings.ToLower(strings.TrimSpace(raw))
		title, ok := requestable[id]
		if !ok {
			return nil, apiError(http.StatusBadRequest, CodeTrustRequestItemNotRequestable), nil
		}
		if !seen[id] {
			seen[id] = true
			in.items = append(in.items, db.TrustRequestItemInput{PublicID: id, Title: title})
		}
	}
	return in, nil, nil
}

// trustRequestItemJSON is one item of a request as its visitor sees it. Status is
// the effective one: an expired grant reads "expired" before any sweep, an item
// that is no longer published reads "unavailable". The deciding manager is never
// named.
type trustRequestItemJSON struct {
	ItemID    *string `json:"item_id"`
	Kind      string  `json:"kind"`
	Title     string  `json:"title"`
	Status    string  `json:"status"`
	ExpiresAt *int64  `json:"expires_at"`
	DecidedAt *int64  `json:"decided_at"`
}

// trustRequestJSON is a request as its visitor sees it.
type trustRequestJSON struct {
	ID        int64                  `json:"id"`
	CreatedAt int64                  `json:"created_at"`
	Reason    string                 `json:"reason"`
	Message   string                 `json:"message"`
	Status    string                 `json:"status"`
	Items     []trustRequestItemJSON `json:"items"`
}

func trustRequestView(r *db.TrustAccessRequest) trustRequestJSON {
	epoch := func(t *time.Time) *int64 {
		if t == nil {
			return nil
		}
		v := t.Unix()
		return &v
	}
	out := trustRequestJSON{ID: r.ID, CreatedAt: r.CreatedAt.Unix(), Reason: r.Reason, Message: r.Message,
		Status: r.Status, Items: make([]trustRequestItemJSON, 0, len(r.Items))}
	for _, it := range r.Items {
		j := trustRequestItemJSON{Kind: it.Kind, Title: it.Title, Status: it.EffectiveStatus,
			ExpiresAt: epoch(it.ExpiresAt), DecidedAt: epoch(it.DecidedAt)}
		if it.ItemPublicID != "" {
			id := it.ItemPublicID
			j.ItemID = &id
		}
		out.Items = append(out.Items, j)
	}
	return out
}

// trustPublicRequests answers GET /api/v1/trust/:slug/requests: the signed-in
// visitor's own requests, newest first. Anyone else gets the single 404.
func (s *Server) trustPublicRequests(c echo.Context, org *db.Organization) error {
	v, err := s.trustVisitorFromRequest(c, org.ID)
	if err != nil {
		return trustPublicError(c, err)
	}
	if v == nil {
		return trustPublicNotFound(c)
	}
	reqs, err := s.db.ListVisitorTrustAccessRequests(c.Request().Context(), org.ID, v.ID)
	if err != nil {
		return trustPublicError(c, err)
	}
	out := make([]trustRequestJSON, 0, len(reqs))
	for i := range reqs {
		out = append(out, trustRequestView(&reqs[i]))
	}
	return c.JSON(http.StatusOK, out)
}

// trustRequestPost answers POST /requests.
func (s *Server) trustRequestPost(c echo.Context, org *db.Organization, settings *db.TrustCenterSettings, body trustVisitorBody) error {
	v, err := s.trustVisitorFromRequest(c, org.ID)
	if err != nil {
		return trustPublicError(c, err)
	}
	if v != nil {
		return s.trustRequestCreate(c, org, v, body)
	}
	return s.trustRequestDraft(c, org, settings, body)
}

// trustRequestCreate is the signed-in visitor's request.
func (s *Server) trustRequestCreate(c echo.Context, org *db.Organization, v *db.TrustVisitor, body trustVisitorBody) error {
	in, refusal, err := s.parseTrustRequest(c, org, body)
	if err != nil {
		return trustPublicError(c, err)
	}
	if refusal != nil {
		return trustVisitorReply(c, refusal)
	}
	ctx := c.Request().Context()
	res, err := s.db.CreateTrustAccessRequest(ctx, org.ID, v.ID, in.reason, in.message, in.items, c.RealIP())
	switch {
	case errors.Is(err, db.ErrTrustRequestLimit):
		return trustVisitorReply(c, apiError(http.StatusConflict, CodeTrustRequestLimit, Count(db.TrustRequestOpenLimit)))
	case errors.Is(err, db.ErrTrustRequestItemNotRequestable):
		return trustVisitorReply(c, apiError(http.StatusBadRequest, CodeTrustRequestItemNotRequestable))
	case errors.Is(err, db.ErrTrustCenterInvalid):
		return trustVisitorReply(c, apiError(http.StatusBadRequest, CodeInvalidRequest))
	case errors.Is(err, db.ErrTrustVisitorNotFound):
		return trustPublicNotFound(c) // erased since the session was resolved
	case err != nil:
		return trustPublicError(c, err)
	}
	if res.Status == db.TrustRequestCreated {
		return c.JSON(http.StatusCreated, map[string]any{"status": res.Status, "request": trustRequestView(res.Request)})
	}
	existing := make([]trustRequestJSON, 0, len(res.ExistingRequestIDs))
	if len(res.ExistingRequestIDs) > 0 {
		all, err := s.db.ListVisitorTrustAccessRequests(ctx, org.ID, v.ID)
		if err != nil {
			return trustPublicError(c, err)
		}
		for i := range all {
			for _, id := range res.ExistingRequestIDs {
				if all[i].ID == id {
					existing = append(existing, trustRequestView(&all[i]))
				}
			}
		}
	}
	return c.JSON(http.StatusOK, map[string]any{"status": res.Status, "requests": existing})
}

// trustRequestDraft is the request of a visitor who is not signed in. The
// per-IP limit comes first, before anything is looked up, so invalid requests
// spend it too. The fields are then validated (400, control characters in the
// name and company included, which the database would refuse as a 500 only for
// an address that gets that far) and the rest follows trustVisitorLink step for
// step: no mail configured (503), the email (400), a blocked domain (400), and
// from there the same 202 whether the address is blocked, throttled or unknown.
// The draft is stored with the link, only when the link is created, and the mail
// is the ordinary sign-in mail.
func (s *Server) trustRequestDraft(c echo.Context, org *db.Organization, settings *db.TrustCenterSettings, body trustVisitorBody) error {
	if !s.trustLinkLimit.allow(c.RealIP()) {
		h := c.Response().Header()
		h.Set("Retry-After", strconv.Itoa(int((trustLinkIPWindow/trustLinkIPBudget)/time.Second)))
		return c.JSON(http.StatusTooManyRequests, map[string]string{"message": "too many requests"})
	}
	in, refusal, err := s.parseTrustRequest(c, org, body)
	if err != nil {
		return trustPublicError(c, err)
	}
	if refusal != nil {
		return trustVisitorReply(c, refusal)
	}
	name, company := strings.TrimSpace(body.Name), strings.TrimSpace(body.Company)
	if name == "" || company == "" || utf8.RuneCountInString(name) > 200 || utf8.RuneCountInString(company) > 200 ||
		db.HasControlCharacter(name) || db.HasControlCharacter(company) {
		return trustVisitorReply(c, apiError(http.StatusBadRequest, CodeInvalidRequest))
	}
	ids := make([]string, 0, len(in.items))
	for _, it := range in.items {
		ids = append(ids, it.PublicID)
	}
	return s.trustSendLink(c, org, settings, body.Email, &db.TrustAccessDraft{
		Name: name, Company: company, Reason: in.reason, Message: in.message, ItemPublicIDs: ids})
}
