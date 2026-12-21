package api

import (
	"strings"
	"testing"

	"isms.sh/internal/isms/db"
)

func TestStaleApprovers(t *testing.T) {
	review := &db.Review{RequestedBy: "Author@x.test", Round: 2}
	dec := func(id int, who, decision, hash string) db.DecisionRecord {
		return db.DecisionRecord{ID: id, DecidedBy: who, Decision: decision, ContentHash: hash}
	}
	cases := []struct {
		name      string
		asg       []db.ReviewAssignment
		apr       []db.Approval
		dec       []db.DecisionRecord
		accepting bool
		want      string
	}{
		{name: "approved on the text",
			asg: []db.ReviewAssignment{{Reviewer: "a@x.test", Status: "approved"}},
			dec: []db.DecisionRecord{dec(1, "A@x.test", "approved", "H")}},
		{name: "approved on other text",
			asg:  []db.ReviewAssignment{{Reviewer: "a@x.test", Status: "approved"}},
			dec:  []db.DecisionRecord{dec(1, "a@x.test", "approved", "OLD")},
			want: "a@x.test"},
		{name: "latest decision wins",
			asg: []db.ReviewAssignment{{Reviewer: "a@x.test", Status: "approved"}},
			dec: []db.DecisionRecord{dec(5, "a@x.test", "approved", "H"), dec(2, "a@x.test", "approved", "OLD")}},
		{name: "no decision or empty hash is stale",
			asg:  []db.ReviewAssignment{{Reviewer: "a@x.test", Status: "approved"}, {Reviewer: "b@x.test", Status: "approved"}},
			dec:  []db.DecisionRecord{dec(1, "b@x.test", "approved", "")},
			want: "a@x.test,b@x.test"},
		{name: "pending and changes requested do not count",
			asg: []db.ReviewAssignment{{Reviewer: "a@x.test", Status: "pending"}, {Reviewer: "b@x.test", Status: "changes_requested"}}},
		{name: "a proposal counts only when accepted",
			asg: []db.ReviewAssignment{{Reviewer: "b@x.test", Status: "proposed_revision"}},
			dec: []db.DecisionRecord{dec(1, "b@x.test", "proposed_revision", "OLD")}},
		{name: "accepting a proposal edited afterwards",
			asg:       []db.ReviewAssignment{{Reviewer: "b@x.test", Status: "proposed_revision"}},
			dec:       []db.DecisionRecord{dec(1, "b@x.test", "proposed_revision", "OLD")},
			accepting: true, want: "b@x.test"},
		{name: "an earlier approval does not cover a later proposal",
			asg:       []db.ReviewAssignment{{Reviewer: "a@x.test", Status: "approved"}, {Reviewer: "b@x.test", Status: "proposed_revision"}},
			dec:       []db.DecisionRecord{dec(1, "a@x.test", "approved", "OLD"), dec(2, "b@x.test", "proposed_revision", "H")},
			accepting: true, want: "a@x.test"},
		{name: "current-round approval record without assignment counts, older rounds and the author do not",
			apr: []db.Approval{
				{ApprovedBy: "mgr@x.test", Decision: "approved", Round: 2},
				{ApprovedBy: "old@x.test", Decision: "approved", Round: 1},
				{ApprovedBy: "author@x.test", Decision: "approved", Round: 2},
				{ApprovedBy: "cr@x.test", Decision: "changes_requested", Round: 2},
			},
			dec:  []db.DecisionRecord{dec(1, "mgr@x.test", "approved", "OLD")},
			want: "mgr@x.test"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := strings.Join(staleApprovers(review, c.asg, c.apr, c.dec, "H", c.accepting), ",")
			if got != c.want {
				t.Errorf("staleApprovers = %q, want %q", got, c.want)
			}
		})
	}
}
