package api

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/labstack/echo/v4"
	"isms.sh/internal/isms/db"
	"isms.sh/internal/isms/i18n"
	"isms.sh/internal/isms/store"
)

// The trust center read API is the one part of the server that answers people
// who are not signed in, so it is deliberately small and strict:
//
//   - AuthMiddleware skips authentication for this prefix (see trustPublicPath),
//     which means nothing here may read a user, role or token from the request.
//     A bearer header is ignored, not validated.
//   - Isolation does not come from a session. The organization is the one named
//     by the slug in the path, and when the request arrived on a tenant
//     subdomain or custom domain (OrgResolverMiddleware set org_id) the host's
//     organization must be the same one, so acme.example.com can never serve
//     another tenant's page.
//   - Every "no" answer is the same 404 body: unknown or deleted organization,
//     trust center off or never set up, host/slug mismatch, unknown path and
//     any method or path that is not a documented one (GET, or POST for the
//     visitor sign-in routes and the NDA acceptance only). A visitor cannot tell the cases apart.
//   - A 500 carries a fixed message. The real error goes to the log.
//   - Responses are never cacheable, so unpublishing takes effect immediately.

const trustPublicPrefix = "/api/v1/trust"

// trustNotFound is the single body behind every 404 under the prefix. It is
// built once so the bytes cannot differ between cases.
var trustNotFound = apiError(http.StatusNotFound, CodeNotFound, Entity("item"))

// trustPublicPath reports whether AuthMiddleware may skip authentication for
// path. The skip is only for a path that is already in its canonical form (a
// trailing slash aside): a path with "..", ".", or empty segments might be
// normalized by a proxy in front of us into a protected route, so it takes the
// normal authentication route instead.
func trustPublicPath(path string) bool {
	if path != trustPublicPrefix && !strings.HasPrefix(path, trustPublicPrefix+"/") {
		return false
	}
	rest := strings.TrimSuffix(strings.TrimPrefix(path, trustPublicPrefix), "/")
	if rest == "" {
		return true
	}
	for _, seg := range strings.Split(rest[1:], "/") {
		if seg == "" || seg == "." || seg == ".." || strings.Contains(seg, "\\") {
			return false
		}
	}
	return true
}

// trustPublicOverview is the response of GET /api/v1/trust/:slug.
type trustPublicOverview struct {
	Title           string `json:"title"`
	SecurityContact string `json:"security_contact"`
	BrandingName    string `json:"branding_name"`
	BrandingColor   string `json:"branding_color"`
	// DefaultLocale is the organization's default, never a guess from the
	// request: the page negotiates the visitor's language itself.
	DefaultLocale string `json:"default_locale"`
	ShowPoweredBy bool   `json:"show_powered_by"`
	// Locales are the selectable languages, the same list /api/v1/config gives,
	// so the page needs no other call (a trust domain does not serve /config).
	Locales []i18n.Locale `json:"locales"`
	// Overview is the served version of the overview document, or null.
	Overview *trustPublicOverviewDocument `json:"overview"`
	// VisitorSignIn is true when visitors can sign in by email, which needs
	// the server to be able to send mail.
	VisitorSignIn bool `json:"visitor_sign_in"`
	// PrivacyNoticeURL is the organization's privacy notice link, or "".
	PrivacyNoticeURL string `json:"privacy_notice_url"`
	// SubprocessorsChangedAt is when the subprocessor list last changed, in
	// epoch seconds; absent when it never did.
	SubprocessorsChangedAt int64 `json:"subprocessors_changed_at,omitempty"`
	// NDARequired is true when an NDA is set: gated items then need the visitor
	// to accept it after signing in. Settings only, so it is also true while the
	// NDA cannot be served (gated items are then locked for everyone).
	NDARequired bool `json:"nda_required"`
}

// trustPublicOverviewDocument is the overview text of the trust center page.
type trustPublicOverviewDocument struct {
	Version     string `json:"version"`
	ApprovedAt  int64  `json:"approved_at"` // epoch seconds
	ContentHash string `json:"content_hash"`
	HTML        string `json:"html"`
}

// trustPublicItem is one element of the GET /api/v1/trust/:slug/items array.
// ID is the item's public UUID; the serial id, the reference, the publisher
// and the timestamps stay internal.
type trustPublicItem struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	Section     string `json:"section"`
	SortOrder   int    `json:"sort_order"`
	AccessLevel string `json:"access_level"`
	// Title is the served version's title; set for documents only.
	Title string `json:"title,omitempty"`
	// Documents only, for every access level: which version visitors are
	// served. Never the body.
	Version     string `json:"version,omitempty"`
	ApprovedAt  int64  `json:"approved_at,omitempty"` // epoch seconds
	ContentHash string `json:"content_hash,omitempty"`
	// Certifications only. Title is the label. url (a link certification) and
	// file_name / file_size (a file certification) are set only at access level
	// public: a gated or restricted row shows what it is, never where it is.
	LinkType   string `json:"link_type,omitempty"`
	Issuer     string `json:"issuer,omitempty"`
	ValidFrom  string `json:"valid_from,omitempty"`
	ValidUntil string `json:"valid_until,omitempty"`
	State      string `json:"state,omitempty"` // current | expiring
	Source     string `json:"source,omitempty"`
	URL        string `json:"url,omitempty"`
	FileName   string `json:"file_name,omitempty"`
	FileSize   int64  `json:"file_size,omitempty"`
}

// The row of a card, FAQ or updates item. Each kind has its own struct, so a
// field of another kind can never go out with it, and none of them is the
// generic trustPublicItem: such a row is emitted only with its content, only to
// a viewer who may read it, and never as a bare row.
type trustPublicCardItem struct {
	ID          string          `json:"id"`
	Kind        string          `json:"kind"`
	Section     string          `json:"section"`
	SortOrder   int             `json:"sort_order"`
	AccessLevel string          `json:"access_level"`
	Title       string          `json:"title"`
	Version     string          `json:"version"`
	ApprovedAt  int64           `json:"approved_at"` // epoch seconds
	Items       []trustCardItem `json:"items"`
}

type trustPublicFAQItem struct {
	ID          string          `json:"id"`
	Kind        string          `json:"kind"`
	Section     string          `json:"section"`
	SortOrder   int             `json:"sort_order"`
	AccessLevel string          `json:"access_level"`
	Title       string          `json:"title"`
	Version     string          `json:"version"`
	ApprovedAt  int64           `json:"approved_at"` // epoch seconds
	Entries     []trustFAQEntry `json:"entries"`
}

type trustPublicUpdatesItem struct {
	ID          string        `json:"id"`
	Kind        string        `json:"kind"`
	Section     string        `json:"section"`
	SortOrder   int           `json:"sort_order"`
	AccessLevel string        `json:"access_level"`
	Title       string        `json:"title"`
	Version     string        `json:"version"`
	ApprovedAt  int64         `json:"approved_at"` // epoch seconds
	Notices     []trustNotice `json:"notices"`
}

// trustPublicDocument is the response of GET /api/v1/trust/:slug/documents/:id.
// It is deliberately only these fields: the document's frontmatter holds staff
// names and emails and never goes out.
type trustPublicDocument struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Version     string `json:"version"`
	ApprovedAt  int64  `json:"approved_at"` // epoch seconds
	ContentHash string `json:"content_hash"`
	HTML        string `json:"html"`
}

func trustPublicNotFound(c echo.Context) error {
	return c.JSON(http.StatusNotFound, trustNotFound.Message)
}

// trustPublicError logs err with enough context to find the request and sends
// the fixed 500 body.
func trustPublicError(c echo.Context, err error) error {
	req := c.Request()
	log.Printf("trust center public API: %s %s request_id=%q: %v", req.Method, req.URL.Path, requestIDOf(c), err)
	return c.JSON(http.StatusInternalServerError, map[string]string{"message": "internal server error"})
}

// handleTrustPublic serves everything under /api/v1/trust. It is registered
// for every method so that the only answers are the GET endpoints, the visitor
// sign-in POST endpoints (#524), the NDA acceptance (#525), the access request
// endpoints (#527) and the one 404.
func (s *Server) handleTrustPublic(c echo.Context) error {
	c.Response().Header().Set("Cache-Control", "no-store")

	req := c.Request()
	isPost := req.Method == http.MethodPost
	if (req.Method != http.MethodGet && !isPost) || !strings.HasPrefix(req.URL.Path, trustPublicPrefix+"/") {
		return trustPublicNotFound(c)
	}
	parts := strings.Split(strings.TrimPrefix(req.URL.Path, trustPublicPrefix+"/"), "/")
	slug := parts[0]
	var items, visitorGet, ndaGet, requestsGet bool
	var docID, certID, postRoute string
	switch {
	case slug == "":
		return trustPublicNotFound(c)
	case isPost:
		// POST is answered for the four visitor routes, the NDA acceptance and the
		// access request only.
		switch r := strings.Join(parts[1:], "/"); r {
		case "visitor/link", "visitor/link/inspect", "visitor/session", "visitor/sign-out", "nda/accept", "requests":
			postRoute = r
		default:
			return trustPublicNotFound(c)
		}
		// Per-IP limit on link requests only; before any database access.
		if postRoute == "visitor/link" && !s.trustLinkLimit.allow(c.RealIP()) {
			h := c.Response().Header()
			h.Set("Retry-After", strconv.Itoa(int((trustLinkIPWindow/trustLinkIPBudget)/time.Second)))
			return c.JSON(http.StatusTooManyRequests, map[string]string{"message": "too many requests"})
		}
	case len(parts) == 1:
	case len(parts) == 2 && parts[1] == "items":
		items = true
	case len(parts) == 2 && parts[1] == "visitor":
		visitorGet = true
	case len(parts) == 2 && parts[1] == "nda":
		ndaGet = true
	case len(parts) == 2 && parts[1] == "requests":
		requestsGet = true
	case len(parts) == 3 && parts[1] == "documents" && parts[2] != "":
		docID = parts[2]
	case len(parts) == 4 && parts[1] == "certifications" && parts[2] != "" && parts[3] == "file":
		certID = parts[2]
	default:
		return trustPublicNotFound(c)
	}

	ctx := req.Context()
	org, err := s.db.GetOrganizationBySlug(ctx, slug)
	if errors.Is(err, pgx.ErrNoRows) {
		return trustPublicNotFound(c)
	}
	if err != nil {
		return trustPublicError(c, err)
	}
	// Set by OrgResolverMiddleware from the Host header only (this route never
	// carries a session): a tenant subdomain or custom domain pins the request
	// to that organization.
	if hostOrg, ok := c.Get("org_id").(int); ok && hostOrg != org.ID {
		return trustPublicNotFound(c)
	}

	settings, err := s.db.GetTrustCenterSettings(ctx, org.ID)
	if err != nil {
		return trustPublicError(c, err)
	}
	if !settings.Enabled {
		return trustPublicNotFound(c)
	}

	switch {
	case postRoute != "":
		return s.trustVisitorPost(c, org, settings, postRoute)
	case visitorGet:
		return s.trustPublicVisitor(c, org, settings)
	case ndaGet:
		return s.trustPublicNDAGet(c, org, settings)
	case requestsGet:
		return s.trustPublicRequests(c, org)
	case certID == "" && docID == "" && !items:
		return s.trustPublicOverview(c, org, settings)
	}
	// A document, a certification file and the items list answer by access
	// level, so they look at the visitor cookie (trustViewerMayRead). The
	// overview is the same for everyone.
	visitor, err := s.trustVisitorFromRequest(c, org.ID)
	if err != nil {
		return trustPublicError(c, err)
	}
	v := s.newTrustViewer(c, org, settings, visitor)
	switch {
	case certID != "":
		return s.trustPublicCertificationFile(c, org, certID, v)
	case docID != "":
		return s.trustPublicDocument(c, org, docID, v)
	}
	return s.trustPublicItems(c, org, v)
}

// The three answers below are shared with the authenticated preview
// (trust_preview.go): they take the organization and its settings from the
// caller and never look at whether the trust center is on, so a visitor and a
// previewing manager are served by the same code.

// trustPublicOverview answers GET /api/v1/trust/:slug.
func (s *Server) trustPublicOverview(c echo.Context, org *db.Organization, settings *db.TrustCenterSettings) error {
	ctx := c.Request().Context()
	color, err := s.db.GetOrgSetting(ctx, org.ID, "branding_color")
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return trustPublicError(c, err)
	}
	// Same rules as /config: the platform switch, then the org setting.
	showPoweredBy := !s.hidePoweredBy
	if val, err := s.db.GetOrgSetting(ctx, org.ID, "show_powered_by"); err == nil && val != "" {
		showPoweredBy = val == "true" || val == "1"
	}
	orgLocale, _ := s.db.GetOrgSetting(ctx, org.ID, "default_locale")
	var changedAt int64
	changed, err := s.db.TrustSubprocessorsChangedAt(ctx, org.ID)
	if err != nil {
		return trustPublicError(c, err)
	}
	if changed != nil {
		changedAt = changed.Unix()
	}
	return c.JSON(http.StatusOK, trustPublicOverview{
		SubprocessorsChangedAt: changedAt,
		Title:                  settings.Title,
		SecurityContact:        settings.SecurityContact,
		BrandingName:           s.db.OrgBrandName(ctx, org),
		BrandingColor:          color,
		DefaultLocale:          i18n.Resolve("", orgLocale),
		ShowPoweredBy:          showPoweredBy,
		Locales:                i18n.Supported(),
		NDARequired:            settings.NDADocumentID != nil && *settings.NDADocumentID != "",
		Overview:               s.trustOverviewDocument(ctx, org, settings),

		VisitorSignIn:    s.mailer != nil,
		PrivacyNoticeURL: settings.PrivacyNoticeURL,
	})
}

// trustPublicItems answers GET /api/v1/trust/:slug/items. Every visible item is
// listed for everyone; a certification's file name, size and link are added only
// when the viewer may read it (trustViewerMayReadItem). v is the signed-in visitor,
// or nil; the preview always passes nil, so it stays the anonymous view.
func (s *Server) trustPublicItems(c echo.Context, org *db.Organization, v *trustViewer) error {
	ctx := c.Request().Context()
	rows, err := s.db.ListPublishedTrustCenterItems(ctx, org.ID)
	if err != nil {
		return trustPublicError(c, err)
	}
	// A content item is looked at in the repository only when this viewer may
	// read its level: an anonymous visitor does not cost a read for a gated card.
	docs, live, err := s.trustServableItems(ctx, org.ID, rows, func(it db.TrustCenterItem) bool { return trustViewerMayRead(it.AccessLevel, v) }, "system")
	if err != nil {
		return trustPublicError(c, err)
	}
	servable, err := s.db.ListServableTrustCertifications(ctx, org.ID)
	if err != nil {
		return trustPublicError(c, err)
	}
	certs := make(map[string]*db.TrustCertification, len(servable))
	for i := range servable {
		certs[strconv.FormatInt(servable[i].ID, 10)] = &servable[i]
	}
	subs, err := s.trustServableSubprocessors(ctx, org.ID)
	if err != nil {
		return trustPublicError(c, err)
	}
	out := make([]any, 0, len(rows))
	var st *store.Store
	var policy *trustLinkPolicy
	for _, it := range rows {
		if it.HiddenAt != nil {
			continue
		}
		if it.Kind == db.TrustKindSubprocessor {
			// Only a subprocessor the servable check returned goes out, and only
			// as the dedicated struct.
			if sp := subs[it.ID]; sp != nil {
				out = append(out, trustPublicSubprocessorItem{
					ID: it.PublicID, Kind: it.Kind, Section: it.Section,
					SortOrder: it.SortOrder, AccessLevel: db.TrustAccessPublic,
					Name: trustPublicName(sp), Purpose: strings.TrimSpace(sp.PublicPurpose),
					Location: strings.TrimSpace(sp.ProcessingLocation), DataCategories: strings.TrimSpace(sp.DataCategories),
				})
			}
			continue
		}
		if trustContentKind(it.Kind) {
			// A card, FAQ or updates item goes out only with its parsed content
			// and only to a viewer who may read it; otherwise there is no row,
			// not even a title (the generic struct is never used for these).
			if !live[it.ID] || !trustViewerMayRead(it.AccessLevel, v) {
				continue
			}
			if st == nil {
				if st, err = s.storeForOrg(ctx, org.ID); err != nil {
					return trustPublicError(c, err)
				}
			}
			if policy == nil {
				p := s.trustLinkPolicyFor(org, docs)
				policy = &p
			}
			res, err := s.trustServedContent(ctx, st, org.ID, it.Reference, it.Kind, *policy)
			if err != nil {
				// One unreadable document leaves its item out, like a document.
				log.Printf("trust center: org %d item %d document %s: %v", org.ID, it.ID, it.Reference, err)
				continue
			}
			if row := trustContentRow(it, res); row != nil {
				out = append(out, row)
			}
			continue
		}
		pi := trustPublicItem{
			ID: it.PublicID, Kind: it.Kind, Section: it.Section,
			SortOrder: it.SortOrder, AccessLevel: it.AccessLevel,
		}
		if it.Kind == db.TrustKindDocument {
			info := docs[it.Reference]
			if info == nil {
				continue
			}
			pi.Title = info.Served.Title
			pi.Version = info.Served.Version
			pi.ApprovedAt = info.Served.ApprovedAt.Unix()
			pi.ContentHash = info.Served.ContentHash
		}
		if it.Kind == db.TrustKindCertification {
			// Only a certification the servable query returned goes out: an
			// expired, hidden or missing one is skipped, never emitted bare.
			cert := certs[it.Reference]
			if cert == nil || cert.Item == nil || cert.Item.ID != it.ID {
				continue
			}
			pi.AccessLevel = cert.Item.AccessLevel
			pi.Title, pi.LinkType, pi.Issuer, pi.State, pi.Source = cert.Label, cert.LinkType, cert.Issuer, cert.State, trustCertSource(cert)
			if cert.ValidFrom != nil {
				pi.ValidFrom = *cert.ValidFrom
			}
			if cert.ValidUntil != nil {
				pi.ValidUntil = *cert.ValidUntil
			}
			if trustViewerMayReadItem(cert.Item.ID, cert.Item.AccessLevel, v) {
				pi.URL, pi.FileName, pi.FileSize = cert.URL, cert.FileName, cert.FileSize
			}
		}
		out = append(out, pi)
	}
	if err := v.Err(); err != nil {
		return trustPublicError(c, err)
	}
	return c.JSON(http.StatusOK, out)
}

// trustContentRow is the public row of a card, FAQ or updates item, or nil when
// nothing parsed (no approved version, or none that parses for the kind).
func trustContentRow(it db.TrustCenterItem, res *trustContentResult) any {
	if res == nil || res.Content == nil || res.Served == nil {
		return nil
	}
	sv := res.Served
	switch it.Kind {
	case db.TrustKindCard:
		return trustPublicCardItem{ID: it.PublicID, Kind: it.Kind, Section: it.Section, SortOrder: it.SortOrder,
			AccessLevel: it.AccessLevel, Title: sv.Title, Version: sv.Version, ApprovedAt: sv.ApprovedAt.Unix(),
			Items: res.Content.Items}
	case db.TrustKindFAQ:
		return trustPublicFAQItem{ID: it.PublicID, Kind: it.Kind, Section: it.Section, SortOrder: it.SortOrder,
			AccessLevel: it.AccessLevel, Title: sv.Title, Version: sv.Version, ApprovedAt: sv.ApprovedAt.Unix(),
			Entries: res.Content.Entries}
	case db.TrustKindUpdate:
		return trustPublicUpdatesItem{ID: it.PublicID, Kind: it.Kind, Section: it.Section, SortOrder: it.SortOrder,
			AccessLevel: it.AccessLevel, Title: sv.Title, Version: sv.Version, ApprovedAt: sv.ApprovedAt.Unix(),
			Notices: res.Content.Notices}
	}
	return nil
}

// trustOverviewDocument serves the overview document like a published one: the
// served version, never HEAD, through the same renderer and link policy. It is
// nil when nothing can be served, and then the rest of the page still works: an
// error is logged and never fails the request or clears the setting. A document
// that is retired at HEAD, or cleanly not found, clears the setting.
func (s *Server) trustOverviewDocument(ctx context.Context, org *db.Organization, settings *db.TrustCenterSettings) *trustPublicOverviewDocument {
	if settings.OverviewDocumentID == nil || *settings.OverviewDocumentID == "" {
		return nil
	}
	docID := strings.ToLower(*settings.OverviewDocumentID)
	st, err := s.storeForOrg(ctx, org.ID)
	if err != nil {
		log.Printf("trust center: org %d overview document %s: %v", org.ID, docID, err)
		return nil
	}
	head, err := s.trustDocumentHead(ctx, st, org.ID, docID)
	if err != nil {
		log.Printf("trust center: org %d overview document %s: %v", org.ID, docID, err)
		return nil
	}
	if reason := trustHideReason(head); reason != "" {
		s.clearTrustOverviewForDocument(ctx, org.ID, docID, reason, "system")
		return nil
	}
	rows, err := s.db.ListPublishedTrustCenterItems(ctx, org.ID)
	if err != nil {
		log.Printf("trust center: org %d overview document %s: %v", org.ID, docID, err)
		return nil
	}
	// A document also published as gated or restricted must not leak through
	// the overview. Checked after the retire rule, which clears the setting.
	if trustOverviewWithheld(rows, docID) {
		return nil
	}
	served, err := s.trustServed(ctx, st, org.ID, docID)
	if err != nil {
		log.Printf("trust center: org %d overview document %s: %v", org.ID, docID, err)
		return nil
	}
	if served == nil {
		return nil
	}
	if err == nil {
		var docs map[string]*trustDocInfo
		if docs, err = s.trustServableDocuments(ctx, org.ID, rows); err == nil {
			var html string
			if html, err = renderTrustMarkdown([]byte(served.Body), s.trustLinkPolicyFor(org, docs)); err == nil {
				return &trustPublicOverviewDocument{
					Version: served.Version, ApprovedAt: served.ApprovedAt.Unix(),
					ContentHash: served.ContentHash, HTML: html,
				}
			}
		}
	}
	log.Printf("trust center: org %d overview document %s: %v", org.ID, docID, err)
	return nil
}

// trustLinkPolicyFor is the link policy for text served to visitors of org:
// a link to a published document of the same trust center is allowed.
func (s *Server) trustLinkPolicyFor(org *db.Organization, docs map[string]*trustDocInfo) trustLinkPolicy {
	policy := trustLinkPolicy{ApexHost: s.apexHost, Slug: org.Slug, Docs: map[string]string{}, DocTitles: map[string]string{}}
	if org.Domain != nil {
		policy.OrgHost = *org.Domain
	}
	for ref, d := range docs {
		policy.Docs[ref] = d.Item.PublicID
		policy.DocTitles[d.Item.PublicID] = d.Served.Title
	}
	return policy
}

// trustOverviewWithheld reports whether the overview document docID must not be
// served: it is also published, as a document or as a card, FAQ or updates
// item, as a visible trust item at a level that a
// viewer who is not signed in may not read. The overview is a public element, so
// the answer does not depend on who asks.
func trustOverviewWithheld(items []db.TrustCenterItem, docID string) bool {
	for _, it := range items {
		if (it.Kind == db.TrustKindDocument || trustContentKind(it.Kind)) && it.HiddenAt == nil && strings.EqualFold(it.Reference, docID) &&
			!trustViewerMayRead(it.AccessLevel, nil) {
			return true
		}
	}
	return false
}

// trustViewerMayRead is the single access rule for trust center content: may a
// viewer, signed in as a visitor or anonymous (nil), read an item at this
// level? Public is for everyone. Gated needs a signed-in visitor who has met
// the NDA step: no NDA set, or the current version of the NDA accepted, or an
// email domain on the NDA skip list; an NDA that is set but cannot be served
// refuses every visitor. Restricted is refused here for everyone: a restricted
// item is read through trustViewerMayReadItem, which needs the item's id for the
// visitor's grant. An unknown level is refused. Every read path (documents,
// certification files and links, and the overview through
// trustOverviewWithheld) goes through here, so the rule lives in one place.
// Resolving the NDA can fail; callers check v.Err() after asking and answer 500.
func trustViewerMayRead(level string, v *trustViewer) bool {
	switch level {
	case db.TrustAccessPublic:
		return true
	case db.TrustAccessGated:
		return v != nil && v.Visitor != nil && v.satisfied()
	}
	return false
}

// trustViewerMayReadItem is trustViewerMayRead for one published item: public and
// gated follow the level alone, and a restricted item is readable by a
// signed-in visitor who holds an active grant for that item and has met the NDA
// step (the same step a gated item needs). A grant belongs to the published item
// (itemID), so it ends with an unpublish and a republished document is a new
// item. Every read path that has the item uses this one; the overview, which is a
// public element, stays on trustViewerMayRead. Callers check v.Err() after asking.
func trustViewerMayReadItem(itemID int64, level string, v *trustViewer) bool {
	if level != db.TrustAccessRestricted {
		return trustViewerMayRead(level, v)
	}
	// The grant is looked at first: a visitor with none never reaches the NDA
	// step, so nothing is resolved or logged for a read that cannot succeed.
	return v != nil && v.Visitor != nil && v.granted(itemID) && v.satisfied()
}

// recordTrustGatedRead appends the access log row for a gated read by a signed-in
// visitor, and writes nothing for a public item or a nil viewer (the manager
// preview). It runs after the access decision and before anything is sent: an
// error, including a visitor erased since the session was resolved, means the
// caller serves nothing and answers 500 (fail closed). e carries the item and
// version; the visitor and the ip are filled in here.
func (s *Server) recordTrustGatedRead(c echo.Context, org *db.Organization, level string, v *trustViewer, e db.TrustAccessEntry) error {
	if level == db.TrustAccessPublic || v == nil || v.Visitor == nil {
		return nil
	}
	e.VisitorID, e.IP = v.Visitor.ID, c.RealIP()
	return s.db.RecordTrustAccess(c.Request().Context(), org.ID, &e)
}

// trustPublicDocument answers GET /api/v1/trust/:slug/documents/:id. Every case
// that cannot be served is the same 404: unknown id, another organization's
// id, a hidden item, a retired or deleted document, no approved version, and an
// access level the viewer may not read (trustViewerMayReadItem). v is the signed-in
// visitor, or nil; the preview always passes nil, so it stays the anonymous view.
func (s *Server) trustPublicDocument(c echo.Context, org *db.Organization, publicID string, v *trustViewer) error {
	ctx := c.Request().Context()
	rows, err := s.db.ListPublishedTrustCenterItems(ctx, org.ID)
	if err != nil {
		return trustPublicError(c, err)
	}
	docs, err := s.trustServableDocuments(ctx, org.ID, rows)
	if err != nil {
		return trustPublicError(c, err)
	}
	var info *trustDocInfo
	for _, it := range rows {
		if it.Kind == db.TrustKindDocument && it.PublicID == strings.ToLower(publicID) {
			info = docs[it.Reference]
		}
	}
	if info == nil || !trustViewerMayReadItem(info.Item.ID, info.Item.AccessLevel, v) {
		if err := v.Err(); err != nil {
			return trustPublicError(c, err)
		}
		return trustPublicNotFound(c)
	}
	html, err := renderTrustMarkdown([]byte(info.Served.Body), s.trustLinkPolicyFor(org, docs))
	if err != nil {
		return trustPublicError(c, err)
	}
	if err := s.recordTrustGatedRead(c, org, info.Item.AccessLevel, v, db.TrustAccessEntry{
		Action: db.TrustLogViewed, ItemKind: "document", ItemPublicID: info.Item.PublicID, ItemRef: info.Item.Reference,
		ItemTitle: info.Served.Title, VersionID: int64(info.Served.VersionID), Version: info.Served.Version,
		ContentHash: info.Served.ContentHash, CommitHash: info.Served.CommitHash, FilePath: info.Served.FilePath,
	}); err != nil {
		return trustPublicError(c, err)
	}
	return c.JSON(http.StatusOK, trustPublicDocument{
		ID: info.Item.PublicID, Title: info.Served.Title, Version: info.Served.Version,
		ApprovedAt: info.Served.ApprovedAt.Unix(), ContentHash: info.Served.ContentHash, HTML: html,
	})
}
