package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/go-git/go-git/v5/plumbing/object"

	"isms.sh/internal/isms/db"
	"isms.sh/internal/isms/store"
)

// errReviewChangedSinceApproval: an approval that counts toward publishing a
// review was given on other text than the text publishing would put in place,
// so the review is not published. The author sends it for review again.
var errReviewChangedSinceApproval = errors.New("the review text changed after it was approved")

// errMovedWithReviewerEdits: the review's document is at another path than when
// it was sent (a push moved it) and the review branch holds reviewer edits at
// the old path. Merging the branch would not land on the document, so the
// review is not published. The message says "modified since": callers answer 409.
var errMovedWithReviewerEdits = errors.New("document was modified since review was sent: the document moved and the review has reviewer edits")

// reviewText returns the bytes publishing the review would put in place: the
// document file on review/<id> when that branch exists, otherwise the working
// file. The approve handler hashes the same bytes into its decision record, so
// an approval names the exact text it was given on.
func reviewText(st *store.Store, docPath string, reviewID int) ([]byte, error) {
	branch := fmt.Sprintf("review/%d", reviewID)
	if _, err := st.RefHash(branch); err == nil {
		rel := strings.TrimPrefix(docPath, st.Root()+"/")
		rel = strings.ReplaceAll(rel, string(filepath.Separator), "/")
		return st.ReadFileAtRef(branch, rel)
	}
	return st.ReadFile(docPath)
}

func contentSHA256(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// staleApprovers returns, sorted and lowercase, the approvers whose approval
// counts toward publishing the review but was not given on the text with hash
// textHash. An approval counts when its assignment is approved (or holds a
// proposed revision the author is accepting) or when it is an approval record
// of the current round that is not the author's own acceptance. The text an
// approver saw is the content hash of their latest approved or
// proposed_revision decision on the review; none, or an empty hash, is stale.
func staleApprovers(r *db.Review, assignments []db.ReviewAssignment, approvals []db.Approval, decisions []db.DecisionRecord, textHash string, acceptingProposal bool) []string {
	author := strings.ToLower(r.RequestedBy)
	counted := map[string]bool{}
	for _, a := range assignments {
		if a.Status == "approved" || (acceptingProposal && a.Status == "proposed_revision") {
			counted[strings.ToLower(a.Reviewer)] = true
		}
	}
	for _, a := range approvals {
		if a.Round == r.Round && a.Decision == "approved" && strings.ToLower(a.ApprovedBy) != author {
			counted[strings.ToLower(a.ApprovedBy)] = true
		}
	}

	latest := map[string]db.DecisionRecord{}
	for _, d := range decisions {
		if d.Decision != "approved" && d.Decision != "proposed_revision" {
			continue
		}
		k := strings.ToLower(d.DecidedBy)
		if cur, ok := latest[k]; !ok || d.ID > cur.ID {
			latest[k] = d
		}
	}

	var stale []string
	for email := range counted {
		d, ok := latest[email]
		if !ok || d.ContentHash == "" || d.ContentHash != textHash {
			stale = append(stale, email)
		}
	}
	sort.Strings(stale)
	return stale
}

// checkApprovedText returns the hash of the text publishing the review would
// put in place, or errReviewChangedSinceApproval when an approval that counts
// was given on other text (see staleApprovers). Every failure to read the text
// or the approvals refuses: a review is never published on an unchecked text.
func (s *Server) checkApprovedText(ctx context.Context, orgID int, st *store.Store, review *db.Review, acceptingProposal bool) (string, error) {
	docPath := resolveDocPathFromStore(st, review.DocumentID)
	if docPath == "" {
		return "", fmt.Errorf("document was modified since review was sent: the document no longer exists")
	}
	raw, err := reviewText(st, docPath, review.ID)
	if err != nil {
		// review/<id> exists but has no file at the current path: the document
		// moved after the reviewer edited the branch. Same refusal as the merge.
		if _, refErr := st.RefHash(fmt.Sprintf("review/%d", review.ID)); refErr == nil && errors.Is(err, object.ErrFileNotFound) {
			return "", errMovedWithReviewerEdits
		}
		return "", fmt.Errorf("reading the review text: %w", err)
	}
	hash := contentSHA256(raw)
	assignments, err := s.db.ListAssignmentsForReview(ctx, orgID, review.ID)
	if err != nil {
		return "", fmt.Errorf("loading reviewer assignments: %w", err)
	}
	approvals, err := s.db.ApprovalsForReview(ctx, orgID, review.ID)
	if err != nil {
		return "", fmt.Errorf("loading approvals: %w", err)
	}
	decisions, err := s.db.GetReviewDecisions(ctx, orgID, review.ID)
	if err != nil {
		return "", fmt.Errorf("loading decisions: %w", err)
	}
	if stale := staleApprovers(review, assignments, approvals, decisions, hash, acceptingProposal); len(stale) > 0 {
		return "", fmt.Errorf("%w (approved by %s on other text)", errReviewChangedSinceApproval, strings.Join(stale, ", "))
	}
	return hash, nil
}
