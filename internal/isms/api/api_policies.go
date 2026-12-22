package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/labstack/echo/v4"
	"isms.sh/internal/isms/db"
)

// --- Approval Policy CRUD (admin routes) ---

func (s *Server) handleAdminListPolicies(c echo.Context) error {
	orgID := getOrgID(c)
	ctx := c.Request().Context()

	policies, err := s.db.ListApprovalPolicies(ctx, orgID)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}

	// One walk of the org's documents serves every policy. When the repository
	// cannot be read the list still answers, without the counts.
	var docPaths []string
	if st, stErr := s.storeForOrg(ctx, orgID); stErr == nil {
		docPaths = make([]string, 0)
		for _, abs := range st.DocumentPaths() {
			if rel, relErr := filepath.Rel(st.Root(), abs); relErr == nil {
				docPaths = append(docPaths, rel)
			}
		}
	}

	// matched_documents counts the documents the pattern matches, not the ones the
	// policy applies to: a more specific policy may win for some of them.
	type policyRow struct {
		db.ApprovalPolicy
		MatchedDocuments *int `json:"matched_documents,omitempty"`
	}
	rows := make([]policyRow, 0, len(policies))
	for _, p := range policies {
		row := policyRow{ApprovalPolicy: p}
		if docPaths != nil {
			n := 0
			for _, path := range docPaths {
				if db.PolicyMatchesPath(p.PathPattern, path) {
					n++
				}
			}
			row.MatchedDocuments = &n
		}
		rows = append(rows, row)
	}
	return c.JSON(http.StatusOK, map[string]interface{}{"data": rows})
}

// policyPatternError maps a ValidatePolicyPattern failure to the coded error.
func policyPatternError(err error) *echo.HTTPError {
	if errors.Is(err, db.ErrPolicyPatternEmpty) {
		return errRequired("path_pattern")
	}
	if errors.Is(err, db.ErrPolicyPatternDocumentsFolder) {
		return apiError(http.StatusBadRequest, CodePolicyPatternDocumentsFolder)
	}
	return apiError(http.StatusBadRequest, CodePolicyPatternInvalid)
}

// normalizePolicyLists normalizes a policy's required users and roles in place, or
// returns the coded error for a role no member can have.
func normalizePolicyLists(p *db.ApprovalPolicy) *echo.HTTPError {
	roles, err := db.NormalizePolicyRoles(p.RequiredRoles)
	if err != nil {
		var unknown *db.UnknownPolicyRoleError
		if errors.As(err, &unknown) {
			return apiError(http.StatusBadRequest, CodePolicyRoleInvalid, Value(unknown.Role))
		}
		return apiError(http.StatusBadRequest, CodeInvalidRequest)
	}
	p.RequiredRoles = roles
	p.RequiredUsers = db.NormalizePolicyUsers(p.RequiredUsers)
	return nil
}

func (s *Server) handleAdminCreatePolicy(c echo.Context) error {
	orgID := getOrgID(c)
	ctx := c.Request().Context()

	var p db.ApprovalPolicy
	if err := c.Bind(&p); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	// Server-side overwrites: never trust the body for identity / org scope.
	p.ID = 0
	p.OrganizationID = orgID
	if p.Name == "" {
		return errRequired("name")
	}
	if p.PathPattern == "" {
		return errRequired("path_pattern")
	}
	pattern, err := db.ValidatePolicyPattern(p.PathPattern)
	if err != nil {
		return policyPatternError(err)
	}
	p.PathPattern = pattern
	if herr := normalizePolicyLists(&p); herr != nil {
		return herr
	}
	p.Active = true // new policies are always active
	if p.MinApprovals < 1 {
		p.MinApprovals = 1
	}

	if err := s.db.CreateApprovalPolicy(ctx, orgID, &p); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}

	actor := getUserEmail(c)
	s.logAndNotify(ctx, orgID, &db.Activity{
		Actor:  actor,
		Action: "policy_created",
		Detail: fmt.Sprintf("Approval policy %q created (pattern: %s, min: %d)", p.Name, p.PathPattern, p.MinApprovals),
	})

	return c.JSON(http.StatusCreated, p)
}

func (s *Server) handleAdminUpdatePolicy(c echo.Context) error {
	orgID := getOrgID(c)
	ctx := c.Request().Context()

	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		return errInvalidEntityID("policy")
	}

	existing, err := s.db.GetApprovalPolicy(ctx, orgID, id)
	if err != nil {
		return errNotFound("policy")
	}

	// Start from existing policy to preserve bool fields not sent in request
	p := *existing
	if err := c.Bind(&p); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	// Server-side overwrites: never trust the body for identity / org scope.
	// A client cannot move a policy to another org via JSON.
	p.ID = existing.ID
	p.OrganizationID = orgID
	if p.Name == "" {
		return errRequired("name")
	}
	if p.PathPattern == "" {
		return errRequired("path_pattern")
	}
	pattern, err := db.ValidatePolicyPattern(p.PathPattern)
	if err != nil {
		return policyPatternError(err)
	}
	p.PathPattern = pattern
	if herr := normalizePolicyLists(&p); herr != nil {
		return herr
	}
	if p.MinApprovals < 1 {
		p.MinApprovals = 1
	}

	if err := s.db.UpdateApprovalPolicy(ctx, orgID, &p); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}

	actor := getUserEmail(c)
	s.logAndNotify(ctx, orgID, &db.Activity{
		Actor:  actor,
		Action: "policy_updated",
		Detail: fmt.Sprintf("Approval policy %q updated", p.Name),
	})

	return c.JSON(http.StatusOK, p)
}

func (s *Server) handleAdminDeletePolicy(c echo.Context) error {
	orgID := getOrgID(c)
	ctx := c.Request().Context()

	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		return errInvalidEntityID("policy")
	}

	existing, err := s.db.GetApprovalPolicy(ctx, orgID, id)
	if err != nil {
		return errNotFound("policy")
	}

	if err := s.db.DeleteApprovalPolicy(ctx, orgID, id); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}

	actor := getUserEmail(c)
	s.logAndNotify(ctx, orgID, &db.Activity{
		Actor:  actor,
		Action: "policy_deleted",
		Detail: fmt.Sprintf("Approval policy %q deleted", existing.Name),
	})

	return c.JSON(http.StatusOK, map[string]string{"status": "deleted"})
}

// --- Policy status for a review ---

// PolicyViolation describes a single policy that is not satisfied.
type PolicyViolation struct {
	PolicyID     int      `json:"policy_id"`
	PolicyName   string   `json:"policy_name"`
	PathPattern  string   `json:"path_pattern"`
	Satisfied    bool     `json:"satisfied"`
	RequireHuman bool     `json:"require_human"`
	AutoMerge    bool     `json:"auto_merge"`
	Details      []string `json:"details,omitempty"`
	// What the review page shows for each policy.
	MinApprovals     int      `json:"min_approvals"`
	CurrentApprovals int      `json:"current_approvals"`
	MissingUsers     []string `json:"missing_users,omitempty"`
	MissingRoles     []string `json:"missing_roles,omitempty"`
}

// errReviewDocumentNotFound is reviewPolicy's error for a review whose document
// id the repository cannot resolve. It is the document's state, not a server
// failure: merge, accept-and-merge and policy-status answer 409 with this text,
// the same answer the incarnation check gives a merge of a document that is gone.
var errReviewDocumentNotFound = errors.New("document was modified since review was sent: the document no longer exists")

// reviewPolicy runs the approval policy check for a review: it opens the
// repository, resolves the document path and checks the assignments and approval
// records. A document id the repository cannot resolve is errReviewDocumentNotFound,
// never a check against the bare id (which only a "*" policy would match). Every
// caller treats an error as "cannot tell" and refuses; a nil status means no
// policy applies.
func (s *Server) reviewPolicy(ctx context.Context, orgID int, review *db.Review, assignments []db.ReviewAssignment, approvals []db.Approval) (*db.PolicyStatus, string, error) {
	st, err := s.storeForOrg(ctx, orgID)
	if err != nil {
		return nil, "", fmt.Errorf("opening repository: %w", err)
	}
	docPath := resolveDocPathFromStore(st, review.DocumentID)
	if docPath == "" {
		return nil, "", errReviewDocumentNotFound
	}
	assignments, approvals = currentRoundEvidence(review, assignments, approvals)
	check := s.db.CheckReviewPolicy
	if s.checkPolicy != nil {
		check = s.checkPolicy
	}
	status, err := check(ctx, orgID, docPath, assignments, approvals...)
	if err != nil {
		return nil, docPath, fmt.Errorf("checking approval policy: %w", err)
	}
	return status, docPath, nil
}

// currentRoundEvidence keeps what may count toward a policy: approval records of the
// review's current round only (a resubmitted review needs fresh approvals), and never
// anything from the review's author, who cannot approve their own review.
func currentRoundEvidence(review *db.Review, assignments []db.ReviewAssignment, approvals []db.Approval) ([]db.ReviewAssignment, []db.Approval) {
	var as []db.ReviewAssignment
	for _, a := range assignments {
		if !strings.EqualFold(a.Reviewer, review.RequestedBy) {
			as = append(as, a)
		}
	}
	var ap []db.Approval
	for _, a := range approvals {
		if a.Round == review.Round && !strings.EqualFold(a.ApprovedBy, review.RequestedBy) {
			ap = append(ap, a)
		}
	}
	return as, ap
}

// policyCheckError is the answer for a policy check that could not run: 409 when
// the review's document cannot be found, 500 for anything else.
func policyCheckError(err error) error {
	if errors.Is(err, errReviewDocumentNotFound) {
		return echo.NewHTTPError(http.StatusConflict, err.Error())
	}
	return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
}

// policyDetails says what an unmet policy still needs.
func policyDetails(p *db.PolicyStatus) []string {
	var details []string
	if p.Approvals < p.MinApprovals {
		details = append(details, fmt.Sprintf("need %d approval(s), have %d", p.MinApprovals, p.Approvals))
	}
	if p.RequireHuman && !p.HumanApproved {
		details = append(details, "at least one human approval is required")
	}
	for _, u := range p.MissingUsers {
		details = append(details, "approval required from "+u)
	}
	for _, r := range p.MissingRoles {
		details = append(details, "approval required from role "+r)
	}
	return details
}

// policyUnmetResponse is the 403 body for a merge the policy refuses.
func policyUnmetResponse(c echo.Context, p *db.PolicyStatus) error {
	return c.JSON(http.StatusForbidden, map[string]interface{}{
		"error":   "approval policy requirements not met",
		"details": policyDetails(p),
	})
}

// handleReviewPolicyStatus returns the policy compliance status for a review.
func (s *Server) handleReviewPolicyStatus(c echo.Context) error {
	orgID := getOrgID(c)
	ctx := c.Request().Context()

	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		return errInvalidEntityID("review")
	}

	review, err := s.db.GetReview(ctx, orgID, id)
	if err != nil {
		return errNotFound("review")
	}

	assignments, _ := s.db.ListAssignmentsForReview(ctx, orgID, id)
	approvals, _ := s.db.ApprovalsForReview(ctx, orgID, id)
	// Canonical policy check — same source of truth as merge and auto-merge
	policyResult, docPath, err := s.reviewPolicy(ctx, orgID, review, assignments, approvals)
	if err != nil {
		return policyCheckError(err)
	}

	// No policies = no requirements = satisfied
	allSatisfied := policyResult == nil || policyResult.Met
	canAutoMerge := policyResult != nil && policyResult.CanAutoMerge

	// Build policy detail from canonical result
	var results []PolicyViolation
	if policyResult != nil {
		v := PolicyViolation{
			PolicyID:     policyResult.PolicyID,
			PolicyName:   policyResult.PolicyName,
			PathPattern:  policyResult.PathPattern,
			Satisfied:    policyResult.Met,
			RequireHuman: policyResult.RequireHuman,
			AutoMerge:    policyResult.AutoMerge,

			MinApprovals:     policyResult.MinApprovals,
			CurrentApprovals: policyResult.Approvals,
			MissingUsers:     policyResult.MissingUsers,
			MissingRoles:     policyResult.MissingRoles,
		}
		v.Details = policyDetails(policyResult)
		results = append(results, v)
	}

	return c.JSON(http.StatusOK, map[string]interface{}{
		"review_id":      id,
		"document_id":    review.DocumentID,
		"document_path":  docPath,
		"policies":       results,
		"all_satisfied":  allSatisfied,
		"can_auto_merge": canAutoMerge,
	})
}
