package api

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	"isms.sh/internal/isms/db"
	"isms.sh/internal/isms/mail"
)

// Access requests, the manager side (#527): list, decide per item, revoke. All
// three are for admins and managers. The decision routes refuse agent identities
// (an AI agent cannot grant access, whatever role it holds). Free text of a
// visitor (the message, the titles of the items they asked for) is data in a JSON
// string and is escaped wherever it is put in HTML.

const (
	trustRequestListDefault = 50
	trustRequestListMax     = 200
)

// trustMgrRequestItemJSON is one item of a request for a manager: the visitor's
// view plus who decided and revoked. Status is the effective one.
type trustMgrRequestItemJSON struct {
	ID        int64   `json:"id"`
	ItemID    *string `json:"item_id"`
	Kind      string  `json:"kind"`
	Title     string  `json:"title"`
	Status    string  `json:"status"`
	ExpiresAt *int64  `json:"expires_at"`
	DecidedBy *string `json:"decided_by"`
	DecidedAt *int64  `json:"decided_at"`
	RevokedBy *string `json:"revoked_by"`
	RevokedAt *int64  `json:"revoked_at"`
}

type trustMgrRequestVisitorJSON struct {
	ID      int64  `json:"id"`
	Email   string `json:"email"`
	Name    string `json:"name"`
	Company string `json:"company"`
	Blocked bool   `json:"blocked"`
}

type trustMgrRequestJSON struct {
	ID        int64                      `json:"id"`
	CreatedAt int64                      `json:"created_at"`
	Reason    string                     `json:"reason"`
	Message   string                     `json:"message"`
	Status    string                     `json:"status"`
	Visitor   trustMgrRequestVisitorJSON `json:"visitor"`
	Items     []trustMgrRequestItemJSON  `json:"items"`
}

type trustMgrRequestPageJSON struct {
	Requests   []trustMgrRequestJSON `json:"requests"`
	NextBefore *int64                `json:"next_before"`
}

func trustMgrEpoch(t *time.Time) *int64 {
	if t == nil {
		return nil
	}
	v := t.Unix()
	return &v
}

func trustMgrItemView(it *db.TrustAccessRequestItem) trustMgrRequestItemJSON {
	out := trustMgrRequestItemJSON{ID: it.ID, Kind: it.Kind, Title: it.Title, Status: it.EffectiveStatus,
		ExpiresAt: trustMgrEpoch(it.ExpiresAt), DecidedBy: it.DecidedBy, DecidedAt: trustMgrEpoch(it.DecidedAt),
		RevokedBy: it.RevokedBy, RevokedAt: trustMgrEpoch(it.RevokedAt)}
	if it.ItemPublicID != "" {
		id := it.ItemPublicID
		out.ItemID = &id
	}
	return out
}

func trustMgrRequestView(r *db.TrustAccessRequest) trustMgrRequestJSON {
	out := trustMgrRequestJSON{ID: r.ID, CreatedAt: r.CreatedAt.Unix(), Reason: r.Reason, Message: r.Message, Status: r.Status,
		Visitor: trustMgrRequestVisitorJSON{ID: r.VisitorID, Email: r.VisitorEmail, Name: r.VisitorName, Company: r.VisitorCompany, Blocked: r.VisitorBlocked},
		Items:   make([]trustMgrRequestItemJSON, 0, len(r.Items))}
	for i := range r.Items {
		out.Items = append(out.Items, trustMgrItemView(&r.Items[i]))
	}
	return out
}

// positiveInt parses a query value that must be a positive integer.
func positiveInt(raw string) (int64, bool) {
	n, err := strconv.ParseInt(raw, 10, 64)
	return n, err == nil && n > 0
}

// GET /api/v1/trust-center/requests
func (s *Server) handleListTrustRequests(c echo.Context) error {
	if err := requireRole(c, "admin", "manager"); err != nil {
		return err
	}
	f := db.TrustAccessRequestFilter{OpenOnly: true}
	switch c.QueryParam("status") {
	case "", "open":
	case "all":
		f.OpenOnly = false
	default:
		return apiError(http.StatusBadRequest, CodeInvalidRequest)
	}
	limit := int64(trustRequestListDefault)
	if raw, ok := c.QueryParams()["limit"]; ok {
		n, valid := positiveInt(raw[0])
		if !valid || n > trustRequestListMax {
			return apiError(http.StatusBadRequest, CodeInvalidRequest)
		}
		limit = n
	}
	if raw, ok := c.QueryParams()["before"]; ok {
		n, valid := positiveInt(raw[0])
		if !valid {
			return apiError(http.StatusBadRequest, CodeInvalidRequest)
		}
		f.BeforeID = n
	}
	if raw, ok := c.QueryParams()["visitor_id"]; ok {
		n, valid := positiveInt(raw[0])
		if !valid {
			return apiError(http.StatusBadRequest, CodeInvalidRequest)
		}
		f.VisitorID = n
	}
	f.Limit = int(limit) + 1
	reqs, err := s.db.ListTrustAccessRequests(c.Request().Context(), getOrgID(c), f)
	if err != nil {
		return trustInternalError(c, "listing access requests", err)
	}
	page := trustMgrRequestPageJSON{Requests: make([]trustMgrRequestJSON, 0, len(reqs))}
	if len(reqs) > int(limit) {
		reqs = reqs[:limit]
		last := reqs[len(reqs)-1].ID
		page.NextBefore = &last
	}
	for i := range reqs {
		page.Requests = append(page.Requests, trustMgrRequestView(&reqs[i]))
	}
	return c.JSON(http.StatusOK, page)
}

// trustRefuseAgent is the 403 for an agent identity on a decision route.
func (s *Server) trustRefuseAgent(c echo.Context) error {
	isAgent, err := s.db.IsUserAgentErr(c.Request().Context(), getUserEmail(c))
	if err != nil {
		return trustInternalError(c, "checking the caller", err) // fail closed
	}
	if isAgent {
		return echo.NewHTTPError(http.StatusForbidden, "insufficient permissions")
	}
	return nil
}

type trustDecideRequest struct {
	Decisions []struct {
		Item     *int64 `json:"item"`
		Decision string `json:"decision"`
		// ExpiresOn: absent is an error for an approval, null is no end date, a
		// day (YYYY-MM-DD) is the last day of the access, in UTC.
		ExpiresOn json.RawMessage `json:"expires_on"`
	} `json:"decisions"`
}

// trustEndOfDay is the instant a grant "through" the day ends: the start of the
// next day, UTC.
func trustEndOfDay(day time.Time) time.Time { return day.AddDate(0, 0, 1) }

// POST /api/v1/trust-center/requests/:id/decide
func (s *Server) handleDecideTrustRequest(c echo.Context) error {
	if err := requireRole(c, "admin", "manager"); err != nil {
		return err
	}
	if err := s.trustRefuseAgent(c); err != nil {
		return err
	}
	ctx, orgID := c.Request().Context(), getOrgID(c)
	id, ok := positiveInt(c.Param("id"))
	if !ok {
		return errNotFound("item")
	}
	req, err := s.db.GetTrustAccessRequest(ctx, orgID, id)
	if errors.Is(err, db.ErrTrustRequestNotFound) {
		return errNotFound("item")
	}
	if err != nil {
		return trustInternalError(c, "reading access request", err)
	}
	var body trustDecideRequest
	if err := c.Bind(&body); err != nil || len(body.Decisions) < 1 || len(body.Decisions) > db.TrustRequestMaxItems {
		return apiError(http.StatusBadRequest, CodeInvalidRequest)
	}
	own := map[int64]bool{}
	for _, it := range req.Items {
		own[it.ID] = true
	}
	today := time.Now().UTC().Truncate(24 * time.Hour)
	var decisions []db.TrustRequestDecision
	endDays := map[int64]string{} // request item id -> the last day, for the mail
	for _, d := range body.Decisions {
		if d.Item == nil || !own[*d.Item] {
			return apiError(http.StatusBadRequest, CodeInvalidRequest)
		}
		dec := db.TrustRequestDecision{ItemID: *d.Item}
		given := len(d.ExpiresOn) > 0 && string(d.ExpiresOn) != "null"
		switch d.Decision {
		case "deny":
			if given {
				return apiError(http.StatusBadRequest, CodeInvalidRequest)
			}
		case "approve":
			dec.Approve = true
			if len(d.ExpiresOn) == 0 {
				return apiError(http.StatusBadRequest, CodeInvalidRequest)
			}
			if given {
				var raw string
				if err := json.Unmarshal(d.ExpiresOn, &raw); err != nil {
					return apiError(http.StatusBadRequest, CodeInvalidRequest)
				}
				day, err := time.Parse("2006-01-02", raw)
				if err != nil || day.Before(today) {
					return apiError(http.StatusBadRequest, CodeInvalidRequest)
				}
				end := trustEndOfDay(day)
				dec.ExpiresAt = &end
				endDays[dec.ItemID] = day.Format("2 Jan 2006")
			}
		default:
			return apiError(http.StatusBadRequest, CodeInvalidRequest)
		}
		decisions = append(decisions, dec)
	}
	_, decided, err := s.db.DecideTrustAccessItems(ctx, orgID, decisions, getUserEmail(c), c.RealIP())
	switch {
	case errors.Is(err, db.ErrTrustRequestItemNotPending):
		return apiError(http.StatusConflict, CodeTrustRequestItemNotPending)
	case errors.Is(err, db.ErrTrustRequestItemUnavailable):
		return apiError(http.StatusConflict, CodeTrustRequestItemUnavailable)
	case errors.Is(err, db.ErrTrustCenterInvalid):
		return apiError(http.StatusBadRequest, CodeInvalidRequest)
	case errors.Is(err, db.ErrTrustRequestNotFound), errors.Is(err, db.ErrTrustVisitorNotFound):
		return errNotFound("item")
	case err != nil:
		return trustInternalError(c, "deciding access request", err)
	}
	s.sendTrustDecisionMail(c, orgID, req.VisitorEmail, decided, endDays)
	got, err := s.db.GetTrustAccessRequest(ctx, orgID, id)
	if err != nil {
		return trustInternalError(c, "reading access request", err)
	}
	return c.JSON(http.StatusOK, trustMgrRequestView(got))
}

// sendTrustDecisionMail emails the visitor what was decided in one call, in the
// background and after the decision is committed: a failure is logged and never
// reaches the manager, and a server without mail sends nothing.
func (s *Server) sendTrustDecisionMail(c echo.Context, orgID int, to string, decided []db.TrustAccessRequestItem, endDays map[int64]string) {
	mailer := s.mailer
	if mailer == nil {
		return
	}
	ctx := c.Request().Context()
	org, err := s.db.GetOrganization(ctx, orgID)
	if err != nil {
		log.Printf("trust center access request: reading organization %d for the decision mail: %v", orgID, err)
		return
	}
	d := mail.TrustRequestDecisionMail{Link: trustDecisionLink(os.Getenv("ISMS_BASE_URL"), org, s.subdomainRouting)}
	for _, it := range decided {
		d.Items = append(d.Items, mail.TrustRequestDecisionItem{Title: it.Title, Approved: it.Status == db.TrustItemApproved, EndDay: endDays[it.ID]})
	}
	go func() {
		mctx, cancel := context.WithTimeout(context.Background(), trustMailTimeout)
		defer cancel()
		branding := s.orgMail(mctx, orgID).Branding
		done := make(chan error, 1)
		go func() { done <- mailer.SendTrustRequestDecisionBranded(to, d, branding) }()
		select {
		case err := <-done:
			if err != nil {
				log.Printf("trust center access request: sending the decision mail for organization %d failed: %v", orgID, err)
			}
		case <-mctx.Done():
			log.Printf("trust center access request: sending the decision mail for organization %d timed out", orgID)
		}
	}()
}

// POST /api/v1/trust-center/requests/items/:id/revoke
func (s *Server) handleRevokeTrustGrant(c echo.Context) error {
	if err := requireRole(c, "admin", "manager"); err != nil {
		return err
	}
	if err := s.trustRefuseAgent(c); err != nil {
		return err
	}
	id, ok := positiveInt(c.Param("id"))
	if !ok {
		return errNotFound("item")
	}
	it, err := s.db.RevokeTrustGrant(c.Request().Context(), getOrgID(c), id, getUserEmail(c), c.RealIP())
	switch {
	case errors.Is(err, db.ErrTrustGrantNotActive):
		return apiError(http.StatusConflict, CodeTrustGrantNotActive)
	case errors.Is(err, db.ErrTrustRequestNotFound), errors.Is(err, db.ErrTrustVisitorNotFound):
		return errNotFound("item")
	case err != nil:
		return trustInternalError(c, "revoking access", err)
	}
	return c.JSON(http.StatusOK, trustMgrItemView(it))
}

// trustDecisionLink is the trust center page a visitor is sent back to by the
// decision mail: where their session cookie is. The trust domain when the
// organization has one, else its own app domain (the app host serves /trust),
// else the base URL path.
func trustDecisionLink(baseURL string, org *db.Organization, subdomainRouting bool) string {
	host := ""
	switch {
	case org.TrustDomain != nil && *org.TrustDomain != "":
		host = *org.TrustDomain
	case org.Domain != nil && *org.Domain != "":
		host = strings.TrimRight(*org.Domain, "/")
		if i := strings.Index(host, "://"); i >= 0 {
			host = host[i+3:]
		}
	}
	return trustPageLink(baseURL, org, subdomainRouting, host, "")
}
