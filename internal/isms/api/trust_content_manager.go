package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/labstack/echo/v4"
	"isms.sh/internal/isms/db"
	"isms.sh/internal/isms/store"
)

// Manager side of the card, FAQ and updates items (#523): create the document
// and its item together, remove the item, and the content summary of a manager
// row. The public side is in trust_content.go and api_trust_public.go.

const trustContentTitleMax = 200

// trustNow is the clock of the updates starter body; a test replaces it.
var trustNow = time.Now

var trustDocIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,99}$`)

// trustSlug is a lowercase-hyphen document id made from a title.
func trustSlug(title string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(title) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			dash = false
		} else if !dash && b.Len() > 0 {
			b.WriteByte('-')
			dash = true
		}
	}
	out := strings.TrimRight(b.String(), "-")
	if len(out) > 100 {
		out = strings.TrimRight(out[:100], "-")
	}
	return out
}

// trustStarterBody is the body of a new card, FAQ or updates document. today is
// a UTC date, YYYY-MM-DD.
func trustStarterBody(kind, title, today string) string {
	switch kind {
	case db.TrustKindCard:
		return "# " + title + "\n\n- First point\n- Second point\n"
	case db.TrustKindFAQ:
		return "# " + title + "\n\n## A question?\n\nThe answer.\n"
	}
	return "# " + title + "\n\n## " + today + " First update\n\nWhat changed.\n"
}

type trustContentCreateRequest struct {
	Kind        string `json:"kind"`
	Folder      string `json:"folder"`
	Title       string `json:"title"`
	DocumentID  string `json:"document_id"`
	AccessLevel string `json:"access_level"`
}

// POST /api/v1/trust-center/content creates a draft document with a starter body
// and its card, FAQ or updates item. Everything is validated before anything is
// written. Then the item is inserted in a transaction, the document is
// committed to git, and the transaction commits: a git failure rolls the item
// back, and only a failed final commit can leave an orphan draft (a retry then
// answers 409 "already exists").
func (s *Server) handleCreateTrustContent(c echo.Context) error {
	if err := requireRole(c, "admin", "manager"); err != nil {
		return err
	}
	orgID := getOrgID(c)
	ctx := c.Request().Context()
	var req trustContentCreateRequest
	if err := c.Bind(&req); err != nil {
		return apiError(http.StatusBadRequest, CodeInvalidRequest)
	}
	if !trustContentKind(req.Kind) {
		return apiError(http.StatusBadRequest, CodeInvalidRequest)
	}
	title := strings.TrimSpace(req.Title)
	if title == "" || utf8.RuneCountInString(title) > trustContentTitleMax || strings.ContainsAny(title, "\r\n") {
		return apiError(http.StatusBadRequest, CodeInvalidRequest)
	}
	folder := strings.Trim(strings.TrimSpace(req.Folder), "/")
	explicitID := strings.ToLower(strings.TrimSpace(req.DocumentID))
	if explicitID != "" && !trustDocIDPattern.MatchString(explicitID) {
		return apiError(http.StatusBadRequest, CodeInvalidRequest)
	}
	level := req.AccessLevel
	if level == "" {
		settings, err := s.db.GetTrustCenterSettings(ctx, orgID)
		if err != nil {
			return trustInternalError(c, "reading settings", err)
		}
		level = db.TrustAccessGated
		if settings.DefaultAccessLevel == db.TrustAccessPublic {
			level = db.TrustAccessPublic
		}
	}
	if level != db.TrustAccessPublic && level != db.TrustAccessGated {
		return apiError(http.StatusBadRequest, CodeInvalidRequest)
	}
	st, err := s.storeForOrg(ctx, orgID)
	if err != nil {
		return trustInternalError(c, "opening repository", err)
	}
	if !st.DocFolderExists(folder) {
		return apiError(http.StatusBadRequest, CodeInvalidRequest)
	}
	// An explicit id that is not free is a 409. Without one, the first free
	// candidate is used: the slug of the title (trust-<kind> when it has no
	// Latin letters or digits), then -2 to -20.
	var docID string
	if explicitID != "" {
		free, err := s.trustContentIDFree(ctx, orgID, st, folder, explicitID)
		if err != nil {
			return trustInternalError(c, "checking the document id", err)
		}
		if !free {
			return trustContentIDTaken(explicitID)
		}
		docID = explicitID
	} else {
		for _, cand := range trustIDCandidates(title, req.Kind) {
			free, err := s.trustContentIDFree(ctx, orgID, st, folder, cand)
			if err != nil {
				return trustInternalError(c, "checking the document id", err)
			}
			if free {
				docID = cand
				break
			}
		}
		if docID == "" {
			return trustContentIDTaken(trustIDCandidates(title, req.Kind)[0])
		}
	}
	// One trust role per document is the other direction of the guard on
	// publishing a document: a new document has no role, and an id with active
	// versions or an item is refused above, so a card never takes over a document.

	actor := getUserEmail(c)
	item := &db.TrustCenterItem{Kind: req.Kind, Reference: docID, AccessLevel: level}
	nd := s.prepareNewDocument(ctx, actor, newDocumentSpec{
		Folder: folder, Filename: docID + ".md", DocumentID: docID, Title: title,
		Content: trustStarterBody(req.Kind, title, trustNow().UTC().Format("2006-01-02")),
	})
	// Only the git write runs inside the transaction; the search index, activity
	// and notifications follow once it has committed.
	err = s.db.CreateTrustContentItem(ctx, orgID, item, actor, func(ctx context.Context) error {
		if free, err := trustContentPathFree(st, folder, docID); err != nil {
			return err
		} else if !free {
			return db.ErrTrustContentIDTaken
		}
		_, err := nd.commit(st)
		return err
	})
	switch {
	case errors.Is(err, db.ErrTrustContentExists):
		return apiError(http.StatusConflict, CodeTrustContentExists)
	case errors.Is(err, db.ErrTrustCardLimit):
		return apiError(http.StatusConflict, CodeTrustCardLimit, Count(db.TrustMaxCards))
	case errors.Is(err, db.ErrTrustContentIDTaken), errors.Is(err, db.ErrTrustItemAlreadyPublished):
		return trustContentIDTaken(docID)
	case err != nil:
		return trustInternalError(c, "creating content", err)
	}
	s.afterDocumentCreated(ctx, orgID, nd)
	created, err := s.db.GetTrustCenterItem(ctx, orgID, item.PublicID)
	if err != nil {
		return trustInternalError(c, "reading trust center item", err)
	}
	row, err := s.trustManagerRow(c, orgID, &st, created)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, row)
}

func trustContentIDTaken(id string) error {
	return echo.NewHTTPError(http.StatusConflict, fmt.Sprintf("document_id %q already exists", id))
}

// trustIDCandidates are the ids a new document may take when the manager gave
// none, in order: the slug of the title (trust-<kind> when the slug is empty),
// then the same with -2 to -20.
func trustIDCandidates(title, kind string) []string {
	base := trustSlug(title)
	if base == "" {
		base = "trust-" + kind
	}
	if len(base) > 90 {
		base = strings.TrimRight(base[:90], "-")
	}
	out := []string{base}
	for i := 2; i <= 20; i++ {
		out = append(out, fmt.Sprintf("%s-%d", base, i))
	}
	return out
}

// trustContentPathFree reports that documents/<folder>/<id>.md is not a file at
// HEAD, whatever document_id that file carries: committing over it would erase
// another document.
func trustContentPathFree(st *store.Store, folder, id string) (bool, error) {
	has, err := st.HasFileAtHead("documents/" + folder + "/" + id + ".md")
	return !has, err
}

// trustContentIDFree reports whether a new document may take id: no document
// with that id at HEAD, no file at the target path, no active recorded versions
// (visitors would be served that approved text under the new document; the
// archived versions of a deleted document are never served, so they do not
// count) and no trust item of any kind.
func (s *Server) trustContentIDFree(ctx context.Context, orgID int, st *store.Store, folder, id string) (bool, error) {
	if st.FindDocumentByID(id) != "" {
		return false, nil
	}
	if free, err := trustContentPathFree(st, folder, id); err != nil || !free {
		return false, err
	}
	used, err := s.db.TrustDocIDInUse(ctx, orgID, id)
	return !used, err
}

// DELETE /api/v1/trust-center/items/:id removes a card, FAQ or updates item. The
// document is never touched. Other kinds have their own routes.
func (s *Server) handleDeleteTrustContentItem(c echo.Context) error {
	if err := requireRole(c, "admin", "manager"); err != nil {
		return err
	}
	orgID := getOrgID(c)
	ctx := c.Request().Context()
	it, err := s.db.GetTrustCenterItem(ctx, orgID, c.Param("id"))
	if errors.Is(err, db.ErrTrustItemNotFound) {
		return errNotFound("item")
	}
	if err != nil {
		return trustInternalError(c, "reading trust center item", err)
	}
	if !trustContentKind(it.Kind) {
		return apiError(http.StatusBadRequest, CodeInvalidRequest)
	}
	if err := s.db.UnpublishTrustCenterItem(ctx, orgID, it.ID, getUserEmail(c)); err != nil {
		if errors.Is(err, db.ErrTrustItemNotFound) {
			return errNotFound("item")
		}
		return trustInternalError(c, "removing item", err)
	}
	return c.NoContent(http.StatusNoContent)
}

// POST /api/v1/trust-center/items/:id/republish shows a hidden card, FAQ or
// updates item again, at its current level. Restoring a retired or deleted
// document never republishes by itself: the manager does it here, once the
// document is live. A document that is still retired or deleted is a 409
// (trust_document_retired). An item that is not hidden is answered as it is.
func (s *Server) handleRepublishTrustContentItem(c echo.Context) error {
	if err := requireRole(c, "admin", "manager"); err != nil {
		return err
	}
	orgID := getOrgID(c)
	ctx := c.Request().Context()
	it, err := s.db.GetTrustCenterItem(ctx, orgID, c.Param("id"))
	if errors.Is(err, db.ErrTrustItemNotFound) {
		return errNotFound("item")
	}
	if err != nil {
		return trustInternalError(c, "reading trust center item", err)
	}
	if !trustContentKind(it.Kind) {
		return apiError(http.StatusBadRequest, CodeInvalidRequest)
	}
	// Optional body; an empty one means no confirmation.
	var req struct {
		ConfirmClassification bool `json:"confirm_classification"`
	}
	if c.Request().ContentLength != 0 {
		if err := c.Bind(&req); err != nil {
			return apiError(http.StatusBadRequest, CodeInvalidRequest)
		}
	}
	st, err := s.storeForOrg(ctx, orgID)
	if err != nil {
		return trustInternalError(c, "opening repository", err)
	}
	if it.HiddenAt != nil {
		head, err := s.trustDocumentHead(ctx, st, orgID, it.Reference)
		if err != nil {
			return trustInternalError(c, "reading document", err)
		}
		if trustHideReason(head) != "" {
			return apiError(http.StatusConflict, CodeTrustDocumentRetired)
		}
		// Showing a public item again makes it readable by anyone, so the same
		// confirmation as publishing applies: the document may have been
		// reclassified while it was hidden.
		if it.AccessLevel == db.TrustAccessPublic && !req.ConfirmClassification {
			res, err := s.trustServedContent(ctx, st, orgID, it.Reference, it.Kind, trustLinkPolicy{})
			if err != nil {
				return trustInternalError(c, "resolving served version", err)
			}
			classes := []string{head.Classification}
			if res.Served != nil {
				classes = append(classes, res.Served.Classification)
			}
			if cls := sensitiveTrustClassification(classes...); cls != "" {
				return apiError(http.StatusConflict, CodeTrustClassificationConfirm, Value(cls))
			}
		}
		if err := s.db.RepublishTrustCenterItem(ctx, orgID, it.ID, it.AccessLevel, getUserEmail(c)); err != nil {
			if errors.Is(err, db.ErrTrustItemNotFound) {
				return errNotFound("item")
			}
			return trustInternalError(c, "showing the item again", err)
		}
		if it, err = s.db.GetTrustCenterItem(ctx, orgID, it.PublicID); err != nil {
			return trustInternalError(c, "reading trust center item", err)
		}
	}
	row, err := s.trustManagerRow(c, orgID, &st, it)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, row)
}

// trustManagerContent is the content summary of a card, FAQ or updates row.
type trustManagerContent struct {
	DocumentID     string `json:"document_id"`
	Title          string `json:"title"`
	DocumentStatus string `json:"document_status"`
	// ServedVersion is the version the parsed content comes from, or null.
	ServedVersion *trustServedJSON `json:"served_version"`
	// NewestApprovedVersion is the label of the newest approved version, parsed
	// or not; null when none is approved.
	NewestApprovedVersion *string `json:"newest_approved_version"`
	// ParseError is set when the newest approved version could not be read as
	// the item's kind; visitors then keep the served version, if any.
	ParseError *trustManagerParseError `json:"parse_error"`
	Warnings   []trustWarning          `json:"warnings"`
	EntryCount int                     `json:"entry_count"`
	// Status: published | draft_in_progress | cannot_publish | hidden | error.
	Status string `json:"status"`
}

type trustManagerParseError struct {
	Version string `json:"version"`
	Reason  string `json:"reason"`
}

func (s *Server) trustManagerContentFor(c echo.Context, st *store.Store, orgID int, it *db.TrustCenterItem, row *trustManagerItem) *trustManagerContent {
	ctx := c.Request().Context()
	out := &trustManagerContent{DocumentID: it.Reference, Title: it.Reference, Warnings: []trustWarning{}}
	failed := false
	head, err := s.trustDocumentHead(ctx, st, orgID, it.Reference)
	if err != nil {
		log.Printf("trust center: org %d item %d document %s: %v", orgID, it.ID, it.Reference, err)
		failed = true
	} else {
		if reason := trustHideReason(head); reason != "" && it.HiddenAt == nil {
			s.hideTrustItem(ctx, orgID, it.ID, reason, getUserEmail(c))
			row.HiddenReason = reason
			it.HiddenAt = &db.Epoch{}
		}
		if !head.Deleted {
			out.Title, out.DocumentStatus = head.Title, head.Status
		}
	}
	res, err := s.trustServedContent(ctx, st, orgID, it.Reference, it.Kind, trustLinkPolicy{})
	if err != nil {
		log.Printf("trust center: org %d item %d document %s: %v", orgID, it.ID, it.Reference, err)
		failed = true
	}
	if res != nil {
		if res.Newest != nil {
			v := res.Newest.Version
			out.NewestApprovedVersion = &v
		}
		if res.Failed != nil {
			out.ParseError = &trustManagerParseError{Version: res.Failed.Version, Reason: res.Failed.Reason}
		}
		if res.Served != nil && res.Content != nil {
			sv := res.Served
			out.ServedVersion = &trustServedJSON{Version: sv.Version, ApprovedAt: sv.ApprovedAt.Unix(), ContentHash: sv.ContentHash}
			if res.Warnings != nil {
				out.Warnings = res.Warnings
			}
			out.EntryCount = len(res.Content.Items) + len(res.Content.Entries) + len(res.Content.Notices)
			if head == nil || head.Deleted {
				out.Title = sv.Title
			}
		}
	}
	switch {
	case it.HiddenAt != nil:
		out.Status = "hidden"
	case failed:
		out.Status = "error"
	case out.ServedVersion == nil:
		out.Status = "cannot_publish"
	case head.Status != "approved" || (out.NewestApprovedVersion != nil && head.Version != *out.NewestApprovedVersion) || out.ParseError != nil:
		out.Status = "draft_in_progress"
	default:
		out.Status = "published"
	}
	return out
}
