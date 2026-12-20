package db

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
)

// ApprovalPolicy defines an enforced review policy for documents matching a path pattern.
type ApprovalPolicy struct {
	ID             int      `json:"id"`
	OrganizationID int      `json:"organization_id"`
	Name           string   `json:"name"`
	PathPattern    string   `json:"path_pattern"`
	MinApprovals   int      `json:"min_approvals"`
	RequiredRoles  []string `json:"required_roles"`
	RequiredUsers  []string `json:"required_users"`
	RequireHuman   bool     `json:"require_human"`
	AutoMerge      bool     `json:"auto_merge"`
	Active         bool     `json:"active"`
	CreatedAt      Epoch    `json:"created_at"`
	UpdatedAt      Epoch    `json:"updated_at"`
}

func (d *DB) CreateApprovalPolicy(ctx context.Context, orgID int, p *ApprovalPolicy) error {
	p.OrganizationID = orgID
	return d.pool.QueryRow(ctx, `
		INSERT INTO approval_policies (organization_id, name, path_pattern, min_approvals, required_roles, required_users, require_human, auto_merge, active)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		RETURNING id, created_at, updated_at
	`, orgID, p.Name, p.PathPattern, p.MinApprovals, p.RequiredRoles, p.RequiredUsers, p.RequireHuman, p.AutoMerge, p.Active,
	).Scan(&p.ID, &p.CreatedAt, &p.UpdatedAt)
}

func (d *DB) ListApprovalPolicies(ctx context.Context, orgID int) ([]ApprovalPolicy, error) {
	rows, err := d.pool.Query(ctx, `
		SELECT id, organization_id, name, path_pattern, min_approvals, required_roles, required_users, require_human, auto_merge, active, created_at, updated_at
		FROM approval_policies WHERE organization_id = $1
		ORDER BY name ASC
	`, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var policies []ApprovalPolicy
	for rows.Next() {
		var p ApprovalPolicy
		if err := rows.Scan(&p.ID, &p.OrganizationID, &p.Name, &p.PathPattern, &p.MinApprovals, &p.RequiredRoles, &p.RequiredUsers, &p.RequireHuman, &p.AutoMerge, &p.Active, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return nil, err
		}
		policies = append(policies, p)
	}
	return policies, nil
}

func (d *DB) GetApprovalPolicy(ctx context.Context, orgID int, id int) (*ApprovalPolicy, error) {
	var p ApprovalPolicy
	err := d.pool.QueryRow(ctx, `
		SELECT id, organization_id, name, path_pattern, min_approvals, required_roles, required_users, require_human, auto_merge, active, created_at, updated_at
		FROM approval_policies WHERE id = $1 AND organization_id = $2
	`, id, orgID).Scan(&p.ID, &p.OrganizationID, &p.Name, &p.PathPattern, &p.MinApprovals, &p.RequiredRoles, &p.RequiredUsers, &p.RequireHuman, &p.AutoMerge, &p.Active, &p.CreatedAt, &p.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func (d *DB) UpdateApprovalPolicy(ctx context.Context, orgID int, p *ApprovalPolicy) error {
	_, err := d.pool.Exec(ctx, `
		UPDATE approval_policies
		SET name = $3, path_pattern = $4, min_approvals = $5, required_roles = $6, required_users = $7,
			require_human = $8, auto_merge = $9, active = $10, updated_at = now()
		WHERE id = $1 AND organization_id = $2
	`, p.ID, orgID, p.Name, p.PathPattern, p.MinApprovals, p.RequiredRoles, p.RequiredUsers, p.RequireHuman, p.AutoMerge, p.Active)
	return err
}

func (d *DB) DeleteApprovalPolicy(ctx context.Context, orgID int, id int) error {
	_, err := d.pool.Exec(ctx, `DELETE FROM approval_policies WHERE id = $1 AND organization_id = $2`, id, orgID)
	return err
}

// GetPoliciesForDocument returns all active policies whose path_pattern matches the given document path,
// most specific first (see policyMatches for the pattern forms).
func (d *DB) GetPoliciesForDocument(ctx context.Context, orgID int, documentPath string) ([]ApprovalPolicy, error) {
	rows, err := d.pool.Query(ctx, `
		SELECT id, organization_id, name, path_pattern, min_approvals, required_roles, required_users, require_human, auto_merge, active, created_at, updated_at
		FROM approval_policies
		WHERE organization_id = $1 AND active = true
	`, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var matching []ApprovalPolicy
	for rows.Next() {
		var p ApprovalPolicy
		if err := rows.Scan(&p.ID, &p.OrganizationID, &p.Name, &p.PathPattern, &p.MinApprovals, &p.RequiredRoles, &p.RequiredUsers, &p.RequireHuman, &p.AutoMerge, &p.Active, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return nil, err
		}
		if policyMatches(p.PathPattern, documentPath) {
			matching = append(matching, p)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.SliceStable(matching, func(i, j int) bool { return moreSpecific(matching[i], matching[j]) })
	return matching, nil
}

// policyMatches checks whether a path_pattern matches a document path. Both sides are
// normalized (see policyKey), so "iso27001/clauses", "/iso27001/clauses/" and
// "documents/iso27001/clauses" all match documents/iso27001/clauses/4-1.md. "*" matches
// everything; otherwise the pattern is a whole-segment prefix of the path, case-insensitive.
func policyMatches(pattern, documentPath string) bool {
	pattern = normalizePolicyPattern(pattern)
	if pattern == "*" {
		return true
	}
	documentPath = policyKey(documentPath)
	return documentPath == pattern || strings.HasPrefix(documentPath, pattern+"/")
}

// policySegments lowercases a path and returns its clean segments: separators unified,
// repeated and trailing slashes and "." segments dropped.
func policySegments(p string) []string {
	var out []string
	for _, seg := range strings.Split(strings.ToLower(strings.ReplaceAll(strings.TrimSpace(p), `\`, "/")), "/") {
		if seg != "" && seg != "." {
			out = append(out, seg)
		}
	}
	return out
}

// policyKey is a document path in comparable form: policySegments with one leading
// "documents" segment dropped (the server passes repo-relative paths, patterns are
// written under documents/).
func policyKey(p string) string {
	segs := policySegments(p)
	if len(segs) > 0 && segs[0] == "documents" {
		segs = segs[1:]
	}
	return strings.Join(segs, "/")
}

// normalizePolicyPattern is policyKey for a pattern, plus the wildcard: a trailing "*"
// segment is dropped and a pattern left with nothing ("*", "documents", "documents/*")
// becomes "*". A pattern with no segments at all stays empty.
func normalizePolicyPattern(pattern string) string {
	segs := policySegments(pattern)
	if len(segs) > 0 && segs[0] == "documents" {
		segs = segs[1:]
	}
	wildcard := len(segs) < len(policySegments(pattern))
	if len(segs) > 0 && segs[len(segs)-1] == "*" {
		segs, wildcard = segs[:len(segs)-1], true
	}
	if len(segs) == 0 && wildcard {
		return "*"
	}
	return strings.Join(segs, "/")
}

// Why ValidatePolicyPattern refused a pattern.
var (
	ErrPolicyPatternEmpty   = errors.New("path_pattern is empty")
	ErrPolicyPatternInvalid = errors.New("path_pattern must not contain a .. segment and may only use * as the whole pattern or a trailing /*")
	// ErrPolicyPatternDocumentsFolder: the pattern names a folder called "documents"
	// directly under documents/, which cannot be told apart from the prefix.
	ErrPolicyPatternDocumentsFolder = errors.New("path_pattern may not name a folder called documents directly under documents/")
)

// PolicyMatchesPath reports whether a policy's path_pattern matches a document's
// repo-relative path, as GetPoliciesForDocument decides it.
func PolicyMatchesPath(pattern, documentPath string) bool {
	return policyMatches(pattern, documentPath)
}

// ValidatePolicyPattern returns the normalized pattern to store, or an error when it is
// empty (ErrPolicyPatternEmpty), has a ".." segment, or has a "*" other than as the whole
// pattern or a trailing "/*" (ErrPolicyPatternInvalid), or names a folder called
// "documents" directly under documents/ (ErrPolicyPatternDocumentsFolder).
func ValidatePolicyPattern(pattern string) (string, error) {
	for _, seg := range strings.Split(strings.ReplaceAll(pattern, `\`, "/"), "/") {
		if strings.TrimSpace(seg) == ".." {
			return "", ErrPolicyPatternInvalid
		}
	}
	norm := normalizePolicyPattern(pattern)
	if norm == "" {
		return "", ErrPolicyPatternEmpty
	}
	if norm != "*" && strings.Contains(norm, "*") {
		return "", ErrPolicyPatternInvalid
	}
	// A folder named "documents" directly under documents/ cannot be told apart from
	// the prefix once stored (normalizing again would strip it), so it is refused.
	if norm == "documents" || strings.HasPrefix(norm, "documents/") {
		return "", ErrPolicyPatternDocumentsFolder
	}
	return norm, nil
}

// NormalizePolicyUsers trims and lowercases required user emails and drops empty entries.
func NormalizePolicyUsers(users []string) []string {
	out := make([]string, 0, len(users))
	for _, u := range users {
		if u = strings.ToLower(strings.TrimSpace(u)); u != "" {
			out = append(out, u)
		}
	}
	return out
}

// policyRoles are the organization roles a policy may require, as
// organization_members.role stores them.
var policyRoles = map[string]bool{"admin": true, "manager": true, "contributor": true, "reader": true}

// UnknownPolicyRoleError is NormalizePolicyRoles refusing a role no member can have.
type UnknownPolicyRoleError struct{ Role string }

func (e *UnknownPolicyRoleError) Error() string {
	return fmt.Sprintf("required role %q is not admin, manager, contributor or reader", e.Role)
}

// NormalizePolicyRoles trims and lowercases required roles, drops empty and repeated
// entries, and refuses a role that is not an organization role
// (*UnknownPolicyRoleError): no approver could ever satisfy it, so the policy would
// block every publish it applies to.
func NormalizePolicyRoles(roles []string) ([]string, error) {
	out := make([]string, 0, len(roles))
	seen := map[string]bool{}
	for _, r := range roles {
		r = strings.ToLower(strings.TrimSpace(r))
		if r == "" || seen[r] {
			continue
		}
		if !policyRoles[r] {
			return nil, &UnknownPolicyRoleError{Role: r}
		}
		seen[r] = true
		out = append(out, r)
	}
	return out, nil
}

// policySpecificity is the number of path segments in the normalized pattern; "*" is 0.
func policySpecificity(pattern string) int {
	pattern = normalizePolicyPattern(pattern)
	if pattern == "" || pattern == "*" {
		return 0
	}
	return strings.Count(pattern, "/") + 1
}

// moreSpecific orders policies: more path segments first, then the lowest id.
func moreSpecific(a, b ApprovalPolicy) bool {
	if sa, sb := policySpecificity(a.PathPattern), policySpecificity(b.PathPattern); sa != sb {
		return sa > sb
	}
	return a.ID < b.ID
}

// PolicyStatus describes whether a review meets its policy requirements.
type PolicyStatus struct {
	PolicyID      int    `json:"policy_id"`
	PolicyName    string `json:"policy_name"`
	PathPattern   string `json:"path_pattern"`
	Met           bool   `json:"met"`
	RequireHuman  bool   `json:"require_human"`
	AutoMerge     bool   `json:"auto_merge"`
	HumanApproved bool   `json:"human_approved"`
	Approvals     int    `json:"approvals"`
	MinApprovals  int    `json:"min_approvals"`
	CanAutoMerge  bool   `json:"can_auto_merge"`
	// MissingUsers and MissingRoles are the required users (lowercase) and roles
	// no approver satisfies.
	MissingUsers []string `json:"missing_users,omitempty"`
	MissingRoles []string `json:"missing_roles,omitempty"`
}

// CheckReviewPolicy checks if a review meets the approval policy for its document.
// Uses both assignments AND approval records — admin/manager can approve without assignment.
func (d *DB) CheckReviewPolicy(ctx context.Context, orgID int, documentPath string, assignments []ReviewAssignment, approvals ...Approval) (*PolicyStatus, error) {
	policies, err := d.GetPoliciesForDocument(ctx, orgID, documentPath)
	if err != nil || len(policies) == 0 {
		return nil, err
	}

	policy := *mostSpecificPolicy(policies)

	approvedBy := approverSet(assignments, approvals)

	isHuman := map[string]bool{}
	roles := map[string]string{}
	for email := range approvedBy {
		// An approver with no users row is an unknown identity: not counted as human.
		var isAgent bool
		switch err := d.pool.QueryRow(ctx, `SELECT COALESCE(is_agent, false) FROM users WHERE lower(email) = lower($1)`, email).Scan(&isAgent); {
		case errors.Is(err, pgx.ErrNoRows):
			isHuman[email] = false
		case err != nil:
			return nil, fmt.Errorf("approver lookup: %w", err)
		default:
			isHuman[email] = !isAgent
		}
		role, err := d.GetUserRoleByEmail(ctx, orgID, email)
		switch {
		case err == nil:
			roles[email] = role
		case !errors.Is(err, pgx.ErrNoRows):
			return nil, err
		}
	}

	return evaluatePolicy(policyInput{policy: policy, approvedBy: approvedBy, humanFlags: isHuman, userRoles: roles}), nil
}

// approverSet returns the unique approvers: assigned reviewers who approved and
// approval records (an admin/manager can approve without an assignment). Emails
// are not stored in a fixed case, so one person is one key.
func approverSet(assignments []ReviewAssignment, approvals []Approval) map[string]bool {
	approvedBy := map[string]bool{}
	for _, a := range assignments {
		if a.Status == "approved" {
			approvedBy[strings.ToLower(a.Reviewer)] = true
		}
	}
	for _, a := range approvals {
		if a.Decision == "approved" {
			approvedBy[strings.ToLower(a.ApprovedBy)] = true
		}
	}
	return approvedBy
}

// policyInput is what evaluatePolicy decides on, after the database lookups.
type policyInput struct {
	policy     ApprovalPolicy
	approvedBy map[string]bool   // unique approvers
	humanFlags map[string]bool   // email -> is human (true) or agent (false)
	userRoles  map[string]string // email -> org role
}

// evaluatePolicy decides whether the approvers meet the policy.
func evaluatePolicy(in policyInput) *PolicyStatus {
	policy := in.policy
	approvalCount := len(in.approvedBy)
	humanApproved := false
	rolesSatisfied := map[string]bool{}
	usersSatisfied := map[string]bool{}

	for email := range in.approvedBy {
		if in.humanFlags[email] {
			humanApproved = true
		}
		if role, ok := in.userRoles[email]; ok {
			rolesSatisfied[role] = true
		}
		usersSatisfied[email] = true
	}

	met := true
	if approvalCount < policy.MinApprovals {
		met = false
	}
	var missingRoles, missingUsers []string
	for _, role := range policy.RequiredRoles {
		// A policy saved before roles were normalized may hold "Manager".
		role = strings.ToLower(strings.TrimSpace(role))
		if !rolesSatisfied[role] {
			met = false
			missingRoles = append(missingRoles, role)
		}
	}
	for _, email := range policy.RequiredUsers {
		email = strings.ToLower(strings.TrimSpace(email))
		if !usersSatisfied[email] {
			met = false
			missingUsers = append(missingUsers, email)
		}
	}
	if policy.RequireHuman && !humanApproved {
		met = false
	}

	canAutoMerge := met && policy.AutoMerge

	return &PolicyStatus{
		PolicyID:      policy.ID,
		PolicyName:    policy.Name,
		PathPattern:   policy.PathPattern,
		Met:           met,
		RequireHuman:  policy.RequireHuman,
		AutoMerge:     policy.AutoMerge,
		HumanApproved: humanApproved,
		Approvals:     approvalCount,
		MinApprovals:  policy.MinApprovals,
		CanAutoMerge:  canAutoMerge,
		MissingUsers:  missingUsers,
		MissingRoles:  missingRoles,
	}
}

// GetUserRoleByEmail returns the org role for a user identified by email.
// Returns empty string and error if the user is not a member.
func (d *DB) GetUserRoleByEmail(ctx context.Context, orgID int, email string) (string, error) {
	var role string
	err := d.pool.QueryRow(ctx, `
		SELECT om.role FROM organization_members om
		JOIN users u ON u.id = om.user_id
		WHERE om.organization_id = $1 AND lower(u.email) = lower($2)
	`, orgID, email).Scan(&role)
	if err != nil {
		return "", fmt.Errorf("user role lookup: %w", err)
	}
	return role, nil
}

// mostSpecificPolicy picks the policy that applies from those that match the document,
// or nil when there are none.
func mostSpecificPolicy(policies []ApprovalPolicy) *ApprovalPolicy {
	var best *ApprovalPolicy
	for i := range policies {
		if best == nil || moreSpecific(policies[i], *best) {
			best = &policies[i]
		}
	}
	return best
}
