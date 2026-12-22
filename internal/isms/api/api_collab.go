package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/labstack/echo/v4"
	"github.com/yuin/goldmark"
	"isms.sh/internal/isms/db"
	"isms.sh/internal/isms/notify"
	"isms.sh/internal/isms/store"
)

// logAndNotify logs an activity entry and dispatches notifications to configured channels.
func (s *Server) logAndNotify(ctx context.Context, orgID int, a *db.Activity) {
	a.OrganizationID = orgID
	s.db.LogActivity(ctx, orgID, a)
	if s.notifier != nil {
		// Read per-org notification channels from Postgres
		slackWH, _ := s.db.GetOrgSetting(ctx, orgID, "slack_webhook")
		matrixRoom, _ := s.db.GetOrgSetting(ctx, orgID, "matrix_room_id")
		matrixToken, _ := s.db.GetOrgSetting(ctx, orgID, "matrix_token")
		matrixServer, _ := s.db.GetOrgSetting(ctx, orgID, "matrix_server")
		if slackWH != "" || matrixRoom != "" {
			s.notifier.Send(notify.Event{
				Actor:  a.Actor,
				Action: a.Action,
				Detail: a.Detail,
				Link:   docLink(a.DocumentID),
				// Org-scoped base so the link lands on the tenant's own URL
				// (e.g. unidoc.isms.sh / a custom domain) via orgURLs, not the
				// bare apex (isms.sh). Empty AppURL falls back to the notifier's
				// configured BaseURL.
				BaseURL: s.orgMail(ctx, orgID).AppURL,
				Channels: notify.OrgChannels{
					SlackWebhook: slackWH,
					MatrixRoomID: matrixRoom,
					MatrixToken:  matrixToken,
					MatrixServer: matrixServer,
				},
			})
		}
	}
}

// logChange writes a single changelog entry and logs any write error.
// The main request is never failed on changelog errors — audit trail writes
// are best-effort and must not block mutations.
func (s *Server) logChange(ctx context.Context, orgID int, entry *db.ChangelogEntry) {
	if err := s.db.LogChange(ctx, orgID, entry); err != nil {
		log.Printf("changelog write error (org %d, entity %s %d): %v", orgID, entry.EntityType, entry.EntityID, err)
	}
}

// logChanges writes multiple changelog entries and logs any write error.
func (s *Server) logChanges(ctx context.Context, orgID int, entries []db.ChangelogEntry) {
	if err := s.db.LogChanges(ctx, orgID, entries); err != nil {
		log.Printf("changelog write error (org %d, %d entries): %v", orgID, len(entries), err)
	}
}

// docLink returns a web UI link for a document ID.
func docLink(docID string) string {
	if docID == "" {
		return ""
	}
	switch {
	case docID == "suppliers":
		return "/suppliers"
	case docID == "risks":
		return "/risks"
	default:
		// All documents are resolved by document_id.
		return "/documents?doc=" + docID
	}
}

// mentionRe matches @handle tokens in a comment body. A handle is a member's
// email local-part (maria@… → @maria) or their name with spaces removed.
var mentionRe = regexp.MustCompile(`@([a-zA-Z0-9._-]+)`)

// notifyMentions creates an in-app notification for each org member @-mentioned
// in body (excluding the actor), with the given title and link. Matching is
// case-insensitive against the member's email local-part or name-slug. Generic
// across surfaces — review comments, entity comments, change fields (#4).
// notifyMentions notifies members @-mentioned in free text.
//
// titleKey names the translated frame for `title`; the caller supplies both
// because the sentence differs per surface ("in a comment" / "in a review
// comment" / "in a change request") and those are three complete sentences, not
// one sentence with a swappable noun — composing them from fragments does not
// survive translation. The body is a snippet of what the user wrote, so it is
// content rather than copy and deliberately gets no key.
//
// An optional canSee(email, org role) skips members who may not see the record
// the text is on, so a mention can't carry a snippet of it (private tasks). With
// none, everyone mentioned is notified.
func (s *Server) notifyMentions(ctx context.Context, orgID int, actor, body, title, titleKey, link string, canSee ...func(email, role string) bool) {
	matches := mentionRe.FindAllStringSubmatchIndex(body, -1)
	if len(matches) == 0 {
		return
	}
	users, err := s.db.ListOrgUsers(ctx, orgID)
	if err != nil {
		return
	}
	// Keep email local-parts and name-slugs in SEPARATE maps. One member's email
	// local-part can equal another member's name-slug ("alicesmith@…" vs "Alice
	// Smith"); merging both into one map would let whichever sorts later silently
	// overwrite the other and mis-route the mention. Local-parts are unique
	// (emails are), so prefer them and only fall back to a name-slug on a miss.
	byLocal := map[string]string{}
	bySlug := map[string]string{}
	roles := map[string]string{}
	for _, u := range users {
		roles[u.Email] = u.Role
		local := u.Email
		if at := strings.IndexByte(local, '@'); at > 0 {
			local = local[:at]
		}
		byLocal[strings.ToLower(local)] = u.Email
		if slug := strings.ToLower(strings.ReplaceAll(u.Name, " ", "")); slug != "" {
			bySlug[slug] = u.Email
		}
	}
	snippet := truncateStr(body, 200)
	notified := map[string]bool{}
	for _, m := range matches {
		// Skip "@scope/pkg" tokens (e.g. @babel/core): a '/' right after the
		// handle marks a package path or URL segment, not a mention.
		if end := m[3]; end < len(body) && body[end] == '/' {
			continue
		}
		handle := strings.ToLower(body[m[2]:m[3]])
		email, ok := byLocal[handle]
		if !ok {
			email, ok = bySlug[handle]
		}
		if !ok || email == actor || notified[email] {
			continue // unknown handle, self-mention, or already notified
		}
		if len(canSee) > 0 && !canSee[0](email, roles[email]) {
			continue
		}
		notified[email] = true
		_ = s.db.CreateNotificationContentByEmail(ctx, orgID, email, db.NotificationContent{
			Title:    title,
			TitleKey: titleKey,
			Body:     snippet,
			Params:   map[string]any{"actor": actor},
			Link:     link,
		})
	}
}

// notifyReviewMentions notifies members @-mentioned in a review comment (#4).
func (s *Server) notifyReviewMentions(ctx context.Context, orgID, reviewID int, actor, body string) {
	s.notifyMentions(ctx, orgID, actor, body,
		fmt.Sprintf("%s mentioned you in a review comment", actor),
		NotifyKeyMentionReviewComment,
		fmt.Sprintf("/reviews/%d", reviewID))
}

// entityLink returns the SPA route for an entity, or "" if the type has no
// direct route (mirrors web/src/router.js). Points mention notifications at the
// mentioned entity. entityID is the entity's identifier (e.g. "CR-1"); the
// register views resolve the route param by numeric id OR identifier, so an
// identifier-based deep link opens the entity.
func entityLink(entityType, entityID string) string {
	if entityID == "" {
		return ""
	}
	if entityType == "document" {
		return docLink(entityID) // documents resolve by doc_id (/documents?doc=…), not a path param
	}
	prefix := map[string]string{
		"risk":              "/risks/",
		"supplier":          "/suppliers/",
		"asset":             "/assets/",
		"system":            "/systems/",
		"legal_requirement": "/legal/",
		"incident":          "/incidents/",
		"change_request":    "/changes/",
		"corrective_action": "/corrective-actions/",
		"task":              "/tasks/",
	}[entityType]
	// objective / audit* use tab-nested routes with no flat deep-link — deliberately unlinked.
	if prefix == "" {
		return ""
	}
	return prefix + entityID
}

// getUserEmail extracts the authenticated user email from context or headers.
func getUserEmail(c echo.Context) string {
	// Set by token auth middleware
	if email, ok := c.Get("user_email").(string); ok && email != "" {
		return email
	}
	// Set by Cloudflare Zero Trust
	if email := c.Request().Header.Get("Cf-Access-Authenticated-User-Email"); email != "" {
		return email
	}
	return ""
}

// userDisplayName returns the user's name, or the email when there is no name or no user.
func (s *Server) userDisplayName(ctx context.Context, email string) string {
	if u, err := s.db.GetUserByEmail(ctx, email); err == nil && u != nil && u.Name != "" {
		return u.Name
	}
	return email
}

// userLabel returns "Name (email)", or just the email when there is no name.
func (s *Server) userLabel(ctx context.Context, email string) string {
	if name := s.userDisplayName(ctx, email); name != email {
		return fmt.Sprintf("%s (%s)", name, email)
	}
	return email
}

// userLabels maps each email through userLabel.
func (s *Server) userLabels(ctx context.Context, emails []string) []string {
	out := make([]string, len(emails))
	for i, e := range emails {
		out[i] = s.userLabel(ctx, e)
	}
	return out
}

// taskViewer builds the task-visibility scope for the current caller: managers
// and admins see every task; everyone else sees only public tasks plus their own
// (assigned to them or created by them).
func taskViewer(c echo.Context) db.TaskViewer {
	role, _ := c.Get("user_role").(string)
	return db.TaskViewer{
		Email:     getUserEmail(c),
		CanSeeAll: role == "manager" || role == "admin",
	}
}

// involvingParam resolves the `involving` inbox query parameter. It returns ""
// when the parameter is absent (the list stays org-wide), the caller's email for
// the literal value "me", and a 400 for anything else: an inbox is always your
// own, so another user's email is never accepted. An unresolvable caller is
// rejected rather than treated as "absent", which would widen the scope.
func involvingParam(c echo.Context) (string, error) {
	v := c.QueryParam("involving")
	if v == "" {
		return "", nil
	}
	if v != "me" {
		return "", apiError(http.StatusBadRequest, CodeInvalidRequest)
	}
	email := getUserEmail(c)
	if email == "" {
		return "", apiError(http.StatusBadRequest, CodeInvalidRequest)
	}
	return email, nil
}

// involvingCanApprove reports whether the caller holds a role that approves
// changes and reviews suggestions (admin or manager).
func involvingCanApprove(c echo.Context) bool {
	role, _ := c.Get("user_role").(string)
	return role == "manager" || role == "admin"
}

// canViewTask mirrors db.TaskViewer for single by-id fetches (which aren't
// SQL-filtered): reports whether the caller may see this task under the privacy
// rule. A hidden task is treated as not-found (404), never 403 — don't reveal it.
func canViewTask(c echo.Context, t *db.Task) bool {
	role, _ := c.Get("user_role").(string)
	return taskVisibleTo(t, getUserEmail(c), role)
}

// taskVisibleTo is the privacy rule behind canViewTask, for callers that have an
// email and org role but no request context (e.g. mention notifications).
func taskVisibleTo(t *db.Task, email, role string) bool {
	if !t.Private {
		return true
	}
	if role == "manager" || role == "admin" {
		return true
	}
	// Case-insensitive, like canActOnAssignment: the Cloudflare Access path sets
	// user_email unnormalised, and an empty email matches nobody.
	return email != "" && (strings.EqualFold(t.Assignee, email) || strings.EqualFold(t.CreatedBy, email))
}

// getOrgID returns the organization ID set by AuthMiddleware, or 0 if not set.
func getOrgID(c echo.Context) int {
	if id, ok := c.Get("org_id").(int); ok {
		return id
	}
	return 0
}

// getAPIKeyID returns the API key ID from context, or nil if using JWT session.
func getAPIKeyID(c echo.Context) *int {
	if id, ok := c.Get("api_key_id").(int); ok && id > 0 {
		return &id
	}
	return nil
}

// --- Reviews ---

func (s *Server) handleListReviews(c echo.Context) error {
	orgID := getOrgID(c)
	// Server-side filter / search / sort / pagination — match the gold pattern.
	page, _ := strconv.Atoi(c.QueryParam("page"))
	limit, _ := strconv.Atoi(c.QueryParam("limit"))
	involving, err := involvingParam(c)
	if err != nil {
		return err
	}
	params := db.ReviewListParams{
		Page:      page,
		Limit:     limit,
		Sort:      c.QueryParam("sort"),
		Search:    c.QueryParam("q"),
		Status:    c.QueryParam("status"),
		Phase:     c.QueryParam("phase"),
		Involving: involving,
	}
	items, total, err := s.db.PaginatedReviews(c.Request().Context(), orgID, params)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	if params.Page < 1 {
		params.Page = 1
	}
	if params.Limit < 1 {
		params.Limit = 50
	}
	return c.JSON(http.StatusOK, map[string]interface{}{
		"data":      items,
		"total":     total,
		"page":      params.Page,
		"page_size": params.Limit,
	})
}

func (s *Server) handleReviewStats(c echo.Context) error {
	orgID := getOrgID(c)
	stats, err := s.db.ReviewStats(c.Request().Context(), orgID)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	return c.JSON(http.StatusOK, stats)
}

// reviewCreateRequest is the body schema for POST /reviews. Status is NEVER
// settable from the body: the review state machine is owned by dedicated
// transition endpoints (approve / merge / resubmit / status). System-managed
// fields (RequestedBy, Round, OrganizationID, ID, MergeCommit, timestamps)
// are derived server-side and ignored if present in the body. DocumentType,
// Title and Version are also ignored on input — they are resolved from the
// store by document_id, the same as POST /documents/:docId/reviews.
type reviewCreateRequest struct {
	DocumentID   string   `json:"document_id"`
	DocumentType string   `json:"document_type"`
	Title        string   `json:"title"`
	Description  string   `json:"description"`
	Message      string   `json:"message"`
	Version      string   `json:"version"`
	Reviewers    []string `json:"reviewers"`
	// Assignees is an alias for Reviewers: openapi.yaml documented this endpoint
	// with `assignees` while every handler binds `reviewers`. Both are accepted so
	// integrations written against either spelling work.
	Assignees []string `json:"assignees"`
}

func (s *Server) handleCreateReview(c echo.Context) error {
	if err := requireRole(c, "admin", "manager"); err != nil {
		return err
	}
	orgID := getOrgID(c)
	ctx := c.Request().Context()

	var req reviewCreateRequest
	if err := c.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}

	actor := getUserEmail(c)
	if actor == "" {
		return apiError(http.StatusBadRequest, CodeRequired, Field("email"))
	}
	if req.DocumentID == "" {
		return apiError(http.StatusBadRequest, CodeRequired, Field("document_id"))
	}

	// Union reviewers and assignees, de-duplicated, preserving first-seen order.
	reviewers := make([]string, 0, len(req.Reviewers)+len(req.Assignees))
	seen := make(map[string]bool, len(req.Reviewers)+len(req.Assignees))
	for _, r := range append(append([]string{}, req.Reviewers...), req.Assignees...) {
		if r == "" || seen[r] {
			continue
		}
		seen[r] = true
		reviewers = append(reviewers, r)
	}
	if len(reviewers) == 0 {
		return echo.NewHTTPError(http.StatusBadRequest, "at least one reviewer required")
	}

	st, err := s.storeForOrg(ctx, orgID)
	if err != nil {
		return storeForOrgError(err)
	}

	title, version, docType, err := resolveDocument(st, req.DocumentID)
	if err != nil {
		return echo.NewHTTPError(http.StatusNotFound, err.Error())
	}

	// review_assignments.reviewer_id is NOT NULL and AddReviewAssignmentTx resolves
	// the email with a subselect, so an unknown reviewer would otherwise surface as
	// a NOT NULL violation (500). Validate up front for a readable 400 instead.
	for _, reviewer := range reviewers {
		if _, err := s.db.ValidateOrgUser(ctx, orgID, reviewer); err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, err.Error())
		}
	}

	existing, err := s.db.GetActiveReviewForDocument(ctx, orgID, req.DocumentID)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, fmt.Sprintf("checking existing reviews: %v", err))
	}
	if existing != nil {
		return c.JSON(http.StatusConflict, map[string]interface{}{
			"error":     "an open review already exists for this document",
			"review_id": existing.ID,
			"status":    existing.Status,
		})
	}

	// Body's Description maps to legacy Message field for backward compat.
	message := req.Message
	if message == "" {
		message = req.Description
	}

	review, err := s.createReviewWithAssignments(ctx, st, orgID, actor, req.DocumentID, title, version, docType, message, reviewers)
	if err != nil {
		return reviewCreateHTTPError(err)
	}
	return c.JSON(http.StatusCreated, review)
}

func (s *Server) handleGetReview(c echo.Context) error {
	orgID := getOrgID(c)
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		return apiError(http.StatusBadRequest, CodeInvalidEntityID, Entity("review"))
	}
	review, err := s.db.GetReview(c.Request().Context(), orgID, id)
	if err != nil {
		return apiError(http.StatusNotFound, CodeNotFound, Entity("review"))
	}
	// Return flat review with author_is_agent enrichment
	type reviewWithAgent struct {
		*db.Review
		AuthorIsAgent bool `json:"author_is_agent"`
		// Set for approved and changes_requested reviews, where the author's
		// resubmit or publish depends on them; see reviewEditState.
		ChangedSinceSent *bool `json:"changed_since_sent,omitempty"`
		HasReviewerEdits *bool `json:"has_reviewer_edits,omitempty"`
	}
	resp := &reviewWithAgent{
		Review:        review,
		AuthorIsAgent: s.db.IsUserAgent(c.Request().Context(), review.RequestedBy),
	}
	if review.Status == "approved" || review.Status == "changes_requested" {
		if st, err := s.storeForOrg(c.Request().Context(), orgID); err == nil {
			changed, edits := reviewEditState(st, resolveDocPathFromStore(st, review.DocumentID), review)
			resp.ChangedSinceSent, resp.HasReviewerEdits = &changed, &edits
		}
	}
	return c.JSON(http.StatusOK, resp)
}

func (s *Server) handleListReviewAssignments(c echo.Context) error {
	orgID := getOrgID(c)
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		return apiError(http.StatusBadRequest, CodeInvalidEntityID, Entity("review"))
	}
	assignments, err := s.db.ListAssignmentsForReview(c.Request().Context(), orgID, id)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}

	// Enrich with is_agent flag for AI review detection
	type enrichedAssignment struct {
		db.ReviewAssignment
		IsAgent bool `json:"is_agent"`
	}
	enriched := make([]enrichedAssignment, len(assignments))
	for i, a := range assignments {
		enriched[i] = enrichedAssignment{
			ReviewAssignment: a,
			IsAgent:          s.db.IsUserAgent(c.Request().Context(), a.Reviewer),
		}
	}
	return c.JSON(http.StatusOK, map[string]interface{}{"data": enriched})
}

func (s *Server) handleUpdateReviewStatus(c echo.Context) error {
	if err := requireRole(c, "admin", "manager"); err != nil {
		return err
	}
	orgID := getOrgID(c)
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		return apiError(http.StatusBadRequest, CodeInvalidEntityID, Entity("review"))
	}
	var req struct {
		Status string `json:"status"`
	}
	if err := c.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}

	// This endpoint only allows closing a review. All other transitions
	// happen through dedicated handlers (approve, merge, resubmit).
	if req.Status != "closed" {
		return echo.NewHTTPError(http.StatusBadRequest, "this endpoint only supports closing reviews; use the dedicated approve/merge/resubmit endpoints for other transitions")
	}

	ctx := c.Request().Context()
	actor := getUserEmail(c)

	review, err := s.db.GetReview(ctx, orgID, id)
	if err != nil {
		return apiError(http.StatusNotFound, CodeNotFound, Entity("review"))
	}
	if review.Status == "closed" || review.Status == "merged" {
		return apiError(http.StatusConflict, CodeReviewAlreadyStatus, Status(review.Status))
	}

	if err := s.db.UpdateReviewStatusFrom(ctx, orgID, id, "closed", db.LiveReviewStatuses); err != nil {
		if errors.Is(err, db.ErrReviewStatusChanged) {
			return apiError(http.StatusConflict, CodeReviewAlreadyStatus, Status("closed"))
		}
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}

	if st, stErr := s.storeForOrg(ctx, orgID); stErr == nil {
		if archErr := st.ArchiveReviewBranch(id); archErr != nil {
			fmt.Printf("warning: failed to archive review branch for review %d: %v\n", id, archErr)
		}
	}

	s.logAndNotify(ctx, orgID, &db.Activity{
		ReviewID: &id,
		Actor:    actor,
		Action:   "review_status_changed",
		Detail:   fmt.Sprintf("Review #%d closed by %s", id, actor),
	})
	return c.JSON(http.StatusOK, map[string]string{"status": "closed"})
}

// forwardRefusal says why a review in this status, with these assignments,
// cannot be forwarded, or nil when it can. Forwarding only adds reviewers and
// never changes the status:
//   - closed or merged: finished, forwarding must not open it again (its
//     document may be gone);
//   - approved: the new assignment would stay pending on a mergeable review
//     (merge checks the status and policy only), so it is refused as send does;
//   - changes_requested with a proposed revision: the author can accept it and
//     publish at once (accept-and-merge does not wait for pending reviewers), so
//     the new reviewer would be skipped.
func forwardRefusal(status string, assignments []db.ReviewAssignment) *echo.HTTPError {
	switch status {
	case "merged", "closed":
		return apiError(http.StatusBadRequest, CodeReviewWrongStatus, Status(status))
	case "approved":
		return apiError(http.StatusConflict, CodeReviewAwaitingPublication)
	case "changes_requested":
		for _, a := range assignments {
			if a.Status == "proposed_revision" {
				return apiError(http.StatusConflict, CodeReviewHasProposedRevision)
			}
		}
	}
	return nil
}

// handleForwardReview adds new reviewers to an existing review. Manager-only.
func (s *Server) handleForwardReview(c echo.Context) error {
	if err := requireRole(c, "admin", "manager"); err != nil {
		return err
	}
	orgID := getOrgID(c)
	ctx := c.Request().Context()
	actor := getUserEmail(c)

	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		return apiError(http.StatusBadRequest, CodeInvalidEntityID, Entity("review"))
	}
	var req struct {
		Reviewers []string `json:"reviewers"`
		Message   string   `json:"message"`
	}
	if err := c.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	if len(req.Reviewers) == 0 {
		return echo.NewHTTPError(http.StatusBadRequest, "at least one reviewer required")
	}

	review, err := s.db.GetReview(ctx, orgID, id)
	if err != nil {
		return apiError(http.StatusNotFound, CodeNotFound, Entity("review"))
	}
	// Add assignments in a single transaction with RLS. The checks run under the
	// review row lock, so a decision, close or merge that lands while forward
	// runs is seen here before any pending assignment is written.
	var refusal *echo.HTTPError
	txErr := s.db.WithOrgTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		status, err := db.LockReviewTx(ctx, tx, orgID, id)
		if err != nil {
			return fmt.Errorf("locking review: %w", err)
		}
		var current []db.ReviewAssignment
		if status == "changes_requested" {
			if current, err = db.ListAssignmentsForReviewTx(ctx, tx, orgID, id); err != nil {
				return fmt.Errorf("listing assignments: %w", err)
			}
		}
		if refusal = forwardRefusal(status, current); refusal != nil {
			return refusal
		}
		for _, reviewer := range req.Reviewers {
			if err := db.AddReviewAssignmentTx(ctx, tx, orgID, id, reviewer); err != nil {
				return fmt.Errorf("assigning reviewer %s: %w", reviewer, err)
			}
		}
		return nil
	})
	if refusal != nil {
		return refusal
	}
	if txErr != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, txErr.Error())
	}

	// Post-commit: notifications and emails (fire-and-forget)
	var assignments []db.ReviewAssignment
	for _, reviewer := range req.Reviewers {
		assignments = append(assignments, db.ReviewAssignment{ReviewID: id, Reviewer: reviewer, Status: "pending"})

		notifBody := fmt.Sprintf("%s forwarded review of %s (%s v%s) to you", actor, review.DocumentID, review.Title, review.Version)
		// Two frames, not one with an optional param: the "Note:" label is product
		// copy the translation owns, so it has to live inside the frame — and a
		// frame that always carries it renders a dangling label when there is no
		// note. `note` itself is the requester's own words and interpolates
		// verbatim; it is passed only to the variant that has a slot for it.
		bodyKey := NotifyKeyReviewForwardedBody
		params := map[string]any{
			"actor":   actor,
			"doc_id":  review.DocumentID,
			"title":   review.Title,
			"version": review.Version,
		}
		if req.Message != "" {
			notifBody += "\n\nNote: " + req.Message
			bodyKey = NotifyKeyReviewForwardedBodyWithNote
			params["note"] = req.Message
		}
		s.db.CreateNotificationContentByEmail(ctx, orgID, reviewer, db.NotificationContent{
			Title:    fmt.Sprintf("Review forwarded: %s", review.Title),
			TitleKey: NotifyKeyReviewForwarded,
			Body:     notifBody,
			BodyKey:  bodyKey,
			Params:   params,
			Link:     "/inbox/reviews",
		})

		// Send email notification to reviewer
		if s.mailer != nil && s.mailer.Enabled() {
			m := s.orgMail(ctx, orgID)
			_ = s.mailer.SendReviewRequestBranded(reviewer, s.userDisplayName(ctx, reviewer), s.userLabel(ctx, actor), review.DocumentID, review.Title, review.Version, m.AppURL, id, req.Message, m.Branding)
		}
	}

	detail := fmt.Sprintf("Forwarded review #%d (%s) to %s", id, review.DocumentID, strings.Join(s.userLabels(ctx, req.Reviewers), ", "))
	if req.Message != "" {
		detail += " — " + req.Message
	}
	s.logAndNotify(ctx, orgID, &db.Activity{
		DocumentID: review.DocumentID,
		ReviewID:   &id,
		Actor:      actor,
		Action:     "review_forwarded",
		Detail:     detail,
	})

	return c.JSON(http.StatusOK, map[string]interface{}{
		"status":      "forwarded",
		"reviewers":   req.Reviewers,
		"assignments": assignments,
	})
}

// --- Review Timeline ---

// handleReviewTimeline returns a chronological timeline of all activity for a review:
// activity log entries, comments, and approvals merged and sorted by time.
func (s *Server) handleReviewTimeline(c echo.Context) error {
	orgID := getOrgID(c)
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		return apiError(http.StatusBadRequest, CodeInvalidEntityID, Entity("review"))
	}
	ctx := c.Request().Context()

	// Fetch all data sources (sequential but fast).
	activities, _ := s.db.ActivityForReview(ctx, orgID, id, 200)
	comments, _ := s.db.CommentsForReview(ctx, orgID, id)
	approvals, _ := s.db.ApprovalsForReview(ctx, orgID, id)
	assignments, _ := s.db.ListAssignmentsForReview(ctx, orgID, id)
	decisions, _ := s.db.GetReviewDecisions(ctx, orgID, id)

	// Build unified timeline entries.
	type TimelineEntry struct {
		Type        string      `json:"type"` // "activity", "comment", "approval", "assignment", "decision"
		Actor       string      `json:"actor"`
		Action      string      `json:"action"`
		Detail      string      `json:"detail,omitempty"`
		Body        string      `json:"body,omitempty"`
		Quote       string      `json:"quote,omitempty"`
		Decision    string      `json:"decision,omitempty"`
		Status      string      `json:"status,omitempty"`
		Reviewer    string      `json:"reviewer,omitempty"`
		ContentHash string      `json:"content_hash,omitempty"`
		Round       int         `json:"round"`
		CreatedAt   string      `json:"created_at"`
		Data        interface{} `json:"data,omitempty"`
	}

	var timeline []TimelineEntry

	for _, a := range activities {
		timeline = append(timeline, TimelineEntry{
			Type:      "activity",
			Actor:     a.Actor,
			Action:    a.Action,
			Detail:    a.Detail,
			CreatedAt: a.CreatedAt.Format("2006-01-02T15:04:05Z07:00"),
		})
	}
	for _, c := range comments {
		timeline = append(timeline, TimelineEntry{
			Type:      "comment",
			Actor:     c.Author,
			Action:    "comment",
			Body:      c.Body,
			Quote:     c.Quote,
			Status:    c.Status,
			CreatedAt: c.CreatedAt.Format("2006-01-02T15:04:05Z07:00"),
			Data:      c,
		})
	}
	for _, a := range approvals {
		timeline = append(timeline, TimelineEntry{
			Type:      "approval",
			Actor:     a.ApprovedBy,
			Action:    a.Decision,
			Detail:    a.Comment,
			Decision:  a.Decision,
			CreatedAt: a.CreatedAt.Format("2006-01-02T15:04:05Z07:00"),
			Data:      a,
		})
	}
	for _, a := range assignments {
		timeline = append(timeline, TimelineEntry{
			Type:      "assignment",
			Reviewer:  a.Reviewer,
			Action:    "assigned",
			Status:    a.Status,
			CreatedAt: a.CreatedAt.Format("2006-01-02T15:04:05Z07:00"),
			Data:      a,
		})
	}
	for _, d := range decisions {
		timeline = append(timeline, TimelineEntry{
			Type:        "decision",
			Actor:       d.DecidedBy,
			Action:      d.Decision,
			Detail:      d.Comment,
			Decision:    d.Decision,
			ContentHash: d.ContentHash,
			CreatedAt:   d.CreatedAt.Format("2006-01-02T15:04:05Z07:00"),
			Data:        d,
		})
	}

	// Sort by created_at ascending.
	sort.Slice(timeline, func(i, j int) bool {
		return timeline[i].CreatedAt < timeline[j].CreatedAt
	})

	if timeline == nil {
		timeline = []TimelineEntry{}
	}

	// Annotate each entry with its round number.
	// Walk the sorted timeline; increment round when we hit a "review_resubmitted" entry.
	{
		round := 1
		for i := range timeline {
			if timeline[i].Type == "activity" && timeline[i].Action == "review_resubmitted" {
				round++
			}
			timeline[i].Round = round
		}
	}

	return c.JSON(http.StatusOK, map[string]interface{}{"data": timeline})
}

// handleReviewDiff returns the diff for a review (between commit_hash stored on review and current HEAD).
// reSHA matches a full lowercase git commit SHA — the only accepted form for the
// per-event diff `to` param (always a decision_log commit_ref), so arbitrary
// revision strings (HEAD~1, branch names) can't reach the diff machinery.
var reSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

func (s *Server) handleReviewDiff(c echo.Context) error {
	orgID := getOrgID(c)
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		return apiError(http.StatusBadRequest, CodeInvalidEntityID, Entity("review"))
	}
	ctx := c.Request().Context()

	review, err := s.db.GetReview(ctx, orgID, id)
	if err != nil {
		return apiError(http.StatusNotFound, CodeNotFound, Entity("review"))
	}

	st, err := s.storeForOrg(ctx, orgID)
	if err != nil {
		return storeForOrgError(err)
	}

	filePath := resolveDocPathFromStore(st, review.DocumentID)
	if filePath == "" {
		return apiError(http.StatusNotFound, CodeDocumentFileNotFound)
	}

	var diffText string

	// Detect a reviewer's proposed-revision branch (review/<id>) up front — it
	// decides the right baseline below.
	branchName := fmt.Sprintf("review/%d", id)
	toRef := "HEAD"
	branchDiff, branchErr := st.DiffSuggestion(filePath, branchName)
	hasBranch := branchErr == nil && branchDiff != ""

	// Baseline ("from") = what was sent for review (sent_head). It is set even
	// when the document was never approved, so a reviewer's proposed revision
	// diffs against what the author actually sent — not the whole document.
	// (Without this, a never-approved doc shows an empty "Previous" pane and the
	// reviewer's change is buried as "everything is new".) Fall back to the last
	// approved commit; only a first review with NOTHING proposed yet uses an
	// empty baseline, where reviewing the whole document is the point.
	// `to` scopes the diff to a single event (the per-event timeline diff, #6):
	// the reviewer's proposal commit vs its parent (commit^..commit), so an
	// author can see exactly what one revision changed. Defaults below to the
	// whole-round view.
	to := c.QueryParam("to")
	if to != "" && !reSHA.MatchString(to) {
		return echo.NewHTTPError(http.StatusBadRequest, "to must be a full commit SHA")
	}
	from := c.QueryParam("from")
	if from == "" {
		if to != "" {
			// Per-event: the proposal vs its parent. A root commit has no parent —
			// leave the baseline empty (the whole document is genuinely new).
			// Use ParentHash (direct commit object lookup) rather than "sha^" revision
			// notation, which can silently fail on some bare-repo configurations.
			if parentSHA, perr := st.ParentHash(to); perr == nil {
				from = parentSHA
			}
		} else if review.SentHead != "" && (hasBranch || review.CommitHash != "") {
			from = review.SentHead
		} else if review.CommitHash != "" {
			from = review.CommitHash
		}
	}

	if to != "" {
		// Per-event diff between two explicit commits.
		var dErr error
		diffText, dErr = st.DiffDocumentBodies(from, to, filePath)
		if dErr != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "per-event diff failed: "+dErr.Error())
		}
	} else if hasBranch && from != "" {
		// Diff what was sent (from) against the reviewer's proposed branch, so
		// "Previous" is the sent version and "Current" is the proposal.
		var dErr error
		diffText, dErr = st.DiffDocumentBodies(from, branchName, filePath)
		if dErr != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "failed to compute branch diff: "+dErr.Error())
		}
	} else if hasBranch {
		// A proposal with no baseline at all — branch vs main.
		diffText = branchDiff
	} else if from == "" {
		// First review — no base commit. Show entire current content as "added".
		raw, readErr := st.ReadFile(filePath)
		if readErr != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "reading document: "+readErr.Error())
		}
		body := store.StripFrontmatter(string(raw))
		var addedLines []string
		for _, line := range strings.Split(body, "\n") {
			addedLines = append(addedLines, "+"+line)
		}
		diffText = "@@ -0,0 +1," + strconv.Itoa(len(addedLines)) + " @@\n" + strings.Join(addedLines, "\n")
	} else {
		// Use body-only diff that strips frontmatter from both sides
		var err error
		diffText, err = st.DiffDocumentBodies(from, "HEAD", filePath)
		if err != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "failed to compute diff: "+err.Error())
		}
	}
	if to != "" {
		toRef = to
	} else if hasBranch {
		toRef = branchName
	}

	// Parse into structured lines, same as handleDocumentDiff.
	type DiffLine struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	var lines []DiffLine
	for _, line := range strings.Split(diffText, "\n") {
		if line == "" {
			continue
		}
		dl := DiffLine{Text: line}
		switch {
		case strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++"):
			dl.Type = "add"
		case strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---"):
			dl.Type = "remove"
		case strings.HasPrefix(line, "@@"):
			dl.Type = "header"
		default:
			dl.Type = "context"
		}
		lines = append(lines, dl)
	}

	// Include current HEAD and last file modification info for context.
	// updated_since_sent: true when THIS SPECIFIC FILE was modified after the review was sent.
	// Compares file content at sent_head vs current file content (not repo-level HEAD).
	currentHead, _ := st.HeadHash()
	_, fileLastTime, fileLastMsg, fileLastAuthor, _ := st.FileLastCommit(filePath)
	updatedSinceSent := false
	if review.SentHead != "" {
		relPathCheck := strings.TrimPrefix(filePath, st.Root()+"/")
		relPathCheck = strings.ReplaceAll(relPathCheck, string(filepath.Separator), "/")
		sentContent, sentErr := st.ReadFileAtRef(review.SentHead, relPathCheck)
		curContent, curErr := st.ReadFile(filePath)
		if sentErr == nil && curErr == nil {
			updatedSinceSent = string(sentContent) != string(curContent)
		}
	}

	// Return old and new body for full track-changes rendering
	var oldBody, newBody string
	relPath := strings.TrimPrefix(filePath, st.Root()+"/")
	relPath = strings.ReplaceAll(relPath, string(filepath.Separator), "/")

	// Old body: from sent_head (the snapshot sent for review)
	if from != "" {
		if raw, err := st.ReadFileAtRef(from, relPath); err == nil {
			oldBody = store.StripFrontmatter(string(raw))
		}
	}
	// New body: a specific commit (per-event), else the review branch, else HEAD.
	if to != "" {
		if raw, err := st.ReadFileAtRef(to, relPath); err == nil {
			newBody = store.StripFrontmatter(string(raw))
		}
	} else if hasBranch {
		if raw, err := st.ReadFileAtRef(branchName, relPath); err == nil {
			newBody = store.StripFrontmatter(string(raw))
		}
	} else {
		if raw, err := st.ReadFile(filePath); err == nil {
			newBody = store.StripFrontmatter(string(raw))
		}
	}

	return c.JSON(http.StatusOK, map[string]interface{}{
		"document_id":        review.DocumentID,
		"from":               from,
		"to":                 toRef,
		"has_branch":         hasBranch,
		"current_head":       currentHead,
		"sent_head":          review.SentHead,
		"updated_since_sent": updatedSinceSent,
		"last_modified":      fileLastTime.Format("2006-01-02T15:04:05Z07:00"),
		"last_modified_by":   fileLastAuthor,
		"last_commit_msg":    fileLastMsg,
		"diff":               diffText,
		"lines":              lines,
		"old_body":           oldBody,
		"new_body":           newBody,
		"round":              review.Round,
		"commit_hash":        review.CommitHash,
	})
}

// isReviewParticipant reports whether actor is the review's author or one of its
// assigned reviewers. Assignment — not role — is what grants comment rights on a
// review, so a reader assigned as a reviewer participates fully (see CLAUDE.md,
// "Review assignment grants approve/comment rights to any role").
func (s *Server) isReviewParticipant(ctx context.Context, orgID int, review *db.Review, actor string) bool {
	if review == nil || actor == "" {
		return false
	}
	if review.RequestedBy == actor {
		return true
	}
	assignments, _ := s.db.ListAssignmentsForReview(ctx, orgID, review.ID)
	for _, a := range assignments {
		if a.Reviewer == actor {
			return true
		}
	}
	return false
}

// authorizeReviewComment is the single gate for writing a comment onto a review.
// Both comment routes must call it: POST /reviews/:id/comment and POST /comments
// with a client-supplied review_id. Without it on the latter, the check here is
// decorative — one guarded door in a two-door room.
func (s *Server) authorizeReviewComment(ctx context.Context, orgID int, reviewID int, actor, role string) (*db.Review, error) {
	review, err := s.db.GetReview(ctx, orgID, reviewID)
	if err != nil {
		return nil, apiError(http.StatusNotFound, CodeNotFound, Entity("review"))
	}
	// A published or abandoned review is a closed record — nobody appends to it.
	// Checked before the participant rule so the message names the real reason.
	if review.Status == "merged" || review.Status == "closed" {
		return nil, apiError(http.StatusBadRequest, CodeReviewWrongStatus, Status(review.Status))
	}
	if role == "admin" || role == "manager" {
		return review, nil
	}
	if !s.isReviewParticipant(ctx, orgID, review, actor) {
		return nil, echo.NewHTTPError(http.StatusForbidden, "not authorized to comment on this review")
	}
	return review, nil
}

// handleAddReviewComment adds a comment tied to a specific review.
func (s *Server) handleAddReviewComment(c echo.Context) error {
	orgID := getOrgID(c)
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		return apiError(http.StatusBadRequest, CodeInvalidEntityID, Entity("review"))
	}
	ctx := c.Request().Context()

	actor := getUserEmail(c)
	role, _ := c.Get("user_role").(string)
	review, err := s.authorizeReviewComment(ctx, orgID, id, actor, role)
	if err != nil {
		return err
	}

	var req struct {
		Body           string  `json:"body"`
		Quote          string  `json:"quote"`
		ParagraphIndex *int    `json:"paragraph_index"`
		ParagraphHash  string  `json:"paragraph_hash"`
		SuggestionBody *string `json:"suggestion_body"`
	}
	if err := c.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	if req.Body == "" && (req.SuggestionBody == nil || *req.SuggestionBody == "") {
		return echo.NewHTTPError(http.StatusBadRequest, "comment body or suggestion required")
	}

	comment := &db.Comment{
		ReviewID:       &id,
		DocumentID:     review.DocumentID,
		Author:         getUserEmail(c),
		Body:           req.Body,
		Quote:          req.Quote,
		ParagraphIndex: req.ParagraphIndex,
		ParagraphHash:  req.ParagraphHash,
		Status:         "open",
	}
	if req.SuggestionBody != nil && *req.SuggestionBody != "" {
		comment.SuggestionBody = req.SuggestionBody
		pending := "pending"
		comment.SuggestionStatus = &pending
		if comment.Body == "" {
			comment.Body = "Suggested replacement for this paragraph"
		}
	}
	// #RISK-1 mentions link the reviewed document, written with the comment (#194).
	mentions := s.resolveCommentMentions(ctx, orgID, taskViewer(c), "document", review.DocumentID, comment.Body)
	if err := s.db.WithOrgTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		if err := db.AddCommentTx(ctx, tx, orgID, comment); err != nil {
			return err
		}
		return db.AddCommentReferencesTx(ctx, tx, orgID, db.CommentTypeComment, int64(comment.ID), comment.Author, mentions)
	}); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}

	action := "comment_added"
	detail := fmt.Sprintf("Comment on review #%d (%s)", id, review.DocumentID)
	if comment.SuggestionBody != nil {
		action = "suggestion_added"
		detail = fmt.Sprintf("Suggested edit on review #%d (%s)", id, review.DocumentID)
	}
	s.logAndNotify(ctx, orgID, &db.Activity{
		DocumentID: review.DocumentID,
		ReviewID:   &id,
		Actor:      getUserEmail(c),
		Action:     action,
		Detail:     detail,
	})

	// Notify anyone @-mentioned in the comment or its suggested replacement (#4).
	mentionText := req.Body
	if req.SuggestionBody != nil && *req.SuggestionBody != "" {
		mentionText += "\n" + *req.SuggestionBody
	}
	s.notifyReviewMentions(ctx, orgID, id, actor, mentionText)

	return c.JSON(http.StatusCreated, comment)
}

// handleReviewApprove records an approval/changes_requested decision on a review
// and auto-transitions the review status based on all assignment statuses.
func (s *Server) handleReviewApprove(c echo.Context) error {
	// Anyone assigned to the review can approve/request changes. Admin/manager may also
	// record a decision without an assignment — an approval counts toward the merge
	// approval policy (db/approval_policies.go) but does not by itself advance the
	// review; changes_requested/proposed_revision does move it to changes_requested.

	orgID := getOrgID(c)
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		return apiError(http.StatusBadRequest, CodeInvalidEntityID, Entity("review"))
	}
	ctx := c.Request().Context()

	review, err := s.db.GetReview(ctx, orgID, id)
	if err != nil {
		return apiError(http.StatusNotFound, CodeNotFound, Entity("review"))
	}
	// A closed or merged review is finished: a decision must not bring it back.
	if review.Status == "merged" || review.Status == "closed" {
		return apiError(http.StatusBadRequest, CodeReviewWrongStatus, Status(review.Status))
	}

	var req struct {
		Decision string `json:"decision"` // "approved" or "changes_requested"
		Comment  string `json:"comment"`
	}
	if err := c.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	if req.Decision != "approved" && req.Decision != "changes_requested" && req.Decision != "proposed_revision" {
		return echo.NewHTTPError(http.StatusBadRequest, "decision must be 'approved', 'changes_requested', or 'proposed_revision'")
	}

	actor := getUserEmail(c)

	// Self-approval blocked — author cannot approve their own review
	if actor == review.RequestedBy {
		return echo.NewHTTPError(http.StatusForbidden, "you cannot approve your own review")
	}

	// Verify the actor is an assigned reviewer or has admin/manager role.
	// Also check if the reviewer already acted in this round (non-pending = already acted).
	role, _ := c.Get("user_role").(string)
	assignments, listErr := s.db.ListAssignmentsForReview(ctx, orgID, id)
	if listErr != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to load reviewer assignments")
	}
	// A review with no assigned reviewers can never advance: the status transition
	// below is derived entirely from assignment rows, so a decision here would write
	// an approval record and leave the review permanently stuck (#301). Refuse it and
	// name the recovery path instead of returning a successful-looking no-op.
	if len(assignments) == 0 {
		return echo.NewHTTPError(http.StatusConflict,
			"this review has no assigned reviewers; add reviewers to it before submitting a decision")
	}
	if role != "admin" && role != "manager" {
		isAssigned := false
		for _, a := range assignments {
			if a.Reviewer == actor {
				isAssigned = true
				break
			}
		}
		if !isAssigned {
			return echo.NewHTTPError(http.StatusForbidden, "you are not assigned as a reviewer on this review")
		}
	}
	// Block duplicate action in the same round — reviewer already acted
	for _, a := range assignments {
		if a.Reviewer == actor && a.Status != "pending" {
			return echo.NewHTTPError(http.StatusConflict,
				fmt.Sprintf("you already submitted '%s' for this round — wait for the next round", a.Status))
		}
	}

	// Prepare approval and decision record before starting the transaction.
	approval := &db.Approval{
		ReviewID:   &id,
		DocumentID: review.DocumentID,
		Version:    review.Version,
		Round:      review.Round,
		Decision:   req.Decision,
		ApprovedBy: actor,
		Comment:    req.Comment,
	}

	decRec := &db.DecisionRecord{
		ReviewID:   &id,
		DocumentID: review.DocumentID,
		Decision:   req.Decision,
		DecidedBy:  actor,
		CommitRef:  review.CommitHash,
		Version:    review.Version,
		Comment:    req.Comment,
	}
	if u, _ := s.db.GetUserByEmail(ctx, actor); u != nil {
		decRec.DecidedByID = &u.ID
	}
	// Content hash of the text this decision is given on: the review branch if
	// it exists, otherwise the working file. Publishing compares it with the text
	// it would put in place (checkApprovedText), so it uses the same reviewText.
	if st, stErr := s.storeForOrg(ctx, orgID); stErr == nil {
		if docPath := resolveDocPathFromStore(st, review.DocumentID); docPath != "" {
			branchName := fmt.Sprintf("review/%d", id)
			if raw, readErr := reviewText(st, docPath, id); readErr == nil {
				decRec.ContentHash = contentSHA256(raw)
			}
			// Anchor the reviewer's proposal commit so the per-event diff can be
			// reconstructed later (commit^..commit), independent of the branch ref.
			if req.Decision == "proposed_revision" {
				if bh, bhErr := st.RefHash(branchName); bhErr == nil {
					decRec.CommitRef = bh
				}
			}
		}
	}

	// All DB writes in a single transaction with RLS: approval, decision record, assignment status, review status.
	var newStatus string
	finished := "closed" // the status a refused decision reports
	txErr := s.db.WithOrgTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		// Lock first: a forward or send that adds a reviewer waits for this
		// transaction, or is waited for, so allApproved below sees its assignment.
		locked, err := db.LockReviewTx(ctx, tx, orgID, id)
		if err != nil {
			return err
		}
		// Closed or merged before the lock: record nothing. (A decision that
		// changes no status would otherwise be written and answer 200.)
		if locked == "closed" || locked == "merged" {
			finished = locked
			return db.ErrReviewStatusChanged
		}
		if err := db.AddApprovalTx(ctx, tx, orgID, approval); err != nil {
			// Unique constraint on (org, review, approved_by, round) catches concurrent duplicate approvals.
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				return fmt.Errorf("CONFLICT:you already submitted a decision for this review round")
			}
			return err
		}

		if err := db.CreateDecisionRecordTx(ctx, tx, orgID, decRec); err != nil {
			return fmt.Errorf("failed to record decision: %w", err)
		}

		// Update the reviewer's assignment status.
		assignments, _ = db.ListAssignmentsForReviewTx(ctx, tx, orgID, id)
		for _, a := range assignments {
			if a.Reviewer == actor {
				if err := db.UpdateAssignmentStatusTx(ctx, tx, orgID, a.ID, req.Decision); err != nil {
					return fmt.Errorf("failed to update assignment: %w", err)
				}
				break
			}
		}

		// Auto-transition review status based on state machine.
		// Re-fetch assignments after update within the same tx.
		assignments, _ = db.ListAssignmentsForReviewTx(ctx, tx, orgID, id)
		newStatus = review.Status
		if req.Decision == "changes_requested" || req.Decision == "proposed_revision" {
			newStatus = "changes_requested"
		} else {
			// Check if ALL reviewers have approved.
			allApproved := true
			for _, a := range assignments {
				if a.Status != "approved" {
					allApproved = false
					break
				}
			}
			if allApproved && len(assignments) > 0 {
				newStatus = "approved"
			}
		}

		if newStatus != review.Status {
			if err := db.UpdateReviewStatusFromTx(ctx, tx, orgID, id, newStatus, db.LiveReviewStatuses); err != nil {
				return fmt.Errorf("failed to update review status: %w", err)
			}
		}

		return nil
	})
	if txErr != nil {
		if errors.Is(txErr, db.ErrReviewStatusChanged) {
			return apiError(http.StatusConflict, CodeReviewAlreadyStatus, Status(finished))
		}
		msg := txErr.Error()
		if strings.HasPrefix(msg, "CONFLICT:") {
			return echo.NewHTTPError(http.StatusConflict, strings.TrimPrefix(msg, "CONFLICT:"))
		}
		return echo.NewHTTPError(http.StatusInternalServerError, msg)
	}

	s.logAndNotify(ctx, orgID, &db.Activity{
		DocumentID: review.DocumentID,
		ReviewID:   &id,
		Actor:      actor,
		Action:     "review_" + req.Decision,
		Detail:     fmt.Sprintf("%s %s review #%d (%s)", actor, req.Decision, id, review.DocumentID),
	})

	if newStatus != review.Status {
		s.logAndNotify(ctx, orgID, &db.Activity{
			DocumentID: review.DocumentID,
			ReviewID:   &id,
			Actor:      "system",
			Action:     "review_status_changed",
			Detail:     fmt.Sprintf("Review #%d auto-transitioned to %s", id, newStatus),
		})
	}

	// Agent-to-agent detection: suppress human notifications when agents are still iterating.
	reviewerIsAgent := s.db.IsUserAgent(ctx, actor)
	authorIsAgent := s.db.IsUserAgent(ctx, review.RequestedBy)
	maxRounds := s.db.GetOrgSettingInt(ctx, orgID, "ai_review_max_rounds", 3)

	agentLoop := reviewerIsAgent && authorIsAgent
	escalated := false

	if agentLoop && (req.Decision == "changes_requested" || req.Decision == "proposed_revision") {
		if review.Round >= maxRounds {
			// Escalation: max rounds exceeded, notify human owner
			escalated = true
			// Find document owner for escalation
			if st, stErr := s.storeForOrg(ctx, orgID); stErr == nil {
				if filePath := resolveDocPathFromStore(st, review.DocumentID); filePath != "" {
					if doc, loadErr := st.LoadDocument(filePath); loadErr == nil && doc != nil && doc.Frontmatter.Owner != "" {
						_ = s.db.CreateNotificationContentByEmail(ctx, orgID, doc.Frontmatter.Owner, db.NotificationContent{
							Title:    "AI review escalated",
							TitleKey: NotifyKeyAIReviewEscalated,
							Body:     fmt.Sprintf("AI review of %s reached round %d without agreement. Please review and decide.", review.DocumentID, review.Round),
							BodyKey:  NotifyKeyAIReviewEscalatedBody,
							Params:   map[string]any{"doc_id": review.DocumentID, "round": review.Round},
							Link:     fmt.Sprintf("/reviews/%d", id),
						})
					}
				}
			}
			s.logAndNotify(ctx, orgID, &db.Activity{
				DocumentID: review.DocumentID,
				ReviewID:   &id,
				Actor:      "system",
				Action:     "ai_review_escalated",
				Detail:     fmt.Sprintf("AI review of %s escalated after %d rounds — human decision needed", review.DocumentID, review.Round),
			})
		} else {
			// Agent loop continues: notify author agent, suppress human notifications
			_ = s.db.CreateAgentNotification(ctx, orgID, review.RequestedBy,
				"Review changes requested",
				fmt.Sprintf("Reviewer %s requested changes on %s (round %d). Address comments and resubmit.", actor, review.DocumentID, review.Round),
				fmt.Sprintf("/reviews/%d", id))
		}
	} else {
		// Normal flow: email the review author (human or mixed)
		if s.mailer != nil && s.mailer.Enabled() {
			m := s.orgMail(ctx, orgID)
			_ = s.mailer.SendReviewDecisionBranded(review.RequestedBy, s.userDisplayName(ctx, review.RequestedBy), s.userLabel(ctx, actor), review.DocumentID, review.Title, review.Version, req.Decision, m.AppURL, m.Branding)
		}
	}

	// Auto-merge check: if policy allows and all requirements met, trigger merge
	autoMerged := false
	if newStatus == "approved" {
		autoMergeApprovals, _ := s.db.ApprovalsForReview(ctx, orgID, id)
		// A check that cannot run skips the auto-merge; the decision stays recorded.
		policyStatus, _, policyErr := s.reviewPolicy(ctx, orgID, review, assignments, autoMergeApprovals)
		if policyErr == nil && policyStatus != nil && policyStatus.CanAutoMerge {
			// Trigger merge as system actor
			if mergeErr := s.performMerge(ctx, orgID, id, review, "system (auto-merge)"); mergeErr == nil {
				autoMerged = true
			} else {
				s.logAndNotify(ctx, orgID, &db.Activity{
					DocumentID: review.DocumentID,
					ReviewID:   &id,
					Actor:      "system",
					Action:     "auto_merge_failed",
					Detail:     fmt.Sprintf("Auto-merge failed for review #%d: %v", id, mergeErr),
				})
			}
			if autoMerged {
				s.logAndNotify(ctx, orgID, &db.Activity{
					DocumentID: review.DocumentID,
					ReviewID:   &id,
					Actor:      "system",
					Action:     "review_auto_merged",
					Detail:     fmt.Sprintf("Review #%d auto-merged: policy '%s' satisfied", id, policyStatus.PolicyName),
				})
			}
		} else if policyErr != nil {
			s.logAndNotify(ctx, orgID, &db.Activity{
				DocumentID: review.DocumentID,
				ReviewID:   &id,
				Actor:      "system",
				Action:     "auto_merge_failed",
				Detail:     fmt.Sprintf("Auto-merge skipped for review #%d: %v", id, policyErr),
			})
		}
	}

	// Build response with approval context
	totalAssigned := len(assignments)
	approvedCount := 0
	var pendingReviewers []string
	for _, a := range assignments {
		if a.Status == "approved" {
			approvedCount++
		} else {
			pendingReviewers = append(pendingReviewers, a.Reviewer)
		}
	}

	resp := map[string]interface{}{
		"approval":          approval,
		"review_status":     newStatus,
		"round":             review.Round,
		"total_reviewers":   totalAssigned,
		"approved_count":    approvedCount,
		"pending_reviewers": pendingReviewers,
	}
	if autoMerged {
		resp["auto_merged"] = true
		resp["review_status"] = "merged"
	}
	if agentLoop {
		resp["agent_loop"] = true
		resp["escalated"] = escalated
	}

	return c.JSON(http.StatusOK, resp)
}

// performMerge executes the merge logic for a review. Shared by manual merge and auto-merge.
func (s *Server) performMerge(ctx context.Context, orgID int, id int, review *db.Review, actor string) error {
	// Resolve actor name
	actorName := actor
	if user, _ := s.db.GetUserByEmail(ctx, actor); user != nil && user.Name != "" {
		actorName = user.Name
	}

	st, err := s.storeForOrg(ctx, orgID)
	if err != nil {
		return fmt.Errorf("opening repository: %w", err)
	}
	target, err := s.checkReviewIncarnation(ctx, orgID, st, review)
	if err != nil {
		return err
	}
	// Every approval that counts must have been given on the text published
	// here; the branch merge below re-checks that text under the store lock.
	approvedHash, err := s.checkApprovedText(ctx, orgID, st, review, false)
	if err != nil {
		return err
	}

	// Git merge. The review branch holds the reviewer's edits; a review without
	// reviewer edits has none, and then the document is exactly what was sent
	// (checkReviewIncarnation compared it by id), so there is nothing to merge.
	branchName := fmt.Sprintf("review/%d", id)
	docPath := resolveDocPathFromStore(st, review.DocumentID)
	if docPath != "" {
		if _, branchErr := st.RefHash(branchName); branchErr == nil {
			if target.basePath != target.curPath {
				return errMovedWithReviewerEdits
			}
			baseForMerge := review.SentHead
			if baseForMerge == "" {
				baseForMerge = review.CommitHash
			}
			if _, mergeErr := st.MergeReviewBranch(docPath, branchName, approvedHash, actorName, actor, baseForMerge); mergeErr != nil {
				if mergeErr == store.ErrConflict {
					return fmt.Errorf("document was modified since review was sent")
				}
				if errors.Is(mergeErr, store.ErrBranchContentChanged) {
					return errReviewChangedSinceApproval
				}
				// The branch exists, so a missing file on it is a real problem, not a
				// no-op merge.
				return fmt.Errorf("merging review branch: %w", mergeErr)
			}
		}
	}

	if archErr := st.ArchiveReviewBranch(id); archErr != nil {
		// Non-fatal — cosmetic cleanup only, must never block a merge.
		fmt.Printf("warning: failed to archive review branch for review %d: %v\n", id, archErr)
	}

	// Update document status
	if _, err := setDocumentStatusAndVersion(st, review.DocumentID, "approved", "", actorName, actor); err != nil {
		return fmt.Errorf("updating document status: %w", err)
	}

	// Prepare data for DB operations (read-only git access, no DB writes yet)
	mergeHead, _ := st.HeadHash()

	decRec := &db.DecisionRecord{
		ReviewID:   &id,
		DocumentID: review.DocumentID,
		Decision:   "merged",
		DecidedBy:  actor,
		CommitRef:  review.CommitHash,
		Version:    review.Version,
	}
	if user, _ := s.db.GetUserByEmail(ctx, actor); user != nil {
		decRec.DecidedByID = &user.ID
	}
	if dp := resolveDocPathFromStore(st, review.DocumentID); dp != "" {
		if raw, readErr := st.ReadFile(dp); readErr == nil {
			h := sha256.Sum256(raw)
			decRec.ContentHash = hex.EncodeToString(h[:])
		}
	}

	filePath := resolveDocPathFromStore(st, review.DocumentID)
	var ver *db.DocumentVersion
	if mergeHead != "" && filePath != "" {
		ver = &db.DocumentVersion{
			DocumentID: review.DocumentID,
			Version:    review.Version,
			CommitHash: mergeHead,
			FilePath:   filePath,
			Message:    review.Message,
			CreatedBy:  actor,
		}
		if raw, readErr := st.ReadFile(filePath); readErr == nil {
			h := sha256.Sum256(raw)
			ver.ContentHash = hex.EncodeToString(h[:])
		}
		if doc, loadErr := st.LoadDocument(filePath); loadErr == nil && doc != nil {
			ver.Owner = doc.Frontmatter.Owner
			if doc.Frontmatter.ReviewCycle > 0 {
				rc := doc.Frontmatter.ReviewCycle
				ver.ReviewCycleMonths = &rc
			}
		}
	}

	// All DB writes in a single transaction — if any fails, all roll back.
	return s.db.WithOrgTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		// Store merge commit hash — needed for diff baseline on subsequent reviews
		if mergeHead != "" {
			if err := db.SetMergeCommitTx(ctx, tx, orgID, id, mergeHead); err != nil {
				return fmt.Errorf("storing merge commit: %w", err)
			}
		}

		// Update review status
		if err := db.UpdateReviewStatusFromTx(ctx, tx, orgID, id, "merged", []string{"approved"}); err != nil {
			return fmt.Errorf("updating review status: %w", err)
		}

		// Decision record
		if err := db.CreateDecisionRecordTx(ctx, tx, orgID, decRec); err != nil {
			return fmt.Errorf("creating merge decision record: %w", err)
		}

		// Record version history
		if ver != nil {
			if err := db.RecordVersionTx(ctx, tx, orgID, ver); err != nil {
				return fmt.Errorf("recording version: %w", err)
			}
		}

		return nil
	})
}

// handleMergeReview merges a review — marks it as merged (final state).
func (s *Server) handleMergeReview(c echo.Context) error {
	if err := requireRole(c, "admin", "manager"); err != nil {
		return err
	}
	orgID := getOrgID(c)
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		return apiError(http.StatusBadRequest, CodeInvalidEntityID, Entity("review"))
	}
	ctx := c.Request().Context()
	actor := getUserEmail(c)

	review, err := s.db.GetReview(ctx, orgID, id)
	if err != nil {
		return apiError(http.StatusNotFound, CodeNotFound, Entity("review"))
	}

	if review.Status != "approved" {
		return echo.NewHTTPError(http.StatusBadRequest, "review must be approved before merging")
	}

	// Enforce approval policies using the canonical check (same as auto-merge); a
	// check that cannot run refuses the merge.
	assignments, _ := s.db.ListAssignmentsForReview(ctx, orgID, id)
	mergeApprovals, _ := s.db.ApprovalsForReview(ctx, orgID, id)
	policyResult, _, err := s.reviewPolicy(ctx, orgID, review, assignments, mergeApprovals)
	if err != nil {
		return policyCheckError(err)
	}
	if policyResult != nil && !policyResult.Met {
		return policyUnmetResponse(c, policyResult)
	}

	if err := s.performMerge(ctx, orgID, id, review, actor); err != nil {
		if errors.Is(err, db.ErrReviewStatusChanged) {
			return apiError(http.StatusConflict, CodeReviewAlreadyStatus, Status("closed"))
		}
		if errors.Is(err, errReviewChangedSinceApproval) {
			return apiError(http.StatusConflict, CodeReviewChangedSinceApproval)
		}
		if strings.Contains(err.Error(), "modified since") || strings.Contains(err.Error(), "conflict") {
			return echo.NewHTTPError(http.StatusConflict, err.Error())
		}
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}

	s.logAndNotify(ctx, orgID, &db.Activity{
		DocumentID: review.DocumentID,
		ReviewID:   &id,
		Actor:      actor,
		Action:     "review_merged",
		Detail:     fmt.Sprintf("Review #%d merged — %s v%s published", id, review.DocumentID, review.Version),
	})

	return c.JSON(http.StatusOK, map[string]string{"status": "merged"})
}

// handleAcceptAndMerge lets the author accept a proposed revision and merge in one step.
// The reviewer already edited the document — author agrees, so we convert the
// proposed_revision to an approval and merge immediately.
func (s *Server) handleAcceptAndMerge(c echo.Context) error {
	if err := requireRole(c, "admin", "manager"); err != nil {
		return err
	}
	orgID := getOrgID(c)
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		return apiError(http.StatusBadRequest, CodeInvalidEntityID, Entity("review"))
	}
	ctx := c.Request().Context()
	actor := getUserEmail(c)

	review, err := s.db.GetReview(ctx, orgID, id)
	if err != nil {
		return apiError(http.StatusNotFound, CodeNotFound, Entity("review"))
	}

	// Only the author (requester) can accept a proposed revision
	if review.RequestedBy != actor {
		return echo.NewHTTPError(http.StatusForbidden, "only the review author can accept and publish")
	}

	if review.Status != "changes_requested" {
		return echo.NewHTTPError(http.StatusBadRequest, "review is not in changes_requested state")
	}

	// Verify there's actually a proposed revision
	assignments, _ := s.db.ListAssignmentsForReview(ctx, orgID, id)
	hasProposed := false
	for _, a := range assignments {
		if a.Status == "proposed_revision" {
			hasProposed = true
			break
		}
	}
	if !hasProposed {
		return echo.NewHTTPError(http.StatusBadRequest, "no proposed revision to accept")
	}

	// The accepted proposal counts as that reviewer's approval when the policy is checked.
	// Nothing is written when it is not met.
	asIfAccepted := make([]db.ReviewAssignment, len(assignments))
	copy(asIfAccepted, assignments)
	for i := range asIfAccepted {
		if asIfAccepted[i].Status == "proposed_revision" {
			asIfAccepted[i].Status = "approved"
		}
	}
	existingApprovals, _ := s.db.ApprovalsForReview(ctx, orgID, id)
	policyResult, _, policyErr := s.reviewPolicy(ctx, orgID, review, asIfAccepted, existingApprovals)
	if policyErr != nil {
		return policyCheckError(policyErr)
	}
	if policyResult != nil && !policyResult.Met {
		return policyUnmetResponse(c, policyResult)
	}

	// The proposal and every other approval that counts must be on the text
	// published: an edit after the proposal, or an approval given before it,
	// refuses here, before anything changes. performMerge checks again.
	acceptSt, err := s.storeForOrg(ctx, orgID)
	if err != nil {
		return storeForOrgError(err)
	}
	if _, err := s.checkApprovedText(ctx, orgID, acceptSt, review, true); err != nil {
		if errors.Is(err, errReviewChangedSinceApproval) {
			return apiError(http.StatusConflict, CodeReviewChangedSinceApproval)
		}
		if strings.Contains(err.Error(), "modified since") {
			return echo.NewHTTPError(http.StatusConflict, err.Error())
		}
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}

	// All DB writes in a single transaction with RLS: assignment updates, review status, approval record.
	rid := id
	txErr := s.db.WithOrgTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		for _, a := range assignments {
			if a.Status == "proposed_revision" {
				if err := db.UpdateAssignmentStatusTx(ctx, tx, orgID, a.ID, "approved"); err != nil {
					return fmt.Errorf("failed to update assignment status: %w", err)
				}
			}
		}

		if err := db.UpdateReviewStatusFromTx(ctx, tx, orgID, id, "approved", []string{"changes_requested"}); err != nil {
			return fmt.Errorf("failed to update review status: %w", err)
		}

		if err := db.AddApprovalTx(ctx, tx, orgID, &db.Approval{
			ReviewID:   &rid,
			DocumentID: review.DocumentID,
			Version:    review.Version,
			Round:      review.Round,
			Decision:   "approved",
			ApprovedBy: actor,
			Comment:    "Accepted proposed revision and published",
		}); err != nil {
			return fmt.Errorf("failed to record approval: %w", err)
		}

		return nil
	})
	if txErr != nil {
		if errors.Is(txErr, db.ErrReviewStatusChanged) {
			return apiError(http.StatusConflict, CodeReviewAlreadyStatus, Status("closed"))
		}
		return echo.NewHTTPError(http.StatusInternalServerError, txErr.Error())
	}

	// Now merge (performMerge has its own transaction)
	review.Status = "approved" // update in-memory for performMerge
	if err := s.performMerge(ctx, orgID, id, review, actor); err != nil {
		if errors.Is(err, db.ErrReviewStatusChanged) {
			return apiError(http.StatusConflict, CodeReviewAlreadyStatus, Status("closed"))
		}
		if errors.Is(err, errReviewChangedSinceApproval) {
			return apiError(http.StatusConflict, CodeReviewChangedSinceApproval)
		}
		if strings.Contains(err.Error(), "modified since") || strings.Contains(err.Error(), "conflict") {
			return echo.NewHTTPError(http.StatusConflict, err.Error())
		}
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}

	s.logAndNotify(ctx, orgID, &db.Activity{
		DocumentID: review.DocumentID,
		ReviewID:   &id,
		Actor:      actor,
		Action:     "review_merged",
		Detail:     fmt.Sprintf("Review #%d — accepted proposed revision and published %s v%s", id, review.DocumentID, review.Version),
	})

	return c.JSON(http.StatusOK, map[string]string{"status": "merged"})
}

// handleUpdateReviewContent writes document content to the review branch.
// Only assigned reviewers, the review requester, managers, and admins can edit.
func (s *Server) handleUpdateReviewContent(c echo.Context) error {
	orgID := getOrgID(c)
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		return apiError(http.StatusBadRequest, CodeInvalidEntityID, Entity("review"))
	}
	ctx := c.Request().Context()
	email := getUserEmail(c)

	// Check authorization: must be assigned reviewer, review owner, or manager/admin
	role, _ := c.Get("user_role").(string)
	if role != "admin" && role != "manager" {
		assignments, _ := s.db.ListAssignmentsForReview(ctx, orgID, id)
		isAssigned := false
		for _, a := range assignments {
			if a.Reviewer == email {
				isAssigned = true
				break
			}
		}
		if !isAssigned {
			rev, _ := s.db.GetReview(ctx, orgID, id)
			if rev == nil || rev.RequestedBy != email {
				return echo.NewHTTPError(http.StatusForbidden, "not authorized to edit this review")
			}
		}
	}

	review, err := s.db.GetReview(ctx, orgID, id)
	if err != nil {
		return apiError(http.StatusNotFound, CodeNotFound, Entity("review"))
	}
	if review.Status == "merged" || review.Status == "closed" {
		return apiError(http.StatusBadRequest, CodeReviewAlreadyStatus, Status(review.Status))
	}
	// Approved text is what gets published: an edit now would never be seen by
	// the approvers (publishing refuses it anyway, see checkApprovedText).
	if review.Status == "approved" {
		return apiError(http.StatusConflict, CodeReviewApprovedNoEdits)
	}

	var req struct {
		Content string `json:"content"`
	}
	if err := c.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}

	st, err := s.storeForOrg(ctx, orgID)
	if err != nil {
		return storeForOrgError(err)
	}

	docPath := resolveDocPathFromStore(st, review.DocumentID)
	if docPath == "" {
		return apiError(http.StatusNotFound, CodeDocumentFileNotFound)
	}

	// Preserve frontmatter — read from review branch first, fall back to main
	branchName := fmt.Sprintf("review/%d", id)
	relPath := strings.TrimPrefix(docPath, st.Root()+"/")
	relPath = strings.ReplaceAll(relPath, string(filepath.Separator), "/")
	raw, err := st.ReadFileAtRef(branchName, relPath)
	if err != nil {
		raw, err = st.ReadFile(docPath)
	}
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "reading document: "+err.Error())
	}
	var newContent string
	lines := strings.Split(string(raw), "\n")
	if len(lines) >= 2 && strings.TrimSpace(lines[0]) == "---" {
		endIdx := -1
		for i := 1; i < len(lines); i++ {
			if strings.TrimSpace(lines[i]) == "---" {
				endIdx = i
				break
			}
		}
		if endIdx >= 0 {
			newContent = strings.Join(lines[:endIdx+1], "\n") + "\n" + req.Content
		} else {
			newContent = req.Content
		}
	} else {
		newContent = req.Content
	}

	user, _ := s.db.GetUserByEmail(ctx, email)
	authorName := email
	if user != nil && user.Name != "" {
		authorName = user.Name
	}

	branchName = fmt.Sprintf("review/%d", id)
	message := fmt.Sprintf("review(%s): edit by %s", review.DocumentID, email)

	commitHash, err := st.CreateSuggestion(docPath, branchName, []byte(newContent), authorName, email, message)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "saving to review branch: "+err.Error())
	}

	s.logAndNotify(ctx, orgID, &db.Activity{
		DocumentID: review.DocumentID,
		ReviewID:   &id,
		Actor:      email,
		Action:     "review_edited",
		Detail:     fmt.Sprintf("Edited document in review #%d", id),
	})

	return c.JSON(http.StatusOK, map[string]string{"commit": commitHash, "branch": branchName})
}

// handleGetReviewContent returns the document content from the review branch (or main if no branch edits).
func (s *Server) handleGetReviewContent(c echo.Context) error {
	orgID := getOrgID(c)
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		return apiError(http.StatusBadRequest, CodeInvalidEntityID, Entity("review"))
	}
	ctx := c.Request().Context()

	review, err := s.db.GetReview(ctx, orgID, id)
	if err != nil {
		return apiError(http.StatusNotFound, CodeNotFound, Entity("review"))
	}

	st, err := s.storeForOrg(ctx, orgID)
	if err != nil {
		return storeForOrgError(err)
	}

	docPath := resolveDocPathFromStore(st, review.DocumentID)
	if docPath == "" {
		return apiError(http.StatusNotFound, CodeDocumentFileNotFound)
	}

	relPath := strings.TrimPrefix(docPath, st.Root()+"/")
	relPath = strings.ReplaceAll(relPath, string(filepath.Separator), "/")

	branchName := fmt.Sprintf("review/%d", id)
	// Try reading from review branch first
	content, err := st.ReadFileAtRef(branchName, relPath)
	fromBranch := true
	if err != nil {
		// No review branch — read from main
		content, err = st.ReadFile(docPath)
		fromBranch = false
		if err != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "reading document: "+err.Error())
		}
	}

	body := store.StripFrontmatter(string(content))
	return c.JSON(http.StatusOK, map[string]interface{}{
		"body":        body,
		"from_branch": fromBranch,
		"branch":      branchName,
	})
}

// --- Comments (DB-backed) ---

func (s *Server) handleAllOpenComments(c echo.Context) error {
	orgID := getOrgID(c)
	involving, err := involvingParam(c)
	if err != nil {
		return err
	}
	var comments []db.Comment
	if involving != "" {
		comments, err = s.db.OpenCommentsInvolving(c.Request().Context(), orgID, involving)
	} else {
		comments, err = s.db.AllOpenComments(c.Request().Context(), orgID)
	}
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	if comments == nil {
		comments = []db.Comment{}
	}
	return c.JSON(http.StatusOK, map[string]interface{}{"data": comments})
}

func (s *Server) handleListCommentsDB(c echo.Context) error {
	orgID := getOrgID(c)
	docID := c.Param("docId")
	var reviewFilter []int
	if rid := c.QueryParam("review_id"); rid != "" {
		if id, err := strconv.Atoi(rid); err == nil {
			reviewFilter = append(reviewFilter, id)
		}
	}
	comments, err := s.db.CommentsForDocument(c.Request().Context(), orgID, docID, reviewFilter...)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	return c.JSON(http.StatusOK, map[string]interface{}{"data": comments})
}

func (s *Server) handleAddCommentDB(c echo.Context) error {
	orgID := getOrgID(c)
	var comment db.Comment
	if err := c.Bind(&comment); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	comment.Author = getUserEmail(c) // always use authenticated user
	// A reply belongs to its parent's thread: the parent, not the client, decides
	// which review and document it lands on. Without this a reply that simply
	// omits review_id would skip the gate below.
	if comment.ParentID != nil {
		parent, err := s.db.GetComment(c.Request().Context(), orgID, *comment.ParentID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return apiError(http.StatusNotFound, CodeNotFound, Entity("comment"))
			}
			return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
		}
		// Echoing the parent's own review_id stays valid (existing clients send
		// it); naming a different one is a client error, not something to rewrite.
		if comment.ReviewID != nil && (parent.ReviewID == nil || *comment.ReviewID != *parent.ReviewID) {
			return apiError(http.StatusBadRequest, CodeInvalidRequest)
		}
		comment.ReviewID = parent.ReviewID
		comment.DocumentID = parent.DocumentID
	}
	// review_id arrives from the client (or, for a reply, from its parent), so a
	// comment aimed at a review must pass the same gate as POST
	// /reviews/:id/comment — otherwise this route is a way around it. Plain
	// document comments (no review_id) stay open to every role, which is what the
	// reader exemption in RoleMiddleware exists for.
	if comment.ReviewID != nil {
		role, _ := c.Get("user_role").(string)
		review, err := s.authorizeReviewComment(c.Request().Context(), orgID, *comment.ReviewID, comment.Author, role)
		if err != nil {
			return err
		}
		// Trust the review, not the client, for which document this lands on.
		comment.DocumentID = review.DocumentID
	}
	comment.Status = "open" // the row is inserted open; echo what was stored
	// If suggestion_body is provided, set suggestion_status to pending
	if comment.SuggestionBody != nil && *comment.SuggestionBody != "" && comment.SuggestionStatus == nil {
		pending := "pending"
		comment.SuggestionStatus = &pending
	}
	// #RISK-1 mentions link the document, written with the comment (#194).
	ctx := c.Request().Context()
	mentions := s.resolveCommentMentions(ctx, orgID, taskViewer(c), "document", comment.DocumentID, comment.Body)
	if err := s.db.WithOrgTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		if err := db.AddCommentTx(ctx, tx, orgID, &comment); err != nil {
			return err
		}
		return db.AddCommentReferencesTx(ctx, tx, orgID, db.CommentTypeComment, int64(comment.ID), comment.Author, mentions)
	}); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	detail := fmt.Sprintf("Comment on %s", comment.DocumentID)
	if comment.Quote != "" {
		snippet := comment.Quote
		if len(snippet) > 60 {
			snippet = snippet[:60] + "..."
		}
		detail = fmt.Sprintf("Comment on %s (re: %q)", comment.DocumentID, snippet)
	}
	s.db.LogActivity(c.Request().Context(), orgID, &db.Activity{
		DocumentID: comment.DocumentID,
		Actor:      getUserEmail(c),
		Action:     "comment_added",
		Detail:     detail,
	})
	if s.notifier != nil && s.notifier.Enabled() {
		link := docLink(comment.DocumentID)
		if comment.ParagraphIndex != nil {
			link += fmt.Sprintf("#p%d", *comment.ParagraphIndex)
		}
		s.notifier.Send(notify.Event{
			Actor:   getUserEmail(c),
			Action:  "comment_added",
			Detail:  detail,
			Body:    comment.Body,
			BaseURL: os.Getenv("ISMS_BASE_URL"),
			Link:    link,
		})
	}
	return c.JSON(http.StatusCreated, comment)
}

func (s *Server) handleResolveCommentDB(c echo.Context) error {
	orgID := getOrgID(c)
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		return apiError(http.StatusBadRequest, CodeInvalidEntityID, Entity("comment"))
	}
	resolvedBy := getUserEmail(c) // always use authenticated user
	ctx := c.Request().Context()

	// Resolving closes someone's open feedback, so it needs the same care as
	// writing it: admin/manager, the comment's own author, or — for a comment on
	// a review — a participant in that review (the document author resolving
	// reviewer feedback is the common case).
	comment, err := s.db.GetComment(ctx, orgID, id)
	if err != nil {
		return apiError(http.StatusNotFound, CodeNotFound, Entity("comment"))
	}
	role, _ := c.Get("user_role").(string)
	if role != "admin" && role != "manager" && comment.Author != resolvedBy {
		authorized := false
		if comment.ReviewID != nil {
			if review, revErr := s.db.GetReview(ctx, orgID, *comment.ReviewID); revErr == nil {
				authorized = s.isReviewParticipant(ctx, orgID, review, resolvedBy)
			}
		}
		if !authorized {
			return echo.NewHTTPError(http.StatusForbidden, "not authorized to resolve this comment")
		}
	}

	docID := comment.DocumentID // captured above, before resolving
	if err := s.db.ResolveComment(ctx, orgID, id, resolvedBy); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	s.logAndNotify(ctx, orgID, &db.Activity{
		DocumentID: docID,
		Actor:      getUserEmail(c),
		Action:     "comment_resolved",
		Detail:     fmt.Sprintf("Resolved comment #%d", id),
	})
	return c.JSON(http.StatusOK, map[string]string{"status": "resolved"})
}

// --- Suggestions ---

// handleAcceptSuggestion applies a suggestion's proposed text to the document on the review branch.
func (s *Server) handleAcceptSuggestion(c echo.Context) error {
	orgID := getOrgID(c)
	commentID, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		return apiError(http.StatusBadRequest, CodeInvalidEntityID, Entity("comment"))
	}
	ctx := c.Request().Context()
	actor := getUserEmail(c)

	comment, err := s.db.GetComment(ctx, orgID, commentID)
	if err != nil {
		return apiError(http.StatusNotFound, CodeNotFound, Entity("comment"))
	}
	if comment.SuggestionBody == nil || *comment.SuggestionBody == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "comment is not a suggestion")
	}
	if comment.SuggestionStatus == nil || *comment.SuggestionStatus != "pending" {
		return echo.NewHTTPError(http.StatusBadRequest, "suggestion is not pending")
	}
	if comment.ReviewID == nil {
		return echo.NewHTTPError(http.StatusBadRequest, "suggestion not attached to a review")
	}

	review, err := s.db.GetReview(ctx, orgID, *comment.ReviewID)
	if err != nil {
		return apiError(http.StatusNotFound, CodeNotFound, Entity("review"))
	}
	if review.Status == "merged" || review.Status == "closed" {
		return apiError(http.StatusBadRequest, CodeReviewWrongStatus, Status(review.Status))
	}
	// Accepting writes the review branch, which is what publishing puts in
	// place: not on an approved review (see handleUpdateReviewContent).
	if review.Status == "approved" {
		return apiError(http.StatusConflict, CodeReviewApprovedNoEdits)
	}

	// Auth: only review author or admin/manager can accept suggestions
	role, _ := c.Get("user_role").(string)
	if role != "admin" && role != "manager" && review.RequestedBy != actor {
		return echo.NewHTTPError(http.StatusForbidden, "only the document author can accept suggestions")
	}

	st, err := s.storeForOrg(ctx, orgID)
	if err != nil {
		return storeForOrgError(err)
	}
	docPath := resolveDocPathFromStore(st, review.DocumentID)
	if docPath == "" {
		return apiError(http.StatusNotFound, CodeNotFound, Entity("document"))
	}

	// Read from review branch or HEAD
	branchName := fmt.Sprintf("review/%d", *comment.ReviewID)
	relPath := strings.TrimPrefix(docPath, st.Root()+"/")
	relPath = strings.ReplaceAll(relPath, string(filepath.Separator), "/")

	var rawContent []byte
	if data, readErr := st.ReadFileAtRef(branchName, relPath); readErr == nil {
		rawContent = data
	} else if data, readErr := st.ReadFile(docPath); readErr == nil {
		rawContent = data
	} else {
		return echo.NewHTTPError(http.StatusInternalServerError, "reading document")
	}

	// Split frontmatter + body, find target paragraph
	fullContent := string(rawContent)
	fmEnd := findFrontmatterEnd(fullContent)
	var prefix, body string
	if fmEnd > 0 {
		prefix = fullContent[:fmEnd]
		body = fullContent[fmEnd:]
	} else {
		body = fullContent
	}

	paragraphs := splitMarkdownParagraphs(body)
	targetIdx := -1

	// Match by index + quote verification
	if comment.ParagraphIndex != nil {
		idx := *comment.ParagraphIndex
		if idx >= 0 && idx < len(paragraphs) && (comment.Quote == "" || strings.Contains(paragraphs[idx], comment.Quote[:min(len(comment.Quote), 50)])) {
			targetIdx = idx
		}
	}
	// Fallback: scan by quote content
	if targetIdx == -1 && comment.Quote != "" {
		needle := comment.Quote
		if len(needle) > 50 {
			needle = needle[:50]
		}
		for i, p := range paragraphs {
			if strings.Contains(p, needle) {
				targetIdx = i
				break
			}
		}
	}
	if targetIdx == -1 {
		return echo.NewHTTPError(http.StatusConflict, "target paragraph not found — document may have changed")
	}

	// Replace paragraph and commit to review branch
	paragraphs[targetIdx] = *comment.SuggestionBody
	newBody := strings.Join(paragraphs, "\n\n")
	newContent := prefix + newBody

	user, _ := s.db.GetUserByEmail(ctx, actor)
	authorName := actor
	if user != nil && user.Name != "" {
		authorName = user.Name
	}
	message := fmt.Sprintf("review(%s): accept suggestion #%d by %s", review.DocumentID, commentID, comment.Author)
	commitHash, commitErr := st.CreateSuggestion(docPath, branchName, []byte(newContent), authorName, actor, message)
	if commitErr != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "committing suggestion: "+commitErr.Error())
	}

	if err := s.db.AcceptSuggestion(ctx, orgID, commentID, actor); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}

	s.logAndNotify(ctx, orgID, &db.Activity{
		DocumentID: review.DocumentID,
		ReviewID:   comment.ReviewID,
		Actor:      actor,
		Action:     "suggestion_accepted",
		Detail:     fmt.Sprintf("Accepted suggestion #%d by %s", commentID, comment.Author),
	})

	return c.JSON(http.StatusOK, map[string]string{"status": "accepted", "commit": commitHash, "branch": branchName})
}

func (s *Server) handleRejectSuggestion(c echo.Context) error {
	orgID := getOrgID(c)
	commentID, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		return apiError(http.StatusBadRequest, CodeInvalidEntityID, Entity("comment"))
	}
	ctx := c.Request().Context()
	actor := getUserEmail(c)

	comment, err := s.db.GetComment(ctx, orgID, commentID)
	if err != nil {
		return apiError(http.StatusNotFound, CodeNotFound, Entity("comment"))
	}
	if comment.SuggestionBody == nil || comment.SuggestionStatus == nil || *comment.SuggestionStatus != "pending" {
		return echo.NewHTTPError(http.StatusBadRequest, "not a pending suggestion")
	}

	// Auth: review author or admin/manager, and review must not be merged/closed
	if comment.ReviewID != nil {
		review, _ := s.db.GetReview(ctx, orgID, *comment.ReviewID)
		if review != nil {
			if review.Status == "merged" || review.Status == "closed" {
				return apiError(http.StatusBadRequest, CodeReviewWrongStatus, Status(review.Status))
			}
			role, _ := c.Get("user_role").(string)
			if role != "admin" && role != "manager" && review.RequestedBy != actor {
				return echo.NewHTTPError(http.StatusForbidden, "only the document author can reject suggestions")
			}
		}
	}

	if err := s.db.RejectSuggestion(ctx, orgID, commentID, actor); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}

	s.logAndNotify(ctx, orgID, &db.Activity{
		DocumentID: comment.DocumentID,
		ReviewID:   comment.ReviewID,
		Actor:      actor,
		Action:     "suggestion_rejected",
		Detail:     fmt.Sprintf("Rejected suggestion #%d by %s", commentID, comment.Author),
	})

	return c.JSON(http.StatusOK, map[string]string{"status": "rejected"})
}

func (s *Server) handleListSuggestions(c echo.Context) error {
	orgID := getOrgID(c)
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		return apiError(http.StatusBadRequest, CodeInvalidEntityID, Entity("review"))
	}
	comments, err := s.db.CommentsForReview(c.Request().Context(), orgID, id)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	var suggestions []db.Comment
	for _, c := range comments {
		if c.SuggestionBody != nil {
			suggestions = append(suggestions, c)
		}
	}
	if suggestions == nil {
		suggestions = []db.Comment{}
	}
	return c.JSON(http.StatusOK, map[string]interface{}{"data": suggestions})
}

// Helper: find end of frontmatter (position after closing "---\n")
func findFrontmatterEnd(content string) int {
	lines := strings.Split(content, "\n")
	if len(lines) < 2 || strings.TrimSpace(lines[0]) != "---" {
		return 0
	}
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			pos := 0
			for j := 0; j <= i; j++ {
				pos += len(lines[j]) + 1 // +1 for newline
			}
			return pos
		}
	}
	return 0
}

// splitMarkdownParagraphs splits markdown body on double-newlines.
func splitMarkdownParagraphs(body string) []string {
	parts := regexp.MustCompile(`\n\n+`).Split(strings.TrimSpace(body), -1)
	var result []string
	for _, p := range parts {
		if strings.TrimSpace(p) != "" {
			result = append(result, p)
		}
	}
	return result
}

// --- Approvals ---

func (s *Server) handleListApprovals(c echo.Context) error {
	orgID := getOrgID(c)
	docID := c.Param("docId")
	approvals, err := s.db.ApprovalsForDocument(c.Request().Context(), orgID, docID)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	return c.JSON(http.StatusOK, map[string]interface{}{"data": approvals})
}

// --- Decision Log ---

// handleListDocumentDecisions returns all decision records for a document.
func (s *Server) handleListDocumentDecisions(c echo.Context) error {
	orgID := getOrgID(c)
	docID := c.Param("docId")
	records, err := s.db.ListDecisionRecords(c.Request().Context(), orgID, docID)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	if records == nil {
		records = []db.DecisionRecord{}
	}
	return c.JSON(http.StatusOK, map[string]interface{}{"data": records})
}

// handleListReviewDecisions returns all decision records for a specific review.
func (s *Server) handleListReviewDecisions(c echo.Context) error {
	orgID := getOrgID(c)
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		return apiError(http.StatusBadRequest, CodeInvalidEntityID, Entity("review"))
	}
	records, err := s.db.GetReviewDecisions(c.Request().Context(), orgID, id)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	if records == nil {
		records = []db.DecisionRecord{}
	}
	return c.JSON(http.StatusOK, map[string]interface{}{"data": records})
}

// --- Tasks ---

func (s *Server) handleListTasks(c echo.Context) error {
	orgID := getOrgID(c)
	page, _ := strconv.Atoi(c.QueryParam("page"))
	limit, _ := strconv.Atoi(c.QueryParam("limit"))
	involving, err := involvingParam(c)
	if err != nil {
		return err
	}
	params := db.TaskListParams{
		Page:      page,
		Limit:     limit,
		Sort:      c.QueryParam("sort"),
		Search:    c.QueryParam("q"),
		Status:    c.QueryParam("status"),
		Priority:  c.QueryParam("priority"),
		TaskType:  c.QueryParam("task_type"),
		Assignee:  c.QueryParam("assignee"),
		Involving: involving,
	}
	items, total, err := s.db.PaginatedTasks(c.Request().Context(), orgID, taskViewer(c), params)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	if params.Page < 1 {
		params.Page = 1
	}
	if params.Limit < 1 {
		params.Limit = 50
	}
	return c.JSON(http.StatusOK, map[string]interface{}{
		"data":      items,
		"total":     total,
		"page":      params.Page,
		"page_size": params.Limit,
	})
}

func (s *Server) handleTaskStats(c echo.Context) error {
	orgID := getOrgID(c)
	stats, err := s.db.TaskStats(c.Request().Context(), orgID, taskViewer(c))
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	return c.JSON(http.StatusOK, stats)
}

func (s *Server) handleCreateTask(c echo.Context) error {
	if err := requireRole(c, "admin", "manager"); err != nil {
		return err
	}
	orgID := getOrgID(c)
	var req taskCreateRequest
	if err := c.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	t := db.Task{
		Title:          req.Title,
		Description:    req.Description,
		TaskType:       req.TaskType,
		Assignee:       req.Assignee,
		Status:         req.Status,
		Priority:       req.Priority,
		DueDate:        req.DueDate,
		RecurrenceDays: req.RecurrenceDays,
		Notes:          req.Notes,
	}
	ctx := c.Request().Context()
	s.applyTaskDefaults(ctx, orgID, &t, req.Private, getUserEmail(c))
	if err := validateTaskCreate(&t); err != nil {
		return err
	}
	if err := s.validateOrgMember(c, t.Assignee); err != nil {
		return err
	}
	refs, err := s.validateReferenceInputs(ctx, orgID, taskViewer(c), req.References)
	if err != nil {
		return err
	}
	if err := s.db.CreateTask(ctx, orgID, &t); err != nil {
		return pgxHTTPError(err)
	}

	s.createReferencesForEntity(ctx, orgID, "task", t.Identifier, t.CreatedBy, refs)

	// A private task must not surface its title through the shared search index or
	// the org-wide activity feed / chat webhooks (#178 review).
	if !t.Private {
		s.searchIndex.Upsert(orgID, taskSearchEntry(&t))
	}

	s.logChange(ctx, orgID, &db.ChangelogEntry{
		EntityType: "task",
		EntityID:   int64(t.ID),
		Action:     "create",
		ChangedBy:  t.CreatedBy,
	})
	createDetail := fmt.Sprintf("Task: %s assigned to %s", t.Title, t.Assignee)
	if t.Private {
		createDetail = "Private task created"
	}
	s.logAndNotify(ctx, orgID, &db.Activity{
		Actor:  t.CreatedBy,
		Action: "task_created",
		Detail: createDetail,
	})

	// Email assignee if set
	if t.Assignee != "" && s.mailer != nil && s.mailer.Enabled() {
		m := s.orgMail(ctx, orgID)
		_ = s.mailer.SendTaskAssignedBranded(t.Assignee, s.userDisplayName(ctx, t.Assignee), s.userLabel(ctx, t.CreatedBy), t.Title, t.Priority, m.AppURL, m.Branding)
	}

	return c.JSON(http.StatusCreated, t)
}

func (s *Server) handleUpdateTaskStatus(c echo.Context) error {
	if err := requireRole(c, "admin", "manager", "contributor"); err != nil {
		return err
	}
	orgID := getOrgID(c)
	ctx := c.Request().Context()
	id, err := s.resolveTaskID(c.Request().Context(), orgID, c.Param("id"))
	if errors.Is(err, errInvalidID) {
		return apiError(http.StatusBadRequest, CodeInvalidEntityID, Entity("task"))
	} else if err != nil {
		return apiError(http.StatusNotFound, CodeNotFound, Entity("task"))
	}
	var req struct {
		Status string `json:"status"`
	}
	if err := c.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	if err := validateEnum("status", req.Status, db.TaskStatuses); err != nil {
		return err
	}
	before, err := s.db.GetTask(ctx, orgID, id)
	if err != nil {
		return apiError(http.StatusNotFound, CodeNotFound, Entity("task"))
	}
	// A private task the caller can't see must look absent: 404, never 403 (#178).
	if !canViewTask(c, before) {
		return apiError(http.StatusNotFound, CodeNotFound, Entity("task"))
	}
	// Ownership: a contributor may advance the status of a task assigned to them
	// (doing their own work), but not other people's tasks. Managers/admins may
	// change any task's status (#23).
	if !canActOnAssignment(c, before.Assignee) {
		return echo.NewHTTPError(http.StatusForbidden, "contributors can only change the status of tasks assigned to them")
	}
	if err := s.db.UpdateTaskStatus(ctx, orgID, id, req.Status); err != nil {
		if conflict := s.liveChangeTaskConflict(ctx, orgID, id, err); conflict != nil {
			return conflict
		}
		return pgxHTTPError(err)
	}
	after, err := s.db.GetTask(ctx, orgID, id)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	actor := getUserEmail(c)
	if changes := db.DiffFields("task", int64(id), actor, "", before.ToChangeMap(), after.ToChangeMap()); len(changes) > 0 {
		s.logChanges(ctx, orgID, changes)
	}
	s.logAndNotify(ctx, orgID, &db.Activity{
		Actor:  actor,
		Action: "task_status_changed",
		Detail: fmt.Sprintf("Task #%d status changed to %s", id, req.Status),
	})
	// Tell the creator when someone else moves their task (#205). Not the actor
	// themselves, and not on a repeat of the same status. An unknown creator
	// email resolves to no user and writes nothing.
	if before.CreatedBy != "" && before.CreatedBy != actor && before.Status != req.Status {
		s.db.CreateNotificationContentByEmail(ctx, orgID, before.CreatedBy, db.NotificationContent{
			Title:    fmt.Sprintf("Task %s: %s", strings.ReplaceAll(req.Status, "_", " "), before.Title),
			TitleKey: NotifyKeyTaskStatusChanged,
			Body:     fmt.Sprintf("%s changed task #%d to %s", actor, id, strings.ReplaceAll(req.Status, "_", " ")),
			BodyKey:  NotifyKeyTaskStatusChangedBody,
			Params:   map[string]any{"actor": actor, "title": before.Title, "id": id, "status": req.Status},
			Link:     "/inbox/tasks",
		})
	}
	return c.JSON(http.StatusOK, map[string]string{"status": req.Status})
}

// handleUpdateTaskNotes lets the assignee write the notes of their own task
// without the wide update, which stays manager/admin (#203).
func (s *Server) handleUpdateTaskNotes(c echo.Context) error {
	if err := requireRole(c, "admin", "manager", "contributor"); err != nil {
		return err
	}
	orgID := getOrgID(c)
	ctx := c.Request().Context()
	id, err := s.resolveTaskID(c.Request().Context(), orgID, c.Param("id"))
	if errors.Is(err, errInvalidID) {
		return apiError(http.StatusBadRequest, CodeInvalidEntityID, Entity("task"))
	} else if err != nil {
		return apiError(http.StatusNotFound, CodeNotFound, Entity("task"))
	}
	var req struct {
		Notes *string `json:"notes"`
	}
	if err := c.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	if req.Notes == nil {
		return echo.NewHTTPError(http.StatusBadRequest, "notes is required")
	}
	user := getUserEmail(c)
	// Lock the task, check visibility and ownership on the locked row, and write
	// the note and its history in one transaction, so a reassignment in between
	// can't be overwritten and the history can't be lost (#203).
	var after *db.Task
	if err := s.db.WithOrgTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		before, err := db.GetTaskForUpdateTx(ctx, tx, orgID, id)
		if err != nil {
			return err
		}
		// A private task the caller can't see must look absent, before ownership.
		if !canViewTask(c, before) {
			return apiError(http.StatusNotFound, CodeNotFound, Entity("task"))
		}
		if !canActOnAssignment(c, before.Assignee) {
			return echo.NewHTTPError(http.StatusForbidden, "contributors can only edit the notes of tasks assigned to them")
		}
		if err := db.UpdateTaskNotesTx(ctx, tx, orgID, id, *req.Notes); err != nil {
			return err
		}
		a, err := db.GetTaskForUpdateTx(ctx, tx, orgID, id)
		if err != nil {
			return err
		}
		after = a
		return db.LogChangesTx(ctx, tx, orgID, db.DiffFields("task", int64(id), user, "", before.ToChangeMap(), after.ToChangeMap()))
	}); err != nil {
		var he *echo.HTTPError
		if errors.As(err, &he) {
			return he
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return apiError(http.StatusNotFound, CodeNotFound, Entity("task"))
		}
		return pgxHTTPError(err)
	}

	updateDetail := fmt.Sprintf("Task #%d: %s", id, after.Title)
	if after.Private {
		updateDetail = fmt.Sprintf("Task #%d updated (private)", id)
	}
	s.logAndNotify(ctx, orgID, &db.Activity{
		Actor:  user,
		Action: "task_updated",
		Detail: updateDetail,
	})
	return c.JSON(http.StatusOK, after)
}

func (s *Server) handleGetTask(c echo.Context) error {
	orgID := getOrgID(c)
	id, err := s.resolveTaskID(c.Request().Context(), orgID, c.Param("id"))
	if errors.Is(err, errInvalidID) {
		return apiError(http.StatusBadRequest, CodeInvalidEntityID, Entity("task"))
	} else if err != nil {
		return apiError(http.StatusNotFound, CodeNotFound, Entity("task"))
	}
	task, err := s.db.GetTask(c.Request().Context(), orgID, id)
	if err != nil {
		return apiError(http.StatusNotFound, CodeNotFound, Entity("task"))
	}
	if !canViewTask(c, task) {
		return apiError(http.StatusNotFound, CodeNotFound, Entity("task"))
	}
	return c.JSON(http.StatusOK, task)
}

// prepareTaskUpdate validates req and returns old with req merged in. Shared by
// handleUpdateTask and the suggestion apply handler so PUT and apply accept and
// write exactly the same fields (#200).
func (s *Server) prepareTaskUpdate(ctx context.Context, orgID int, old *db.Task, req *taskUpdateRequest) (db.Task, error) {
	if req.Status != nil {
		if err := validateEnum("status", *req.Status, db.TaskStatuses); err != nil {
			return db.Task{}, err
		}
	}
	if req.Priority != nil {
		if err := validateEnum("priority", *req.Priority, db.TaskPriorities); err != nil {
			return db.Task{}, err
		}
	}
	if req.TaskType != nil {
		if err := validateEnum("task_type", *req.TaskType, db.TaskTypes); err != nil {
			return db.Task{}, err
		}
	}
	if req.Assignee != nil && *req.Assignee != "" {
		if err := s.validateOrgMemberIn(ctx, orgID, *req.Assignee); err != nil {
			return db.Task{}, err
		}
	}
	t := *old
	if req.Title != nil {
		t.Title = *req.Title
	}
	if req.Description != nil {
		t.Description = *req.Description
	}
	if req.TaskType != nil {
		t.TaskType = *req.TaskType
	}
	if req.Assignee != nil {
		t.Assignee = *req.Assignee
	}
	if req.Status != nil {
		t.Status = *req.Status
	}
	if req.Priority != nil {
		t.Priority = *req.Priority
	}
	if req.DueDate.Set {
		t.DueDate = req.DueDate.Value
	}
	if req.RecurrenceDays.Set {
		t.RecurrenceDays = req.RecurrenceDays.Value
	}
	if req.Notes != nil {
		t.Notes = *req.Notes
	}
	if req.Private != nil {
		t.Private = *req.Private
	}
	return t, nil
}

func (s *Server) handleUpdateTask(c echo.Context) error {
	if err := requireRole(c, "admin", "manager"); err != nil {
		return err
	}
	orgID := getOrgID(c)
	ctx := c.Request().Context()
	id, err := s.resolveTaskID(c.Request().Context(), orgID, c.Param("id"))
	if errors.Is(err, errInvalidID) {
		return apiError(http.StatusBadRequest, CodeInvalidEntityID, Entity("task"))
	} else if err != nil {
		return apiError(http.StatusNotFound, CodeNotFound, Entity("task"))
	}

	old, err := s.db.GetTask(ctx, orgID, id)
	if err != nil {
		return apiError(http.StatusNotFound, CodeNotFound, Entity("task"))
	}

	var req taskUpdateRequest
	if err := c.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	t, err := s.prepareTaskUpdate(ctx, orgID, old, &req)
	if err != nil {
		return err
	}
	t.ID = id

	if err := s.db.UpdateTask(ctx, orgID, &t); err != nil {
		if conflict := s.liveChangeTaskConflict(ctx, orgID, id, err); conflict != nil {
			return conflict
		}
		return pgxHTTPError(err)
	}

	user := getUserEmail(c)
	diffs := db.DiffFields("task", int64(id), user, "", old.ToChangeMap(), t.ToChangeMap())
	s.logChanges(ctx, orgID, diffs)

	// Keep the search index and activity feed clear of a private task's title;
	// a public→private flip must also remove any existing index entry (#178 review).
	if t.Private {
		s.searchRemove(orgID, "task", old.Identifier)
	} else {
		s.searchIndex.Upsert(orgID, taskSearchEntry(&t))
	}

	updateDetail := fmt.Sprintf("Task #%d: %s", id, t.Title)
	if t.Private {
		updateDetail = fmt.Sprintf("Task #%d updated (private)", id)
	}
	s.logAndNotify(ctx, orgID, &db.Activity{
		Actor:  user,
		Action: "task_updated",
		Detail: updateDetail,
	})

	// Reload to get computed fields
	updated, _ := s.db.GetTask(ctx, orgID, id)
	if updated != nil {
		return c.JSON(http.StatusOK, updated)
	}
	return c.JSON(http.StatusOK, t)
}

func (s *Server) handleDeleteTask(c echo.Context) error {
	if err := requireRole(c, "admin", "manager"); err != nil {
		return err
	}
	orgID := getOrgID(c)
	ctx := c.Request().Context()
	id, err := s.resolveTaskID(c.Request().Context(), orgID, c.Param("id"))
	if errors.Is(err, errInvalidID) {
		return apiError(http.StatusBadRequest, CodeInvalidEntityID, Entity("task"))
	} else if err != nil {
		return apiError(http.StatusNotFound, CodeNotFound, Entity("task"))
	}

	task, err := s.db.GetTask(ctx, orgID, id)
	if err != nil {
		return apiError(http.StatusNotFound, CodeNotFound, Entity("task"))
	}

	if err := s.db.DeleteTask(ctx, orgID, id); err != nil {
		return pgxHTTPError(err)
	}

	user := getUserEmail(c)
	s.logChange(ctx, orgID, &db.ChangelogEntry{
		EntityType: "task",
		EntityID:   int64(id),
		Action:     "delete",
		ChangedBy:  user,
	})
	deleteDetail := fmt.Sprintf("%s: %s", task.Identifier, task.Title)
	if task.Private {
		deleteDetail = fmt.Sprintf("%s deleted (private)", task.Identifier)
	}
	s.logAndNotify(ctx, orgID, &db.Activity{
		Actor:  user,
		Action: "task_deleted",
		Detail: deleteDetail,
	})

	s.searchRemove(orgID, "task", task.Identifier)

	return c.JSON(http.StatusOK, map[string]string{"status": "deleted"})
}

// --- Tasks (DTOs) ---

type taskCreateRequest struct {
	Title          string           `json:"title"`
	Description    string           `json:"description"`
	TaskType       string           `json:"task_type"`
	Assignee       string           `json:"assignee"`
	Status         string           `json:"status"`
	Priority       string           `json:"priority"`
	DueDate        *db.Epoch        `json:"due_date"`
	RecurrenceDays *int             `json:"recurrence_days"`
	Notes          string           `json:"notes"`
	Private        *bool            `json:"private"`
	References     []ReferenceInput `json:"references"`
}

type taskUpdateRequest struct {
	Title          *string            `json:"title"`
	Description    *string            `json:"description"`
	TaskType       *string            `json:"task_type"`
	Assignee       *string            `json:"assignee"`
	Status         *string            `json:"status"`
	Priority       *string            `json:"priority"`
	DueDate        Optional[db.Epoch] `json:"due_date"`
	RecurrenceDays Optional[int]      `json:"recurrence_days"`
	Notes          *string            `json:"notes"`
	Private        *bool              `json:"private"`
}

// --- Change Requests ---

// changeCreateRequest is the API contract for creating a change request.
type changeCreateRequest struct {
	Type          string           `json:"type"`
	Title         string           `json:"title"`
	Description   string           `json:"description"`
	Justification string           `json:"justification"`
	Priority      string           `json:"priority"`
	Category      string           `json:"category"`
	RiskLevel     string           `json:"risk_level"`
	RollbackPlan  string           `json:"rollback_plan"`
	Notes         string           `json:"notes"`
	AssignedTo    string           `json:"assigned_to"`
	Status        string           `json:"status"`
	PlannedAt     *db.Epoch        `json:"planned_at"`
	References    []ReferenceInput `json:"references"`
}

// changeUpdateRequest is the API contract for updating a change request. nil /
// not Set = leave alone; null clears planned_at.
// Status, when present, is routed through UpdateChangeRequestStatus so closure
// metadata (approved_at, approved_by, implemented_at) is cleared correctly on
// reverse transitions — never inline-set via UpdateChangeRequest.
type changeUpdateRequest struct {
	Type          *string            `json:"type"`
	Title         *string            `json:"title"`
	Description   *string            `json:"description"`
	Justification *string            `json:"justification"`
	Priority      *string            `json:"priority"`
	Category      *string            `json:"category"`
	RiskLevel     *string            `json:"risk_level"`
	Status        *string            `json:"status"`
	RollbackPlan  *string            `json:"rollback_plan"`
	Notes         *string            `json:"notes"`
	AssignedTo    *string            `json:"assigned_to"`
	PlannedAt     Optional[db.Epoch] `json:"planned_at"`
}

func (s *Server) handleListChanges(c echo.Context) error {
	orgID := getOrgID(c)
	page, _ := strconv.Atoi(c.QueryParam("page"))
	limit, _ := strconv.Atoi(c.QueryParam("limit"))
	involving, err := involvingParam(c)
	if err != nil {
		return err
	}
	params := db.ChangeRequestListParams{
		Page:                page,
		Limit:               limit,
		Sort:                c.QueryParam("sort"),
		Search:              c.QueryParam("q"),
		Status:              c.QueryParam("status"),
		Priority:            c.QueryParam("priority"),
		Category:            c.QueryParam("category"),
		Assignee:            c.QueryParam("assignee"),
		Involving:           involving,
		InvolvingCanApprove: involvingCanApprove(c),
	}
	items, total, err := s.db.PaginatedChangeRequests(c.Request().Context(), orgID, params)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	if params.Page < 1 {
		params.Page = 1
	}
	if params.Limit < 1 {
		params.Limit = 50
	}
	return c.JSON(http.StatusOK, map[string]interface{}{
		"data":      items,
		"total":     total,
		"page":      params.Page,
		"page_size": params.Limit,
	})
}

func (s *Server) handleChangeStats(c echo.Context) error {
	orgID := getOrgID(c)
	stats, err := s.db.ChangeRequestStats(c.Request().Context(), orgID)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	return c.JSON(http.StatusOK, stats)
}

func (s *Server) handleGetChange(c echo.Context) error {
	orgID := getOrgID(c)
	// Accept the numeric id OR the identifier (CR-12) so deep-links resolve for
	// off-page items too (#166 review). resolveChangeID returns int64 → cast.
	id, err := s.resolveChangeID(c.Request().Context(), orgID, c.Param("id"))
	if err != nil {
		return apiError(http.StatusNotFound, CodeNotFound, Entity("change_request"))
	}
	cr, err := s.db.GetChangeRequest(c.Request().Context(), orgID, int(id))
	if err != nil {
		return apiError(http.StatusNotFound, CodeNotFound, Entity("change_request"))
	}
	return c.JSON(http.StatusOK, cr)
}

func (s *Server) handleCreateChange(c echo.Context) error {
	if err := requireRole(c, "admin", "manager"); err != nil {
		return err
	}
	orgID := getOrgID(c)
	var req changeCreateRequest
	if err := c.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	cr := db.ChangeRequest{
		Type:          req.Type,
		Title:         req.Title,
		Description:   req.Description,
		Justification: req.Justification,
		Priority:      req.Priority,
		Category:      req.Category,
		RiskLevel:     req.RiskLevel,
		RollbackPlan:  req.RollbackPlan,
		Notes:         req.Notes,
		AssignedTo:    req.AssignedTo,
		Status:        req.Status,
		PlannedAt:     req.PlannedAt,
	}
	cr.RequestedBy = getUserEmail(c) // always use authenticated user
	applyChangeDefaults(&cr)
	if err := validateChangeCreate(&cr); err != nil {
		return err
	}
	if err := s.validateOrgMember(c, cr.AssignedTo); err != nil {
		return err
	}
	ctx := c.Request().Context()
	refs, err := s.validateReferenceInputs(ctx, orgID, taskViewer(c), req.References)
	if err != nil {
		return err
	}
	if err := s.db.CreateChangeRequest(ctx, orgID, &cr); err != nil {
		return pgxHTTPError(err)
	}

	s.createReferencesForEntity(ctx, orgID, "change_request", cr.Identifier, cr.RequestedBy, refs)
	if out, err := s.db.GetChangeRequest(ctx, orgID, cr.ID); err == nil {
		cr = *out
	}

	s.logChange(ctx, orgID, &db.ChangelogEntry{
		EntityType: "change_request",
		EntityID:   int64(cr.ID),
		Action:     "create",
		ChangedBy:  cr.RequestedBy,
	})

	s.searchIndex.Upsert(orgID, changeSearchEntry(&cr))

	s.logAndNotify(ctx, orgID, &db.Activity{
		Actor:  cr.RequestedBy,
		Action: "change_requested",
		Detail: fmt.Sprintf("Change request: %s", cr.Title),
	})

	// Notify anyone @-mentioned in the change's free-text fields (#4). Create-only
	// (not on update) so re-saving a persistent field doesn't re-notify — new
	// mentions added during collaboration go through comments.
	s.notifyMentions(ctx, orgID, cr.RequestedBy,
		strings.Join([]string{cr.Description, cr.Justification, cr.Notes, cr.RollbackPlan}, "\n"),
		fmt.Sprintf("%s mentioned you in a change request", cr.RequestedBy),
		NotifyKeyMentionChangeRequest,
		entityLink("change_request", strconv.Itoa(cr.ID)))

	return c.JSON(http.StatusCreated, cr)
}

// changeApprovalWithdrawnReason is the changelog reason on the status row
// written when an edit withdraws a change's approval (#197).
const changeApprovalWithdrawnReason = "approval withdrawn: approved content was edited"

// changeSubstanceChanged reports whether updated differs from old in a field
// an approval covers. title, notes, assigned_to and planned_at are left out
// on purpose: fixing a typo, noting progress or reassigning the implementer
// does not change what was approved.
func changeSubstanceChanged(old, updated *db.ChangeRequest) bool {
	return old.Description != updated.Description ||
		old.Justification != updated.Justification ||
		old.RiskLevel != updated.RiskLevel ||
		old.RollbackPlan != updated.RollbackPlan ||
		old.Type != updated.Type ||
		old.Category != updated.Category ||
		old.Priority != updated.Priority
}

// changeApprovalWithdrawn reports whether an edit must send the change back
// to proposed: it holds an approval, it is approved or in progress, it stays
// there after this request, and the edit rewrites approved content. A change
// with no approval stamp (e.g. one master's in_progress bug already
// cleared) has nothing to withdraw. Implemented and closed changes are out
// of scope and keep their status.
func changeApprovalWithdrawn(old, updated *db.ChangeRequest, targetStatus string) bool {
	holds := old.ApprovedAt != nil && (old.Status == "approved" || old.Status == "in_progress")
	stays := targetStatus == "approved" || targetStatus == "in_progress"
	return holds && stays && changeSubstanceChanged(old, updated)
}

// prepareChangeUpdate validates req and returns old with req merged in. The
// status is validated but not applied: it goes through the dedicated transition
// function (approved_at / implemented_at), which each caller runs itself. Shared
// by handleUpdateChange and the suggestion apply handler so PUT and apply accept
// and write exactly the same fields (#200).
func (s *Server) prepareChangeUpdate(ctx context.Context, orgID int, old *db.ChangeRequest, req *changeUpdateRequest) (db.ChangeRequest, error) {
	if req.Type != nil {
		if err := validateEnum("type", *req.Type, db.ChangeTypes); err != nil {
			return db.ChangeRequest{}, err
		}
	}
	if req.Priority != nil {
		if err := validateEnum("priority", *req.Priority, db.ChangePriorities); err != nil {
			return db.ChangeRequest{}, err
		}
	}
	if req.Category != nil {
		if err := validateEnum("category", *req.Category, db.ChangeCategories); err != nil {
			return db.ChangeRequest{}, err
		}
	}
	if req.RiskLevel != nil {
		if err := validateEnum("risk_level", *req.RiskLevel, db.ChangeRiskLevels); err != nil {
			return db.ChangeRequest{}, err
		}
	}
	if req.Status != nil {
		if err := validateEnum("status", *req.Status, db.ChangeStatuses); err != nil {
			return db.ChangeRequest{}, err
		}
		// Checked against the user's own requested transition, before
		// handleUpdateChange's withdrawal override can rewrite it to
		// "proposed" — a server-initiated revocation is not the transition
		// being validated here (#423).
		if !db.ChangeStatusTransitionAllowed(old.Status, *req.Status) {
			return db.ChangeRequest{}, apiError(http.StatusConflict, CodeChangeInvalidTransition, Status(old.Status), Value(*req.Status))
		}
	}
	if req.AssignedTo != nil && *req.AssignedTo != "" {
		if err := s.validateOrgMemberIn(ctx, orgID, *req.AssignedTo); err != nil {
			return db.ChangeRequest{}, err
		}
	}
	updated := *old
	if req.Type != nil {
		updated.Type = *req.Type
	}
	if req.Title != nil {
		updated.Title = *req.Title
	}
	if req.Description != nil {
		updated.Description = *req.Description
	}
	if req.Justification != nil {
		updated.Justification = *req.Justification
	}
	if req.Priority != nil {
		updated.Priority = *req.Priority
	}
	if req.Category != nil {
		updated.Category = *req.Category
	}
	if req.RiskLevel != nil {
		updated.RiskLevel = *req.RiskLevel
	}
	if req.RollbackPlan != nil {
		updated.RollbackPlan = *req.RollbackPlan
	}
	if req.Notes != nil {
		updated.Notes = *req.Notes
	}
	if req.AssignedTo != nil {
		updated.AssignedTo = *req.AssignedTo
	}
	if req.PlannedAt.Set {
		updated.PlannedAt = req.PlannedAt.Value
	}
	return updated, nil
}

func (s *Server) handleUpdateChange(c echo.Context) error {
	if err := requireRole(c, "admin", "manager"); err != nil {
		return err
	}
	orgID := getOrgID(c)
	ctx := c.Request().Context()
	// Accept the numeric id OR the CR-12 identifier, resolved by lookup like
	// handleGetChange next door (#201). resolveChangeID returns int64 → cast.
	id64, err := s.resolveChangeID(ctx, orgID, c.Param("id"))
	if errors.Is(err, errInvalidID) {
		return errInvalidEntityID("change_request")
	} else if err != nil {
		return errNotFound("change_request")
	}
	id := int(id64)

	old, err := s.db.GetChangeRequest(ctx, orgID, id)
	if err != nil {
		return apiError(http.StatusNotFound, CodeNotFound, Entity("change_request"))
	}
	oldMap := old.ToChangeMap()

	var req changeUpdateRequest
	if err := c.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	cr, err := s.prepareChangeUpdate(ctx, orgID, old, &req)
	if err != nil {
		return err
	}
	// Rewriting approved content sends the change back to proposed, which the
	// status block below turns into a real transition (clears the approval, #197).
	target := old.Status
	if req.Status != nil {
		target = *req.Status
	}
	withdrawn := changeApprovalWithdrawn(old, &cr, target)
	if withdrawn {
		proposed := "proposed"
		req.Status = &proposed
	}
	// Route status changes through the dedicated transition function so that
	// approved_at / implemented_at are cleared correctly on reverse transitions.
	if req.Status != nil && *req.Status != old.Status {
		// Changing status is a manager/admin action — match the dedicated status
		// endpoint so the general edit endpoint can't be used as an RBAC bypass (#24).
		if err := requireRole(c, "admin", "manager"); err != nil {
			return err
		}
		if err := s.db.UpdateChangeRequestStatus(ctx, orgID, id, *req.Status, getUserEmail(c)); err != nil {
			return pgxHTTPError(err)
		}
	}
	if err := s.db.UpdateChangeRequest(ctx, orgID, id, &cr); err != nil {
		return pgxHTTPError(err)
	}
	updated, _ := s.db.GetChangeRequest(ctx, orgID, id)
	if updated == nil {
		return apiError(http.StatusNotFound, CodeNotFound, Entity("change_request"))
	}

	actor := getUserEmail(c)
	reason := ""
	if withdrawn {
		reason = changeApprovalWithdrawnReason
	}
	diffs := db.DiffFields("change_request", int64(id), actor, reason, oldMap, updated.ToChangeMap())
	if len(diffs) > 0 {
		s.logChanges(ctx, orgID, diffs)
	}

	s.searchIndex.Upsert(orgID, changeSearchEntry(updated))

	s.logAndNotify(ctx, orgID, &db.Activity{
		Actor:  actor,
		Action: "change_updated",
		Detail: fmt.Sprintf("%s updated", updated.Identifier),
	})

	// Same side effect as the dedicated status endpoint — approving via the
	// edit form must also create the implementation task, and a withdrawal
	// (including #197's) must cancel it. updated.Status is the status after
	// any withdrawal override.
	s.syncChangeFollowupTask(ctx, orgID, updated, old.Status, updated.Status, actor)

	return c.JSON(http.StatusOK, updated)
}

func (s *Server) handleUpdateChangeStatus(c echo.Context) error {
	if err := requireRole(c, "admin", "manager"); err != nil {
		return err
	}
	orgID := getOrgID(c)
	ctx := c.Request().Context()
	// Accept the numeric id OR the CR-12 identifier, resolved by lookup like
	// handleGetChange next door (#201). resolveChangeID returns int64 → cast.
	id64, err := s.resolveChangeID(ctx, orgID, c.Param("id"))
	if errors.Is(err, errInvalidID) {
		return errInvalidEntityID("change_request")
	} else if err != nil {
		return errNotFound("change_request")
	}
	id := int(id64)

	old, _ := s.db.GetChangeRequest(ctx, orgID, id)
	oldStatus := ""
	if old != nil {
		oldStatus = old.Status
	}

	var req struct {
		Status     string `json:"status"`
		ApprovedBy string `json:"approved_by"`
	}
	if err := c.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	if err := validateEnum("status", req.Status, db.ChangeStatuses); err != nil {
		return err
	}
	// old == nil (not found) falls through here and the write below no-ops,
	// same as before #423 — oldStatus is "" only in that case, and
	// ChangeStatusTransitionAllowed("", ...) would wrongly 409 a request that
	// should 404, so the guard only runs once there is a real old status.
	if old != nil && !db.ChangeStatusTransitionAllowed(oldStatus, req.Status) {
		return apiError(http.StatusConflict, CodeChangeInvalidTransition, Status(oldStatus), Value(req.Status))
	}
	// Same status is a no-op, not a transition (#423) — but execChangeStatus's
	// "approved" branch unconditionally re-stamps approved_by/approved_at, so
	// without this, a second manager re-sending "approved" silently becomes
	// the approver of record and the original approval is lost. Short-circuit
	// before that write, the same way prepareChangeUpdate's req.Status !=
	// old.Status guard already makes the edit-form PUT a no-op here.
	if old != nil && oldStatus == req.Status {
		return c.JSON(http.StatusOK, map[string]string{"status": req.Status})
	}
	req.ApprovedBy = getUserEmail(c) // always use authenticated user
	if err := s.db.UpdateChangeRequestStatus(ctx, orgID, id, req.Status, req.ApprovedBy); err != nil {
		return pgxHTTPError(err)
	}
	updated, _ := s.db.GetChangeRequest(ctx, orgID, id)
	if updated == nil {
		return apiError(http.StatusNotFound, CodeNotFound, Entity("change_request"))
	}

	actor := getUserEmail(c)
	if oldStatus != req.Status {
		ov := oldStatus
		nv := req.Status
		s.logChange(ctx, orgID, &db.ChangelogEntry{
			EntityType: "change_request",
			EntityID:   int64(id),
			Action:     "update",
			Field:      "status",
			OldValue:   &ov,
			NewValue:   &nv,
			ChangedBy:  actor,
		})
	}

	s.logAndNotify(ctx, orgID, &db.Activity{
		Actor:  actor,
		Action: "change_status_changed",
		Detail: fmt.Sprintf("Change #%d status changed to %s", id, req.Status),
	})

	// Keep the implementation task in step: created on approval, cancelled when
	// the approval is revoked (#422).
	s.syncChangeFollowupTask(ctx, orgID, updated, oldStatus, req.Status, actor)

	return c.JSON(http.StatusOK, map[string]string{"status": req.Status})
}

// liveChangeTaskConflict maps a write refused by the one-live-task-per-change
// index (#422) to a coded 409 naming the change, e.g. reopening an old done task
// while the change already has a newer open one (#478). It returns nil for any
// other error so the caller keeps its pgxHTTPError path. The live task is not
// named: it may be private. The lookup runs on the pool, not a transaction,
// because the violation has already aborted the caller's.
func (s *Server) liveChangeTaskConflict(ctx context.Context, orgID int, taskID int64, err error) error {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" || pgErr.ConstraintName != "idx_tasks_change_request_live" {
		return nil
	}
	ident, lerr := s.db.ChangeIdentifierForTask(ctx, orgID, taskID)
	if lerr != nil {
		log.Printf("liveChangeTaskConflict: resolve change of task %d: %v", taskID, lerr)
	}
	return apiError(http.StatusConflict, CodeChangeTaskAlreadyLive, Ref(ident))
}

// syncChangeFollowupTask keeps the "Implement <CR>" task in step with its change
// (#422): one task per change, found through tasks.change_request_id. Entering
// approved creates it, or reopens the cancelled one so a send-back and
// re-approval does not leave two; a revoking status (proposed, rejected)
// cancels the live one. A done task is history and is never touched, so a
// re-approval after it was finished starts a new one. Shared by the status
// endpoint, the edit form and suggestion apply so all three behave identically.
// Best-effort like the other side effects: a failed task write never fails the
// change transition, and a lost race on the one-live-task index is just skipped.
func (s *Server) syncChangeFollowupTask(ctx context.Context, orgID int, updated *db.ChangeRequest, oldStatus, newStatus, actor string) {
	if oldStatus == newStatus {
		return
	}
	existing, err := s.db.FindChangeFollowupTask(ctx, orgID, updated.ID)
	if err != nil {
		return
	}
	live := existing != nil && (existing.Status == "open" || existing.Status == "in_progress")

	if revoked, _ := db.ChangeStatusClears(newStatus); revoked {
		if live {
			s.setFollowupTaskStatus(ctx, orgID, existing, "cancelled", actor)
		}
		return
	}
	if newStatus != "approved" || live {
		return
	}

	assignee := updated.AssignedTo
	if assignee == "" {
		assignee = updated.RequestedBy
	}
	due := db.NewEpoch(time.Now().UTC().AddDate(0, 0, 14))
	title := fmt.Sprintf("Implement %s: %s", updated.Identifier, updated.Title)
	desc := fmt.Sprintf("Auto-created from approved change %s. Verify implementation and mark this task done.", updated.Identifier)

	if existing != nil && existing.Status == "cancelled" {
		before := *existing
		existing.Title, existing.Description = title, desc
		existing.Assignee, existing.Status, existing.DueDate = assignee, "open", &due
		if err := s.db.UpdateTask(ctx, orgID, existing); err != nil {
			return
		}
		existing.CompletedAt = nil
		if diffs := db.DiffFields("task", existing.ID, actor, "", before.ToChangeMap(), existing.ToChangeMap()); len(diffs) > 0 {
			s.logChanges(ctx, orgID, diffs)
		}
		s.searchIndex.Upsert(orgID, taskSearchEntry(existing))
		s.logAndNotify(ctx, orgID, &db.Activity{
			Actor:  actor,
			Action: "task_status_changed",
			Detail: fmt.Sprintf("Task #%d status changed to open (change %s approved again)", existing.ID, updated.Identifier),
		})
		s.mailFollowupAssignee(ctx, orgID, existing, assignee, actor)
		return
	}

	crID := updated.ID
	t := &db.Task{
		Title:           title,
		Description:     desc,
		TaskType:        "change_followup",
		Assignee:        assignee,
		CreatedBy:       actor,
		Status:          "open",
		Priority:        "medium",
		DueDate:         &due,
		ChangeRequestID: &crID,
	}
	if err := s.db.CreateTask(ctx, orgID, t); err == nil {
		s.logChange(ctx, orgID, &db.ChangelogEntry{
			EntityType: "task",
			EntityID:   int64(t.ID),
			Action:     "create",
			ChangedBy:  actor,
		})
		s.searchIndex.Upsert(orgID, taskSearchEntry(t))
		s.logAndNotify(ctx, orgID, &db.Activity{
			Actor:  actor,
			Action: "task_created",
			Detail: fmt.Sprintf("Auto-task %s for approved change %s", t.Identifier, updated.Identifier),
		})
		s.mailFollowupAssignee(ctx, orgID, t, assignee, actor)
	}
}

// setFollowupTaskStatus moves a change's follow-up task to status and writes
// the changelog row and activity entry the task status endpoint would.
func (s *Server) setFollowupTaskStatus(ctx context.Context, orgID int, t *db.Task, status, actor string) {
	if err := s.db.UpdateTaskStatus(ctx, orgID, t.ID, status); err != nil {
		return
	}
	after := *t
	after.Status = status
	if diffs := db.DiffFields("task", t.ID, actor, "", t.ToChangeMap(), after.ToChangeMap()); len(diffs) > 0 {
		s.logChanges(ctx, orgID, diffs)
	}
	s.logAndNotify(ctx, orgID, &db.Activity{
		Actor:  actor,
		Action: "task_status_changed",
		Detail: fmt.Sprintf("Task #%d status changed to %s (change approval withdrawn)", t.ID, status),
	})
}

func (s *Server) mailFollowupAssignee(ctx context.Context, orgID int, t *db.Task, assignee, actor string) {
	if assignee != "" && s.mailer != nil && s.mailer.Enabled() {
		m := s.orgMail(ctx, orgID)
		_ = s.mailer.SendTaskAssignedBranded(assignee, s.userDisplayName(ctx, assignee), s.userLabel(ctx, actor), t.Title, t.Priority, m.AppURL, m.Branding)
	}
}

func (s *Server) handleDeleteChange(c echo.Context) error {
	if err := requireRole(c, "admin", "manager"); err != nil {
		return err
	}
	orgID := getOrgID(c)
	ctx := c.Request().Context()
	// Accept the numeric id OR the CR-12 identifier, resolved by lookup like
	// handleGetChange next door (#201). resolveChangeID returns int64 → cast.
	id64, err := s.resolveChangeID(ctx, orgID, c.Param("id"))
	if errors.Is(err, errInvalidID) {
		return errInvalidEntityID("change_request")
	} else if err != nil {
		return errNotFound("change_request")
	}
	id := int(id64)

	cr, err := s.db.GetChangeRequest(ctx, orgID, id)
	if err != nil || cr == nil {
		return apiError(http.StatusNotFound, CodeNotFound, Entity("change_request"))
	}

	if err := s.db.DeleteChangeRequest(ctx, orgID, id); err != nil {
		return pgxHTTPError(err)
	}

	user := getUserEmail(c)
	s.logChange(ctx, orgID, &db.ChangelogEntry{
		EntityType: "change_request",
		EntityID:   int64(id),
		Action:     "delete",
		ChangedBy:  user,
	})
	s.logAndNotify(ctx, orgID, &db.Activity{
		Actor:  user,
		Action: "change_deleted",
		Detail: fmt.Sprintf("%s: %s", cr.Identifier, cr.Title),
	})

	s.searchRemove(orgID, "change", cr.Identifier)

	return c.JSON(http.StatusOK, map[string]string{"status": "deleted"})
}

// --- Implementation Status ---

func (s *Server) handleListImplementation(c echo.Context) error {
	orgID := getOrgID(c)
	itemType := c.QueryParam("type")
	status := c.QueryParam("status")
	items, err := s.db.ListImplementationStatus(c.Request().Context(), orgID, itemType, status)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	return c.JSON(http.StatusOK, map[string]interface{}{"data": items})
}

// implementationUpdateRequest is the body schema for PUT
// /documents/:itemId/implementation. Server-managed fields (ID,
// OrganizationID, ItemID, UpdatedAt) are deliberately omitted — ItemID
// comes from the URL param, and the rest are derived in the DB.
type implementationUpdateRequest struct {
	ItemType   string    `json:"item_type"`
	Status     string    `json:"status"`
	Owner      string    `json:"owner"`
	TargetDate *db.Epoch `json:"target_date"`
	Notes      string    `json:"notes"`
}

// implementationStatuses are the allowed values for ImplementationStatus.Status.
// Mirrors the schema CHECK constraint so we can return 400 instead of 23514.
var implementationStatuses = []string{"not_started", "in_progress", "implemented", "verified"}

func (s *Server) handleUpdateImplementation(c echo.Context) error {
	if err := requireRole(c, "admin", "manager"); err != nil {
		return err
	}
	orgID := getOrgID(c)
	ctx := c.Request().Context()
	itemID := c.Param("itemId")
	if itemID == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "itemId is required")
	}

	// Verify the item_id resolves to an actual document in this org's repo.
	// Falls through silently if the store can't be opened — implementation
	// rows are still org-scoped via the (org_id, item_id) WHERE clause.
	if st, stErr := s.storeForOrg(ctx, orgID); stErr == nil {
		if path := st.FindDocumentByID(itemID); path == "" {
			return echo.NewHTTPError(http.StatusNotFound, "document not found: "+itemID)
		}
	}

	var req implementationUpdateRequest
	if err := c.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	if err := validateEnum("status", req.Status, implementationStatuses); err != nil {
		return err
	}
	if req.Owner != "" {
		if err := s.validateOrgMember(c, req.Owner); err != nil {
			return err
		}
	}

	impl := db.ImplementationStatus{
		ItemID:     itemID, // from URL, not body
		ItemType:   req.ItemType,
		Status:     req.Status,
		Owner:      req.Owner,
		TargetDate: req.TargetDate,
		Notes:      req.Notes,
	}
	if err := s.db.UpsertImplementationStatus(ctx, orgID, &impl); err != nil {
		return pgxHTTPError(err)
	}
	s.logAndNotify(ctx, orgID, &db.Activity{
		DocumentID: itemID,
		Actor:      getUserEmail(c),
		Action:     "implementation_updated",
		Detail:     fmt.Sprintf("%s implementation status: %s", itemID, impl.Status),
	})
	return c.JSON(http.StatusOK, impl)
}

// statusCounts holds progress counts for a single document type.
type statusCounts struct {
	Total       int `json:"total"`
	NotStarted  int `json:"not_started"`
	InProgress  int `json:"in_progress"`
	Implemented int `json:"implemented"`
	Verified    int `json:"verified"`
}

// mapFrontmatterStatus converts git frontmatter status to implementation status.
func mapFrontmatterStatus(s string) string {
	switch s {
	case "draft", "":
		return "not_started"
	case "in_review":
		return "in_progress"
	case "approved":
		return "implemented"
	case "verified":
		return "verified"
	default:
		return "not_started"
	}
}

func (sc *statusCounts) add(status string) {
	sc.Total++
	switch status {
	case "not_started":
		sc.NotStarted++
	case "in_progress":
		sc.InProgress++
	case "implemented":
		sc.Implemented++
	case "verified":
		sc.Verified++
	default:
		sc.NotStarted++
	}
}

func (s *Server) handleImplementationProgress(c echo.Context) error {
	orgID := getOrgID(c)
	st, err := s.storeForOrg(c.Request().Context(), orgID)
	if err != nil {
		return storeForOrgError(err)
	}
	// Build a map of DB overrides keyed by item_id.
	dbOverrides := map[string]string{}
	items, err := s.db.ListImplementationStatus(c.Request().Context(), orgID, "", "")
	if err == nil {
		for _, item := range items {
			dbOverrides[item.ItemID] = item.Status
		}
	}

	// Walk all document folders dynamically from git store.
	folderCounts := map[string]statusCounts{}
	for _, folder := range st.ListDocFolders() {
		docs, _ := st.LoadDocumentsFromDir(folder)
		sc := statusCounts{}
		for _, d := range docs {
			status := mapFrontmatterStatus(d.Frontmatter.Status)
			if override, ok := dbOverrides[d.Frontmatter.DocumentID]; ok {
				status = override
			}
			sc.add(status)
		}
		folderCounts[folder] = sc
	}

	// Aggregate totals.
	var total, notStarted, inProgress, implemented, verified int
	for _, sc := range folderCounts {
		total += sc.Total
		notStarted += sc.NotStarted
		inProgress += sc.InProgress
		implemented += sc.Implemented
		verified += sc.Verified
	}

	pct := 0
	if total > 0 {
		pct = ((implemented + verified) * 100) / total
	}

	// Build by_type map using folder names as keys.
	byType := map[string]statusCounts{}
	for folder, sc := range folderCounts {
		// Use singular form as key (strip trailing 's' if present)
		key := strings.TrimSuffix(folder, "s")
		byType[key] = sc
	}

	return c.JSON(http.StatusOK, map[string]interface{}{
		"total":       total,
		"not_started": notStarted,
		"in_progress": inProgress,
		"implemented": implemented,
		"verified":    verified,
		"percent":     pct,
		"by_type":     byType,
	})
}

// handleLogo serves the org's logo from blob store.
//
// Without a query it serves the variant the admin uploaded last (see
// activeLogoVariant), SVG first when nothing says otherwise. ?variant=svg or
// ?variant=png serves only that file and answers 404 when it is absent; any
// other value is a 400.
func (s *Server) handleLogo(c echo.Context) error {
	if v := c.QueryParam("variant"); v != "" {
		if v != "svg" && v != "png" {
			return apiError(http.StatusBadRequest, CodeInvalidRequest)
		}
		if err := s.serveBrandingFile(c, "branding/logo."+v); err != nil {
			return c.NoContent(http.StatusNotFound)
		}
		return nil
	}
	paths := []string{"branding/logo.svg", "branding/logo.png"}
	if uuid := s.resolveOrgUUID(c); uuid != "" {
		ctx := c.Request().Context()
		if org, err := s.db.GetOrganizationByUUID(ctx, uuid); err == nil && s.activeLogoVariant(ctx, org.ID, uuid) == "png" {
			paths[0], paths[1] = paths[1], paths[0]
		}
	}
	return s.serveBrandingFileWithFallback(c, paths...)
}

// handleFavicon serves the org's favicon. An upload leaves only one of the
// three files, so the order only matters for older data.
func (s *Server) handleFavicon(c echo.Context) error {
	return s.serveBrandingFileWithFallback(c, "branding/favicon.svg", "branding/favicon.png", "branding/favicon.ico")
}

func (s *Server) serveBrandingFileWithFallback(c echo.Context, paths ...string) error {
	for _, p := range paths {
		if err := s.serveBrandingFile(c, p); err == nil {
			return nil
		}
	}
	return c.NoContent(http.StatusNotFound)
}

func (s *Server) serveBrandingFile(c echo.Context, blobPath string) error {
	orgUUID := s.resolveOrgUUID(c)
	if orgUUID == "" {
		return c.NoContent(http.StatusNotFound)
	}
	ctx := c.Request().Context()
	data, err := s.blobs.Get(ctx, orgUUID, blobPath)
	if err != nil || len(data) == 0 {
		return fmt.Errorf("not found: %s", blobPath)
	}
	ct := "application/octet-stream"
	if strings.HasSuffix(blobPath, ".png") {
		ct = "image/png"
	} else if strings.HasSuffix(blobPath, ".ico") {
		ct = "image/x-icon"
	} else if strings.HasSuffix(blobPath, ".svg") {
		ct = "image/svg+xml"
	} else if strings.HasSuffix(blobPath, ".jpg") || strings.HasSuffix(blobPath, ".jpeg") {
		ct = "image/jpeg"
	}
	c.Response().Header().Set("Cache-Control", "public, max-age=3600")
	return c.Blob(http.StatusOK, ct, data)
}

// resolveOrgUUID returns the org UUID from auth context, query param, or single-org auto-detect.
func (s *Server) resolveOrgUUID(c echo.Context) string {
	ctx := c.Request().Context()
	// 1. From auth context (soft-auth or full auth)
	if orgID := getOrgID(c); orgID > 0 {
		if org, err := s.db.GetOrganization(ctx, orgID); err == nil {
			return org.UUID
		}
	}
	// 2. From query param ?org=slug
	if slug := c.QueryParam("org"); slug != "" {
		if org, err := s.db.GetOrganizationBySlug(ctx, slug); err == nil {
			return org.UUID
		}
	}
	// 3. Single-org auto-detect
	if orgs, err := s.db.ListOrganizations(ctx); err == nil && len(orgs) == 1 {
		return orgs[0].UUID
	}
	return ""
}

func (s *Server) handleTerms(c echo.Context) error {
	return s.serveLegalDoc(c, s.termsFile, "Terms of Service")
}

func (s *Server) handlePrivacy(c echo.Context) error {
	return s.serveLegalDoc(c, s.privacyFile, "Privacy Policy")
}

func (s *Server) serveLegalDoc(c echo.Context, filePath, fallbackTitle string) error {
	if filePath == "" {
		return c.HTML(http.StatusNotFound, "<h1>Not configured</h1>")
	}
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return c.HTML(http.StatusNotFound, "<h1>Not found</h1>")
	}

	content := string(raw)
	title := fallbackTitle
	version := ""
	effectiveDate := ""

	// Strip YAML frontmatter and extract metadata
	if strings.HasPrefix(content, "---\n") {
		if end := strings.Index(content[4:], "\n---\n"); end >= 0 {
			fm := content[4 : 4+end]
			content = content[4+end+5:]
			// Parse frontmatter fields
			for _, line := range strings.Split(fm, "\n") {
				parts := strings.SplitN(line, ":", 2)
				if len(parts) != 2 {
					continue
				}
				key := strings.TrimSpace(parts[0])
				val := strings.TrimSpace(strings.Trim(parts[1], "\"'"))
				switch key {
				case "title":
					title = val
				case "version":
					version = val
				case "effective_date":
					effectiveDate = val
				}
			}
		}
	}

	// Render markdown to HTML
	var buf bytes.Buffer
	md := goldmark.New()
	if err := md.Convert([]byte(content), &buf); err != nil {
		return c.HTML(http.StatusInternalServerError, "<h1>Render error</h1>")
	}

	// Version/date banner
	meta := ""
	if version != "" || effectiveDate != "" {
		parts := []string{}
		if version != "" {
			parts = append(parts, "Version "+version)
		}
		if effectiveDate != "" {
			parts = append(parts, "Effective "+effectiveDate)
		}
		meta = fmt.Sprintf(`<p style="color:#64748b;font-size:0.875rem;margin-bottom:2rem;">%s</p>`, strings.Join(parts, " · "))
	}

	html := fmt.Sprintf(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="UTF-8">
<meta name="viewport" content="width=device-width, initial-scale=1.0">
<title>%s</title>
<style>
body { font-family: -apple-system, BlinkMacSystemFont, 'Segoe UI', sans-serif; max-width: 800px; margin: 40px auto; padding: 0 20px; line-height: 1.6; color: #e2e8f0; background: #0f172a; }
h1, h2, h3 { color: #f1f5f9; }
a { color: #60a5fa; }
table { border-collapse: collapse; width: 100%%; }
th, td { border: 1px solid #334155; padding: 8px 12px; text-align: left; }
th { background: #1e293b; }
code { background: #1e293b; padding: 2px 6px; border-radius: 4px; }
</style>
</head>
<body>%s%s</body>
</html>`, title, meta, buf.String())

	return c.HTML(http.StatusOK, html)
}

// --- Notifications ---

func (s *Server) handleListNotifications(c echo.Context) error {
	orgID := getOrgID(c)
	ctx := c.Request().Context()
	user, err := s.db.GetUserByEmail(ctx, getUserEmail(c))
	if err != nil {
		return apiError(http.StatusBadRequest, CodeNotFound, Entity("user"))
	}
	unreadOnly := c.QueryParam("unread") == "true"
	limit, _ := strconv.Atoi(c.QueryParam("limit"))
	if limit <= 0 {
		limit = 50
	}
	notifications, err := s.db.ListNotifications(ctx, orgID, user.ID, unreadOnly, limit)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	return c.JSON(http.StatusOK, map[string]interface{}{"data": notifications})
}

func (s *Server) handleMarkRead(c echo.Context) error {
	orgID := getOrgID(c)
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid notification id")
	}
	// Resolve authenticated user's ID for recipient check
	email := getUserEmail(c)
	user, userErr := s.db.GetUserByEmail(c.Request().Context(), email)
	if userErr != nil || user == nil {
		return apiError(http.StatusForbidden, CodeNotFound, Entity("user"))
	}
	if err := s.db.MarkRead(c.Request().Context(), orgID, id, user.ID); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	return c.JSON(http.StatusOK, map[string]string{"status": "read"})
}

func (s *Server) handleMarkAllRead(c echo.Context) error {
	orgID := getOrgID(c)
	ctx := c.Request().Context()
	user, err := s.db.GetUserByEmail(ctx, getUserEmail(c))
	if err != nil {
		return apiError(http.StatusBadRequest, CodeNotFound, Entity("user"))
	}
	if err := s.db.MarkAllRead(ctx, orgID, user.ID); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	return c.JSON(http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleUnreadCount(c echo.Context) error {
	orgID := getOrgID(c)
	ctx := c.Request().Context()
	user, err := s.db.GetUserByEmail(ctx, getUserEmail(c))
	if err != nil {
		return apiError(http.StatusBadRequest, CodeNotFound, Entity("user"))
	}
	count, err := s.db.UnreadCount(ctx, orgID, user.ID)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	return c.JSON(http.StatusOK, map[string]int{"count": count})
}

// --- Activity ---

func (s *Server) handleListActivity(c echo.Context) error {
	orgID := getOrgID(c)
	limit, _ := strconv.Atoi(c.QueryParam("limit"))
	if limit <= 0 {
		limit = 50
	}
	activities, err := s.db.RecentActivity(c.Request().Context(), orgID, limit)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	return c.JSON(http.StatusOK, map[string]interface{}{"data": activities})
}

func (s *Server) handleDocumentActivity(c echo.Context) error {
	orgID := getOrgID(c)
	docID := c.Param("docId")
	limit, _ := strconv.Atoi(c.QueryParam("limit"))
	if limit <= 0 {
		limit = 50
	}
	activities, err := s.db.ActivityForDocument(c.Request().Context(), orgID, docID, limit)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	return c.JSON(http.StatusOK, map[string]interface{}{"data": activities})
}

// --- Inbox ---

// inboxItem is the unified inbox item returned by handleInbox.
type inboxItem struct {
	Type       string   `json:"type"`
	ID         int      `json:"id"`
	DocumentID string   `json:"document_id"`
	Title      string   `json:"title"`
	Status     string   `json:"status"`
	From       string   `json:"from"`
	CreatedAt  db.Epoch `json:"created_at"`
	// Role is set on reviews ("reviewer": assigned to the caller, "author":
	// requested by the caller) and tasks ("assigned" to the caller, or
	// "delegated" by them).
	Role string `json:"role,omitempty"`
	// NeedsAction is always true in the list handleInbox returns, which only
	// carries the rows the caller has to act on; it is here so a client can
	// tell.
	NeedsAction bool `json:"needs_action,omitempty"`
}

// reviewRole maps a review's inbox_group to the role the CLI shows.
func reviewRole(group string) string {
	if group == "sent" {
		return "author"
	}
	return "reviewer"
}

func (s *Server) handleInbox(c echo.Context) error {
	orgID := getOrgID(c)
	ctx := c.Request().Context()
	actor := getUserEmail(c)
	if actor == "" {
		return apiError(http.StatusBadRequest, CodeRequired, Field("email"))
	}

	// The same scoped queries the web Inbox uses, so the two cannot disagree
	// about what is "mine". This list carries only the rows the caller has to
	// act on; `isms inbox dump` returns everything they are involved in.
	var items []inboxItem

	reviews, _, err := s.db.PaginatedReviews(ctx, orgID, db.ReviewListParams{Involving: actor, Limit: 200})
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	for _, r := range reviews {
		if !r.NeedsAction {
			continue
		}
		items = append(items, inboxItem{
			Type: "review", ID: r.ID, DocumentID: r.DocumentID,
			Title: r.Title, Status: r.Status, From: r.RequestedBy, CreatedAt: r.CreatedAt,
			Role: reviewRole(r.InboxGroup), NeedsAction: true,
		})
	}

	tasks, _, err := s.db.PaginatedTasks(ctx, orgID, taskViewer(c), db.TaskListParams{Involving: actor, Limit: 200})
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	for _, t := range tasks {
		if !t.NeedsAction {
			continue
		}
		items = append(items, inboxItem{
			Type: "task", ID: int(t.ID),
			Title: t.Title, Status: t.Status, From: t.CreatedBy, CreatedAt: t.CreatedAt,
			Role: t.InboxGroup, NeedsAction: true,
		})
	}

	comments, err := s.db.OpenCommentsInvolving(ctx, orgID, actor)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	for _, cm := range comments {
		if !cm.NeedsAction {
			continue
		}
		items = append(items, inboxItem{
			Type: "comment", ID: cm.ID, DocumentID: cm.DocumentID,
			Title: cm.Body, Status: cm.Status, From: cm.Author, CreatedAt: cm.CreatedAt,
			NeedsAction: true,
		})
	}

	if items == nil {
		items = []inboxItem{}
	}
	return c.JSON(http.StatusOK, map[string]interface{}{"data": items})
}

// handleInboxDump returns the same JSON structure as `isms inbox dump` for Claude consumption.
func (s *Server) handleInboxDump(c echo.Context) error {
	orgID := getOrgID(c)
	st, err := s.storeForOrg(c.Request().Context(), orgID)
	if err != nil {
		return storeForOrgError(err)
	}
	ctx := c.Request().Context()
	actor := getUserEmail(c)
	if actor == "" {
		return apiError(http.StatusBadRequest, CodeRequired, Field("email"))
	}

	type replyInfo struct {
		ID     int    `json:"id"`
		Author string `json:"author"`
		Body   string `json:"body"`
	}

	type commentInfo struct {
		ID             int         `json:"id"`
		DocumentID     string      `json:"document_id"`
		DocumentTitle  string      `json:"document_title,omitempty"`
		FilePath       string      `json:"file_path,omitempty"`
		Author         string      `json:"author"`
		Body           string      `json:"body"`
		Section        string      `json:"section,omitempty"`
		ParagraphIndex *int        `json:"paragraph_index,omitempty"`
		Quote          string      `json:"quote,omitempty"`
		Replies        []replyInfo `json:"replies,omitempty"`
		NeedsAction    bool        `json:"needs_action"`
	}

	type reviewInfo struct {
		ID           int    `json:"id"`
		DocumentID   string `json:"document_id"`
		Title        string `json:"title"`
		Version      string `json:"version"`
		Status       string `json:"status"`
		OpenComments int    `json:"open_comments"`
		Role         string `json:"role"`        // "reviewer" (assigned to actor) or "author" (requested by actor)
		InboxGroup   string `json:"inbox_group"` // "to_review" or "sent"
		NeedsAction  bool   `json:"needs_action"`
	}

	type taskInfo struct {
		ID          int    `json:"id"`
		Title       string `json:"title"`
		Description string `json:"description,omitempty"`
		TaskType    string `json:"task_type"`
		Priority    string `json:"priority"`
		Status      string `json:"status"`
		InboxGroup  string `json:"inbox_group"` // "assigned" to actor, or "delegated" by them
		NeedsAction bool   `json:"needs_action"`
	}

	type inboxDump struct {
		User     string        `json:"user"`
		Reviews  []reviewInfo  `json:"reviews"`
		Comments []commentInfo `json:"comments"`
		Tasks    []taskInfo    `json:"tasks"`
	}

	dump := inboxDump{User: actor}

	// Open comments the actor is part of — enriched with file paths, titles, and replies
	allOpenComments, err := s.db.OpenCommentsInvolving(ctx, orgID, actor)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}

	// Load all comments per document to find replies
	allDocComments := map[string][]db.Comment{}
	for _, cm := range allOpenComments {
		if _, loaded := allDocComments[cm.DocumentID]; !loaded {
			docComments, _ := s.db.CommentsForDocument(ctx, orgID, cm.DocumentID)
			allDocComments[cm.DocumentID] = docComments
		}
	}

	for _, cm := range allOpenComments {
		// Skip replies — they'll be nested under their parent
		if cm.ParentID != nil {
			continue
		}

		ci := commentInfo{
			ID: cm.ID, DocumentID: cm.DocumentID, Author: cm.Author,
			Body: cm.Body, Section: cm.Section, Quote: cm.Quote, NeedsAction: cm.NeedsAction,
		}
		if cm.ParagraphIndex != nil {
			ci.ParagraphIndex = cm.ParagraphIndex
		}

		// Resolve file path and title from store
		ci.FilePath = resolveDocPathFromStore(st, cm.DocumentID)
		ci.DocumentTitle = resolveDocTitle(st, cm.DocumentID)

		// Find replies to this comment (thread)
		for _, reply := range allDocComments[cm.DocumentID] {
			if reply.ParentID != nil && *reply.ParentID == cm.ID {
				ci.Replies = append(ci.Replies, replyInfo{
					ID: reply.ID, Author: reply.Author, Body: reply.Body,
				})
			}
		}

		dump.Comments = append(dump.Comments, ci)
	}

	// Everything actor is involved in, from the same queries the web Inbox
	// uses. needs_action tells the rows to act on from the ones only waiting.
	reviews, _, err := s.db.PaginatedReviews(ctx, orgID, db.ReviewListParams{Involving: actor, Limit: 200})
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	for _, r := range reviews {
		dump.Reviews = append(dump.Reviews, reviewInfo{
			ID: r.ID, DocumentID: r.DocumentID, Title: r.Title,
			Version: r.Version, Status: r.Status, OpenComments: r.OpenComments,
			Role: reviewRole(r.InboxGroup), InboxGroup: r.InboxGroup, NeedsAction: r.NeedsAction,
		})
	}

	tasks, _, err := s.db.PaginatedTasks(ctx, orgID, taskViewer(c), db.TaskListParams{Involving: actor, Limit: 200})
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	for _, t := range tasks {
		dump.Tasks = append(dump.Tasks, taskInfo{
			ID: int(t.ID), Title: t.Title, Description: t.Description,
			TaskType: t.TaskType,
			Priority: t.Priority, Status: t.Status,
			InboxGroup: t.InboxGroup, NeedsAction: t.NeedsAction,
		})
	}

	// Ensure non-nil slices for clean JSON
	if dump.Reviews == nil {
		dump.Reviews = []reviewInfo{}
	}
	if dump.Comments == nil {
		dump.Comments = []commentInfo{}
	}
	if dump.Tasks == nil {
		dump.Tasks = []taskInfo{}
	}

	return c.JSON(http.StatusOK, dump)
}

// resolveDocTitle returns a human-readable title for a document ID from the store.
func resolveDocTitle(st *store.Store, docID string) string {
	switch docID {
	case "suppliers":
		return "Supplier Register"
	case "risks":
		return "Risk Register"
	case "assets":
		return "Asset Register"
	}

	// Search all document folders for matching document_id.
	docPath := st.FindDocumentByID(docID)
	if docPath != "" {
		if pf, err := st.LoadDocument(docPath); err == nil && pf != nil {
			return pf.Frontmatter.Title
		}
	}
	return docID
}

// --- Agent Pending Actions ---

// handleAgentPendingActions returns reviews and tasks the authenticated user should act on.
// For writer agents: reviews in changes_requested where they are the author.
// For reviewer agents: reviews with pending assignments for them.
func (s *Server) handleAgentPendingActions(c echo.Context) error {
	orgID := getOrgID(c)
	ctx := c.Request().Context()
	actor := getUserEmail(c)

	// Reviews where I'm author and status is changes_requested (I need to resubmit)
	authorReviews, _ := s.db.ListReviewsByAuthorStatus(ctx, orgID, actor, "changes_requested")

	// Reviews where I'm assigned reviewer and my assignment is pending (I need to review)
	reviewerPending, _ := s.db.ListPendingAssignmentsForReviewer(ctx, orgID, actor)

	// Suggestions I created that are awaiting review
	mySuggestions, _ := s.db.ListSuggestions(ctx, orgID, db.SuggestionFilters{Status: "open", SuggestedBy: actor, Limit: 20})

	out := map[string]interface{}{
		"reviews_awaiting_resubmit": authorReviews,
		"reviews_awaiting_review":   reviewerPending,
		"my_open_suggestions":       mySuggestions,
	}

	// Open access requests for restricted trust center items, for a manager or
	// admin only. Read-only, and deliberately without the visitor's message: it
	// is free text a stranger typed, handed to an AI agent. Capped like the
	// suggestions above.
	if role, _ := c.Get("user_role").(string); role == "manager" || role == "admin" {
		reqs, err := s.db.ListTrustAccessRequests(ctx, orgID, db.TrustAccessRequestFilter{OpenOnly: true, Limit: 20})
		if err != nil {
			return trustInternalError(c, "listing access requests", err)
		}
		pending := make([]agentTrustRequest, 0, len(reqs))
		for _, r := range reqs {
			p := agentTrustRequest{ID: r.ID, CreatedAt: r.CreatedAt.Unix(), VisitorEmail: r.VisitorEmail,
				VisitorCompany: r.VisitorCompany, Reason: r.Reason, Items: []string{}}
			for _, it := range r.Items {
				if it.EffectiveStatus == db.TrustItemPending {
					p.Items = append(p.Items, it.Title)
				}
			}
			pending = append(pending, p)
		}
		out["trust_requests"] = pending
	}
	return c.JSON(http.StatusOK, out)
}

// agentTrustRequest is an open access request as get_pending_actions lists it.
type agentTrustRequest struct {
	ID             int64    `json:"id"`
	CreatedAt      int64    `json:"created_at"`
	VisitorEmail   string   `json:"visitor_email"`
	VisitorCompany string   `json:"visitor_company"`
	Reason         string   `json:"reason"`
	Items          []string `json:"items"` // titles of the items still pending
}

// --- Confirm Document Review (lightweight annual review evidence) ---

// handleConfirmDocumentReview records that a document was reviewed and found still valid.
// Creates audit evidence without requiring a full review cycle.
// Used for annual/periodic reviews where no changes are needed.
func (s *Server) handleConfirmDocumentReview(c echo.Context) error {
	if err := requireRole(c, "admin", "manager"); err != nil {
		// Contributors can confirm only if they are the document owner
		if err2 := requireRole(c, "contributor"); err2 != nil {
			return err
		}
	}
	orgID := getOrgID(c)
	ctx := c.Request().Context()
	actor := getUserEmail(c)
	docID := c.Param("docId")

	// Verify actor is document owner or admin/manager
	role, _ := c.Get("user_role").(string)
	if role == "contributor" {
		// Contributors must be the document owner
		if st, stErr := s.storeForOrg(ctx, orgID); stErr == nil {
			if filePath := resolveDocPathFromStore(st, docID); filePath != "" {
				if doc, loadErr := st.LoadDocument(filePath); loadErr == nil && doc != nil {
					if doc.Frontmatter.Owner != "" && doc.Frontmatter.Owner != actor {
						return echo.NewHTTPError(http.StatusForbidden, "only the document owner or a manager can confirm review")
					}
				}
			}
		}
	}

	var req struct {
		Comment string `json:"comment"`
	}
	_ = c.Bind(&req)
	if req.Comment == "" {
		req.Comment = "Reviewed — no changes required"
	}

	// Load document from git to get current version and path
	st, err := s.storeForOrg(ctx, orgID)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "opening repository")
	}

	filePath := resolveDocPathFromStore(st, docID)
	if filePath == "" {
		return apiError(http.StatusNotFound, CodeNotFound, Entity("document"))
	}

	doc, err := st.LoadDocument(filePath)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "loading document")
	}

	// A confirmation records an approval, a decision and a version snapshot of
	// HEAD, so only a document that is approved at HEAD can be confirmed. A
	// draft, in-review or retired document needs a full review instead.
	if doc.Frontmatter.Status != "approved" {
		return apiError(http.StatusConflict, CodeDocumentNotApproved)
	}

	version := doc.Frontmatter.Version
	if version == "" {
		version = "1.0"
	}

	// Prepare records before starting the transaction.
	approval := &db.Approval{
		DocumentID: docID,
		Version:    version,
		Round:      1,
		Decision:   "confirmed",
		ApprovedBy: actor,
		Comment:    req.Comment,
	}

	decRec := &db.DecisionRecord{
		DocumentID: docID,
		Decision:   "confirmed",
		DecidedBy:  actor,
		Version:    version,
		Comment:    req.Comment,
	}
	if u, _ := s.db.GetUserByEmail(ctx, actor); u != nil {
		decRec.DecidedByID = &u.ID
	}
	if raw, readErr := st.ReadFile(filePath); readErr == nil {
		h := sha256.Sum256(raw)
		decRec.ContentHash = hex.EncodeToString(h[:])
	}

	// Prepare version snapshot
	commitHash, _ := st.HeadHash()
	var ver *db.DocumentVersion
	if commitHash != "" {
		ver = &db.DocumentVersion{
			DocumentID: docID,
			Version:    version,
			CommitHash: commitHash,
			FilePath:   filePath,
			Message:    "Annual review: " + req.Comment,
			CreatedBy:  actor,
		}
		if raw, readErr := st.ReadFile(filePath); readErr == nil {
			h := sha256.Sum256(raw)
			ver.ContentHash = hex.EncodeToString(h[:])
		}
		if doc.Frontmatter.Owner != "" {
			ver.Owner = doc.Frontmatter.Owner
		}
		if doc.Frontmatter.ReviewCycle > 0 {
			rc := doc.Frontmatter.ReviewCycle
			ver.ReviewCycleMonths = &rc
		}
	}

	// All DB writes in a single transaction with RLS: approval, decision record, version snapshot.
	txErr := s.db.WithOrgTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		if err := db.AddApprovalTx(ctx, tx, orgID, approval); err != nil {
			return err
		}

		if err := db.CreateDecisionRecordTx(ctx, tx, orgID, decRec); err != nil {
			return fmt.Errorf("failed to create decision record: %w", err)
		}

		if ver != nil {
			if err := db.RecordVersionTx(ctx, tx, orgID, ver); err != nil {
				return fmt.Errorf("failed to record version: %w", err)
			}
		}

		return nil
	})
	if txErr != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, txErr.Error())
	}

	// Activity log
	s.logAndNotify(ctx, orgID, &db.Activity{
		DocumentID: docID,
		Actor:      actor,
		Action:     "document_review_confirmed",
		Detail:     fmt.Sprintf("%s confirmed review of %s v%s: %s", actor, docID, version, req.Comment),
	})

	return c.JSON(http.StatusOK, map[string]interface{}{
		"status":      "confirmed",
		"document_id": docID,
		"version":     version,
		"reviewed_by": actor,
		"comment":     req.Comment,
	})
}

// --- Open-review probe (read-only) ---

// handleGetOpenReview returns the document's active review (open,
// changes_requested, or approved but not yet published) without firing any side
// effects.  HTTP 200 with {review_id, status, version} if one exists, HTTP 404
// otherwise.
func (s *Server) handleGetOpenReview(c echo.Context) error {
	orgID := getOrgID(c)
	docID := c.Param("docId")
	ctx := c.Request().Context()

	review, err := s.db.GetActiveReviewForDocument(ctx, orgID, docID)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, fmt.Sprintf("checking open review: %v", err))
	}
	if review == nil {
		return echo.NewHTTPError(http.StatusNotFound, "no open review for this document")
	}
	return c.JSON(http.StatusOK, map[string]interface{}{
		"review_id": review.ID,
		"status":    review.Status,
		"version":   review.Version,
	})
}

// --- Review Send (compound operation) ---

func (s *Server) handleReviewSend(c echo.Context) error {
	orgID := getOrgID(c)

	// Only manager/admin can send documents for review
	role, _ := c.Get("user_role").(string)
	if role != "manager" && role != "admin" {
		return echo.NewHTTPError(http.StatusForbidden, "only managers and admins can send documents for review")
	}

	st, err := s.storeForOrg(c.Request().Context(), orgID)
	if err != nil {
		return storeForOrgError(err)
	}
	ctx := c.Request().Context()
	docID := c.Param("docId")
	actor := getUserEmail(c)
	if actor == "" {
		return apiError(http.StatusBadRequest, CodeRequired, Field("email"))
	}

	var req struct {
		Reviewers []string `json:"reviewers"`
		Message   string   `json:"message"`
	}
	if err := c.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}

	// a. Resolve document from store (title, version, type)
	title, version, docType, err := resolveDocument(st, docID)
	if err != nil {
		return echo.NewHTTPError(http.StatusNotFound, err.Error())
	}

	// c. Check if there's already an open review for this document
	existingReview, existErr := s.db.GetActiveReviewForDocument(ctx, orgID, docID)
	if existErr != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, fmt.Sprintf("checking existing reviews: %v", existErr))
	}
	if existingReview != nil {
		// Approved but not yet published. This must be handled before the
		// "add reviewers" fallthrough below: that path would attach a pending
		// assignment to a review whose status stays approved.
		if existingReview.Status == "approved" {
			// Same predicate as publish (performMerge -> MergeSuggestion); see
			// reviewEditState. If publish would refuse the file, the review
			// cannot be published as it stands, so start a new round instead
			// of leaving the document stuck.
			changed, reviewerEdits := reviewEditState(st, resolveDocPathFromStore(st, docID), existingReview)
			if changed {
				// Reviewer edits live on review/<id>, and publish commits
				// that branch over main. A new round would keep the branch
				// and silently overwrite the author's later change with it,
				// so refuse instead. (The changes_requested path below
				// applies the same check.)
				if reviewerEdits {
					return apiError(http.StatusConflict, CodeReviewHasReviewerEdits)
				}
				return s.resubmitReviewRound(c, st, orgID, existingReview, docID, title, version, actor, req.Message, req.Reviewers)
			}
			// Publish refuses a review whose approvals were given on other text
			// (an edit after approval): a new round has the reviewers approve the
			// text as it is now. The file did not change, so keeping the branch
			// overwrites nothing.
			if _, err := s.checkApprovedText(ctx, orgID, st, existingReview, false); errors.Is(err, errReviewChangedSinceApproval) {
				return s.resubmitReviewRound(c, st, orgID, existingReview, docID, title, version, actor, req.Message, req.Reviewers)
			}
			return apiError(http.StatusConflict, CodeReviewAwaitingPublication)
		}
		if existingReview.Status == "changes_requested" {
			// Resubmission after changes_requested: new review round on the same review.
			// A resubmit moves sent_head to the new HEAD, which would blind the
			// publish guard. If the reviewer edited the branch and main changed
			// too, publish would overwrite main with the branch, so refuse
			// before any side effect.
			if changed, reviewerEdits := reviewEditState(st, resolveDocPathFromStore(st, docID), existingReview); changed && reviewerEdits {
				return apiError(http.StatusConflict, CodeReviewHasReviewerEdits)
			}
			return s.resubmitReviewRound(c, st, orgID, existingReview, docID, title, version, actor, req.Message, req.Reviewers)
		}

		// Review is still open: the send can only add reviewers. With none named
		// it would add nobody yet log and notify "Added reviewers  to existing
		// review". (Resubmits above reuse existing assignments, so they may omit them.)
		if len(req.Reviewers) == 0 {
			return echo.NewHTTPError(http.StatusBadRequest, "at least one reviewer required")
		}

		// Review is still open — add all new reviewers atomically with RLS.
		txErr := s.db.WithOrgTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
			// Writes the status it just read: locks the row and fails if the
			// review was approved, closed or merged since it was read (as forward).
			if err := db.UpdateReviewStatusFromTx(ctx, tx, orgID, existingReview.ID, existingReview.Status, []string{existingReview.Status}); err != nil {
				return fmt.Errorf("checking review status: %w", err)
			}
			for _, reviewer := range req.Reviewers {
				if err := db.AddReviewAssignmentTx(ctx, tx, orgID, existingReview.ID, reviewer); err != nil {
					return fmt.Errorf("assigning reviewer %s: %w", reviewer, err)
				}
			}
			return nil
		})
		if txErr != nil {
			if errors.Is(txErr, db.ErrReviewStatusChanged) {
				now := "closed"
				if cur, getErr := s.db.GetReview(ctx, orgID, existingReview.ID); getErr == nil {
					now = cur.Status
				}
				return apiError(http.StatusConflict, CodeReviewAlreadyStatus, Status(now))
			}
			return echo.NewHTTPError(http.StatusInternalServerError, txErr.Error())
		}
		// Post-commit: notifications (fire-and-forget)
		for _, reviewer := range req.Reviewers {
			notifBody := fmt.Sprintf("%s wants to publish %s v%s and requested your review", actor, title, version)
			// Same frame as the fresh-review site below — verified byte-identical,
			// so they share one key rather than duplicating a translation. That
			// includes the with-note split: both sites pick the variant the same
			// way, or the shared key stops being shared.
			bodyKey := NotifyKeyReviewRequestedBody
			params := map[string]any{
				"actor":   actor,
				"title":   title,
				"version": version,
			}
			if req.Message != "" {
				notifBody += "\n\nNote: " + req.Message
				bodyKey = NotifyKeyReviewRequestedBodyWithNote
				params["note"] = req.Message
			}
			s.db.CreateNotificationContentByEmail(ctx, orgID, reviewer, db.NotificationContent{
				Title:    fmt.Sprintf("Review: %s v%s", title, version),
				TitleKey: NotifyKeyReviewRequested,
				Body:     notifBody,
				BodyKey:  bodyKey,
				Params:   params,
				Link:     fmt.Sprintf("/reviews/%d", existingReview.ID),
			})
			if s.mailer != nil && s.mailer.Enabled() {
				m := s.orgMail(ctx, orgID)
				_ = s.mailer.SendReviewRequestBranded(reviewer, s.userDisplayName(ctx, reviewer), s.userLabel(ctx, actor), docID, title, version, m.AppURL, existingReview.ID, req.Message, m.Branding)
			}
		}
		s.logAndNotify(ctx, orgID, &db.Activity{
			DocumentID: docID,
			ReviewID:   &existingReview.ID,
			Actor:      actor,
			Action:     "reviewers_added",
			Detail:     fmt.Sprintf("Added reviewers %s to existing review #%d", strings.Join(s.userLabels(ctx, req.Reviewers), ", "), existingReview.ID),
		})
		return c.JSON(http.StatusOK, map[string]interface{}{
			"review_id": existingReview.ID,
			"version":   existingReview.Version,
			"message":   "reviewers added to existing review",
		})
	}

	// Fresh review only: a resubmission above reuses assignments that already
	// exist on the review, so it does not need this guard. A brand-new review
	// with zero reviewers would otherwise never be approvable (#301).
	if len(req.Reviewers) == 0 {
		return echo.NewHTTPError(http.StatusBadRequest, "at least one reviewer required")
	}

	review, err := s.createReviewWithAssignments(ctx, st, orgID, actor, docID, title, version, docType, req.Message, req.Reviewers)
	if err != nil {
		return reviewCreateHTTPError(err)
	}

	return c.JSON(http.StatusCreated, map[string]interface{}{
		"review_id": review.ID,
		"version":   version,
	})
}

// reviewEditState reports, for an approved but unpublished review or one in
// changes_requested, whether the document file changed since the review was
// sent and whether the review branch holds reviewer edits. "Changed" is the
// predicate publish uses: the whole file at sent_head (commit_hash when empty)
// against the current file. "Reviewer edits" means review/<id> exists and its
// file differs from the file at that base ref. A missing document, base ref or
// branch, or any read error, counts as false, exactly as it does for publish.
func reviewEditState(st *store.Store, docPath string, r *db.Review) (changed, reviewerEdits bool) {
	baseRef := r.SentHead
	if baseRef == "" {
		baseRef = r.CommitHash
	}
	if docPath == "" || baseRef == "" {
		return false, false
	}
	if c, err := st.FileChangedSince(docPath, baseRef); err == nil {
		changed = c
	}
	branch := fmt.Sprintf("review/%d", r.ID)
	if e, err := st.FileDiffersBetween(docPath, branch, baseRef); err == nil {
		reviewerEdits = e
	}
	return changed, reviewerEdits
}

// resubmitReviewRound starts a new round of an existing review: the document
// goes back to in_review, earlier comments are marked outdated, the review is
// reset to open with sent_head at the new HEAD and round+1, every assignment
// goes back to pending (so a fresh approval is really required), and any new
// reviewers are added. Everyone assigned is notified. Used for a review in
// changes_requested and for an approved review whose file changed after it was
// sent.
func (s *Server) resubmitReviewRound(c echo.Context, st *store.Store, orgID int, review *db.Review, docID, title, version, actor, message string, reviewers []string) error {
	ctx := c.Request().Context()
	// Update document status back to in_review.
	// The snapshot is the commit that status change made, not whatever HEAD is
	// after it: a push in between would leave a later read off the branch.
	newSentHead, err := setDocumentStatusAndVersion(st, docID, "in_review", "", actor, actor)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, fmt.Sprintf("setting document status: %v", err))
	}
	if newSentHead == "" {
		return echo.NewHTTPError(http.StatusInternalServerError, "setting document status: no commit was made")
	}

	// Steps 1-3 must be atomic with RLS: update review, reset assignments, add new reviewers.
	txErr := s.db.WithOrgTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		// 1. Mark comments outdated, update review: new sent_head, status back to open, round++.
		if err := db.MarkCommentsOutdatedTx(ctx, tx, orgID, review.ID); err != nil {
			return fmt.Errorf("marking comments outdated: %w", err)
		}
		if err := db.ResubmitReviewTx(ctx, tx, orgID, review.ID, newSentHead); err != nil {
			return fmt.Errorf("updating review: %w", err)
		}
		// 2. Reset all existing assignment statuses back to pending.
		if err := db.ResetAssignmentsTx(ctx, tx, orgID, review.ID); err != nil {
			return fmt.Errorf("resetting assignments: %w", err)
		}
		// 3. Add any new reviewers that weren't already assigned.
		for _, reviewer := range reviewers {
			if err := db.AddReviewAssignmentTx(ctx, tx, orgID, review.ID, reviewer); err != nil {
				return fmt.Errorf("assigning reviewer %s: %w", reviewer, err)
			}
		}
		return nil
	})
	if txErr != nil {
		if errors.Is(txErr, db.ErrReviewStatusChanged) {
			return apiError(http.StatusConflict, CodeReviewAlreadyStatus, Status("closed"))
		}
		return echo.NewHTTPError(http.StatusInternalServerError, txErr.Error())
	}
	// Notify all assigned reviewers about the resubmission.
	allAssignments, _ := s.db.ListAssignmentsForReview(ctx, orgID, review.ID)
	var m orgMailCtx
	if s.mailer != nil && s.mailer.Enabled() {
		m = s.orgMail(ctx, orgID)
	}
	for _, a := range allAssignments {
		notifBody := fmt.Sprintf("%s resubmitted %s (%s v%s) for review", actor, docID, title, version)
		// Separate with-note frame — see handleForwardReview for why the
		// label cannot be an optional interpolation.
		bodyKey := NotifyKeyReviewResubmittedBody
		params := map[string]any{
			"actor":   actor,
			"doc_id":  docID,
			"title":   title,
			"version": version,
		}
		if message != "" {
			notifBody += "\n\nNote: " + message
			bodyKey = NotifyKeyReviewResubmittedBodyWithNote
			params["note"] = message
		}
		s.db.CreateNotificationContentByEmail(ctx, orgID, a.Reviewer, db.NotificationContent{
			Title:    fmt.Sprintf("Review resubmitted: %s", title),
			TitleKey: NotifyKeyReviewResubmitted,
			Body:     notifBody,
			BodyKey:  bodyKey,
			Params:   params,
			Link:     fmt.Sprintf("/reviews/%d", review.ID),
		})
		if s.mailer != nil && s.mailer.Enabled() {
			_ = s.mailer.SendReviewRequestBranded(a.Reviewer, s.userDisplayName(ctx, a.Reviewer), s.userLabel(ctx, actor), docID, title, version, m.AppURL, review.ID, message, m.Branding)
		}
	}
	s.logAndNotify(ctx, orgID, &db.Activity{
		DocumentID: docID,
		ReviewID:   &review.ID,
		Actor:      actor,
		Action:     "review_resubmitted",
		Detail:     fmt.Sprintf("Resubmitted %s v%s for review (review #%d)", docID, version, review.ID),
	})
	return c.JSON(http.StatusOK, map[string]interface{}{
		"review_id": review.ID,
		"version":   version,
		"round":     review.Round + 1,
		"message":   "review resubmitted with changes",
	})
}

// reviewCreateHTTPError maps an error from createReviewWithAssignments to its
// HTTP response: a coded error passes through, anything else is a 500.
func reviewCreateHTTPError(err error) error {
	var he *echo.HTTPError
	if errors.As(err, &he) {
		return he
	}
	return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
}

// createReviewWithAssignments runs the fresh-review path shared by
// POST /documents/:docId/reviews and POST /reviews: it flips the document to
// in_review, creates the review row and its assignments in one transaction, then
// fires the reviewer notifications and the activity log. Both entry points must
// go through it — a review created without assignments cannot be approved by
// anyone and can fail its approval policy at merge.
//
// The caller is responsible for resolving the document (title/version/docType)
// and for rejecting the request when an open review already exists.
func (s *Server) createReviewWithAssignments(
	ctx context.Context,
	st *store.Store,
	orgID int,
	actor, docID, title, version, docType, message string,
	reviewers []string,
) (*db.Review, error) {
	// Find the base commit for diff — last merged review's merge_commit, or empty for first review
	commitHash := ""
	lastApproved, _ := s.db.GetLastApprovedReview(ctx, orgID, docID)
	if lastApproved != nil {
		// Prefer merge_commit (post-merge state) over commit_hash (pre-review state)
		if lastApproved.MergeCommit != "" {
			commitHash = lastApproved.MergeCommit
		} else if lastApproved.CommitHash != "" {
			commitHash = lastApproved.CommitHash
		}
	}

	// Set document status to in_review (version unchanged — only user edits change version)
	// The snapshot of what was sent is the commit this status change made: not a
	// later read of HEAD, which a push in between could leave off the branch.
	sentHead, err := setDocumentStatusAndVersion(st, docID, "in_review", "", actor, actor)
	if err != nil {
		return nil, fmt.Errorf("setting document status: %w", err)
	}
	if sentHead == "" {
		return nil, fmt.Errorf("setting document status: no commit was made")
	}

	// d. Create review record + assignments in a single transaction with RLS
	review := &db.Review{
		DocumentID:   docID,
		DocumentType: docType,
		Title:        title,
		Version:      version,
		CommitHash:   commitHash,
		SentHead:     sentHead,
		RequestedBy:  actor,
		Message:      message,
		Status:       "open",
	}
	txErr := s.db.WithOrgTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		if err := db.CreateReviewTx(ctx, tx, orgID, review); err != nil {
			return fmt.Errorf("creating review: %w", err)
		}
		// f. Create review assignments for each reviewer
		for _, reviewer := range reviewers {
			if err := db.AddReviewAssignmentTx(ctx, tx, orgID, review.ID, reviewer); err != nil {
				return fmt.Errorf("assigning reviewer %s: %w", reviewer, err)
			}
		}
		return nil
	})
	if txErr != nil {
		// Lost a race for the document's active-review slot: the lookups in
		// the callers passed, then a concurrent send inserted first. The
		// in_review status commit above has already happened and is not
		// rolled back — one stray status commit is acceptable in this narrow
		// race (the document is in_review because the winner's review is).
		var pgErr *pgconn.PgError
		if errors.As(txErr, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "idx_reviews_active_doc" {
			return nil, apiError(http.StatusConflict, CodeReviewAlreadyActive)
		}
		return nil, txErr
	}

	// Post-commit: notifications and emails (fire-and-forget, outside transaction)
	for _, reviewer := range reviewers {
		notifBody := fmt.Sprintf("%s wants to publish %s v%s and requested your review", actor, title, version)
		// Same frame and same with-note split as the reviewers-added site above.
		bodyKey := NotifyKeyReviewRequestedBody
		params := map[string]any{
			"actor":   actor,
			"title":   title,
			"version": version,
		}
		if message != "" {
			notifBody += "\n\nNote: " + message
			bodyKey = NotifyKeyReviewRequestedBodyWithNote
			params["note"] = message
		}
		s.db.CreateNotificationContentByEmail(ctx, orgID, reviewer, db.NotificationContent{
			Title:    fmt.Sprintf("Review: %s v%s", title, version),
			TitleKey: NotifyKeyReviewRequested,
			Body:     notifBody,
			BodyKey:  bodyKey,
			Params:   params,
			Link:     fmt.Sprintf("/reviews/%d", review.ID),
		})

		// Send email notification to reviewer
		if s.mailer != nil && s.mailer.Enabled() {
			m := s.orgMail(ctx, orgID)
			_ = s.mailer.SendReviewRequestBranded(reviewer, s.userDisplayName(ctx, reviewer), s.userLabel(ctx, actor), docID, title, version, m.AppURL, review.ID, message, m.Branding)
		}
	}

	// h. Log activity
	detail := fmt.Sprintf("Created review for %s v%s", docID, version)
	if len(reviewers) > 0 {
		detail += fmt.Sprintf(", assigned to %s", strings.Join(s.userLabels(ctx, reviewers), ", "))
	}
	s.logAndNotify(ctx, orgID, &db.Activity{
		DocumentID: docID,
		ReviewID:   &review.ID,
		Actor:      actor,
		Action:     "review_requested",
		Detail:     detail,
	})

	return review, nil
}

// resolveDocument looks up a document by ID from the store and returns title, version, and type.
// Uses the cached document index for fast lookup.
func resolveDocument(st *store.Store, docID string) (title, version, docType string, err error) {
	absPath := st.FindDocumentByID(docID)
	if absPath == "" {
		return "", "", "", fmt.Errorf("document not found: %s", docID)
	}
	pf, loadErr := st.LoadDocument(absPath)
	if loadErr != nil || pf == nil {
		return "", "", "", fmt.Errorf("document not found: %s", docID)
	}
	title = pf.Frontmatter.Title
	version = pf.Frontmatter.Version

	// Determine type from the top-level folder name under documents/
	docsRoot := st.DocsRoot()
	relPath, _ := filepath.Rel(docsRoot, absPath)
	parts := strings.SplitN(relPath, string(filepath.Separator), 2)
	if len(parts) > 0 {
		// Use singular form of the folder name (strip trailing 's')
		docType = strings.TrimSuffix(parts[0], "s")
	}
	if docType == "" {
		docType = "document"
	}
	return
}

// bumpMinorVersion increments the minor version: "0.1" -> "0.2", "1.3" -> "1.4".
func bumpMinorVersion(v string) string {
	parts := strings.Split(v, ".")
	if len(parts) == 2 {
		minor := 0
		fmt.Sscanf(parts[1], "%d", &minor)
		return parts[0] + "." + fmt.Sprintf("%d", minor+1)
	}
	if len(parts) == 1 {
		major := 0
		fmt.Sscanf(parts[0], "%d", &major)
		return fmt.Sprintf("%d.1", major)
	}
	return v + ".1"
}

// setDocumentStatusAndVersion updates frontmatter status and version for a document
// atomically in a single commit, preventing TOCTOU races.
func setDocumentStatusAndVersion(st *store.Store, docID, status, version, authorName, authorEmail string) (commitHash string, err error) {
	// Find document path
	docPath := st.FindDocumentByID(docID)
	if docPath == "" {
		return "", fmt.Errorf("document not found: %s", docID)
	}

	fields := map[string]string{"status": status}
	if version != "" {
		fields["version"] = version
	}
	return st.UpdateDocumentMetadataMulti(docPath, fields, authorName, authorEmail)
}

// mergeTarget is where the review's document was when it was sent and where it
// is now, both as paths from the repository root.
type mergeTarget struct{ basePath, curPath string }

// checkReviewIncarnation refuses to merge a review into a document that is not
// the one the review was for. A review belongs to one incarnation of a document
// id; the message says "modified since" so the callers answer 409. Both checks
// must pass:
//
//   - the database: no version of the id was archived after the review was
//     created, that is, the document was not deleted and the id used again
//     since (archiving also closes the document's reviews, so this is the
//     backstop for the ones that were still live)
//   - the content, located BY ID, not by path: the id must exist at the commit
//     the review was sent from (SentHead, or for a legacy review its baseline
//     commit), and that file must be exactly the current file. Looking at the
//     current path alone would read "not found" for a document that was
//     deleted and created again at a new path in one commit, and take it for
//     unchanged. A document that a push only moved is the same bytes at another
//     path and still merges; one that was moved AND edited differs and is
//     refused, like any edit made after the review was sent.
//
// A review with no sent-from commit at all is refused.
func (s *Server) checkReviewIncarnation(ctx context.Context, orgID int, st *store.Store, review *db.Review) (*mergeTarget, error) {
	refuse := func(why string) error {
		return fmt.Errorf("document was modified since review was sent: %s", why)
	}
	curRel := resolveDocPathFromStore(st, review.DocumentID)
	if curRel == "" {
		return nil, refuse("the document no longer exists")
	}
	archived, err := s.db.ArchivedVersionsSince(ctx, orgID, review.DocumentID, review.CreatedAt.Time)
	if err != nil {
		return nil, fmt.Errorf("checking the document's history: %w", err)
	}
	if archived {
		return nil, refuse("the document was deleted and created again after the review was sent")
	}
	base := review.SentHead
	if base == "" {
		base = review.CommitHash
	}
	if base == "" {
		return nil, refuse("the review has no record of the commit it was sent from")
	}
	paths, err := st.DocumentPathsAtCommit(base)
	if err != nil {
		return nil, refuse("the repository at the review's base cannot be read")
	}
	basePath, ok := paths[strings.ToLower(review.DocumentID)]
	if !ok {
		return nil, refuse("the document did not exist when the review was sent")
	}
	baseRaw, err := st.ReadFileAtRef(base, basePath)
	if err != nil {
		return nil, refuse("the document as it was sent cannot be read")
	}
	curRaw, err := st.ReadFile(filepath.Join(st.Root(), curRel))
	if err != nil {
		return nil, refuse("the document cannot be read")
	}
	if !bytes.Equal(baseRaw, curRaw) {
		return nil, refuse("the document changed after the review was sent")
	}
	return &mergeTarget{basePath: basePath, curPath: filepath.ToSlash(curRel)}, nil
}
