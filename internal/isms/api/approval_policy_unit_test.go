package api

import (
	"testing"

	"isms.sh/internal/isms/db"
)

func TestCurrentRoundEvidence(t *testing.T) {
	review := &db.Review{Round: 2, RequestedBy: "Author@Example.com"}
	as, ap := currentRoundEvidence(review,
		[]db.ReviewAssignment{{Reviewer: "rev@example.com", Status: "approved"}, {Reviewer: "author@example.com", Status: "approved"}},
		[]db.Approval{
			{ApprovedBy: "old@example.com", Round: 1, Decision: "approved"},
			{ApprovedBy: "new@example.com", Round: 2, Decision: "approved"},
			{ApprovedBy: "AUTHOR@example.com", Round: 2, Decision: "approved"},
		})
	if len(as) != 1 || as[0].Reviewer != "rev@example.com" {
		t.Errorf("assignments = %+v, want only the reviewer", as)
	}
	if len(ap) != 1 || ap[0].ApprovedBy != "new@example.com" {
		t.Errorf("approvals = %+v, want only the current-round non-author record", ap)
	}
}
