package db

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/jackc/pgx/v5"
)

// OverdueItem represents something that needs review attention.
type OverdueItem struct {
	EntityType  string `json:"entity_type"` // risk, supplier, system, legal, policy
	EntityID    string `json:"entity_id"`   // identifier (RISK-1, SUPPLIER-1, etc.)
	Title       string `json:"title"`
	Owner       string `json:"owner,omitempty"`
	NextReview  *Epoch `json:"next_review"`
	DaysLate    int    `json:"days_late"`
	Criticality string `json:"criticality,omitempty"` // risk level or criticality
	// State is set only for entity types whose problem is not lateness against a
	// review date: "expiring" or "expired" for supplier contracts and external links. Empty for
	// every review-cycle item, which is what keeps the existing clients — and
	// the "N days overdue" column — reading exactly as they did.
	State string `json:"state,omitempty"`
	// ParentTitle and LinkID are set only for external_link items (#316):
	// Title is the link's label, ParentTitle the record it hangs off, and LinkID
	// tells two links on one record apart (EntityID is the record's identifier).
	ParentTitle string `json:"parent_title,omitempty"`
	LinkID      int64  `json:"link_id,omitempty"`
	// For trust_certification items (#521) Title is the certification's label,
	// ParentTitle its issuer, LinkID its id and EntityID "CERT-<id>".
}

// OverdueSummary is the aggregate overdue status across all entity types.
type OverdueSummary struct {
	Risks             []OverdueItem `json:"risks"`
	Suppliers         []OverdueItem `json:"suppliers"`
	Systems           []OverdueItem `json:"systems"`
	Legal             []OverdueItem `json:"legal"`
	SupplierContracts []OverdueItem `json:"supplier_contracts"`
	ExternalLinks     []OverdueItem `json:"external_links"`
	// TrustCertifications lists every trust center certification that expires
	// within 30 days or has expired, published or not (#521).
	TrustCertifications []OverdueItem `json:"trust_certifications"`
	Tasks               []OverdueItem `json:"tasks"`
	TotalCount          int           `json:"total_count"`
}

// utcToday returns today's UTC calendar date as midnight UTC. Pass it as a DATE
// parameter: pgx takes the calendar day from the time's own fields.
func utcToday() time.Time {
	n := time.Now().UTC()
	return time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, time.UTC)
}

// GetOverdueSummary returns all overdue review items across entity types.
func (d *DB) GetOverdueSummary(ctx context.Context, orgID int, viewer TaskViewer) (*OverdueSummary, error) {
	// One rule: an item is overdue once its due day has ended, counted on the
	// UTC day (due 1 Jan is overdue from 2 Jan 00:00 UTC). The cutoff is the UTC
	// calendar date, never the host-local one, and DaysLate counts whole UTC
	// days from it (#503).
	now := utcToday()
	summary := &OverdueSummary{}

	// Overdue risks
	rows, err := d.pool.Query(ctx, `
		SELECT identifier, title,
			COALESCE((SELECT email FROM users WHERE id = risks.owner_id), ''),
			next_review, COALESCE(current_level, '')
		FROM risks
		WHERE organization_id = $1
			AND status NOT IN ('closed')
			AND next_review IS NOT NULL
			AND next_review < $2
			AND deleted_at IS NULL
		ORDER BY next_review ASC
	`, orgID, now)
	if err != nil {
		return nil, fmt.Errorf("overdue risks: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var item OverdueItem
		var reviewDate Epoch
		if err := rows.Scan(&item.EntityID, &item.Title, &item.Owner, &reviewDate, &item.Criticality); err != nil {
			return nil, fmt.Errorf("overdue risks: %w", err)
		}
		item.EntityType = "risk"
		item.NextReview = &reviewDate
		item.DaysLate = int(now.Sub(reviewDate.Time).Hours() / 24)
		summary.Risks = append(summary.Risks, item)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("overdue risks: %w", err)
	}

	// Overdue suppliers
	rows2, err := d.pool.Query(ctx, `
		SELECT identifier, name, criticality, next_review,
			COALESCE((SELECT email FROM users WHERE id = suppliers.owner_id), '')
		FROM suppliers
		WHERE organization_id = $1
			AND next_review IS NOT NULL
			AND next_review < $2
			AND deleted_at IS NULL
		ORDER BY next_review ASC
	`, orgID, now)
	if err != nil {
		return nil, fmt.Errorf("overdue suppliers: %w", err)
	}
	defer rows2.Close()
	for rows2.Next() {
		var item OverdueItem
		var reviewDate Epoch
		if err := rows2.Scan(&item.EntityID, &item.Title, &item.Criticality, &reviewDate, &item.Owner); err != nil {
			return nil, fmt.Errorf("overdue suppliers: %w", err)
		}
		item.EntityType = "supplier"
		item.NextReview = &reviewDate
		item.DaysLate = int(now.Sub(reviewDate.Time).Hours() / 24)
		summary.Suppliers = append(summary.Suppliers, item)
	}
	rows2.Close()
	if err := rows2.Err(); err != nil {
		return nil, fmt.Errorf("overdue suppliers: %w", err)
	}

	// Supplier contracts expiring within 30 days, or already expired (#44,
	// Annex A 5.20). This is NOT a review-cycle item: the date arithmetic is
	// done in SQL because contract_expiry is a DATE and a Go-side
	// now.Sub(midnight)/24h is off by one either side of a timezone boundary.
	rowsC, err := d.pool.Query(ctx, `
		SELECT identifier, name, criticality, contract_expiry,
			(contract_expiry - CURRENT_DATE)::int AS days_until,
			COALESCE((SELECT email FROM users WHERE id = suppliers.owner_id), '')
		FROM suppliers
		WHERE organization_id = $1
			AND contract_expiry IS NOT NULL
			AND (contract_expiry - CURRENT_DATE)::int <= 30
			AND COALESCE(status, 'active') <> 'terminated'
			AND deleted_at IS NULL
		ORDER BY contract_expiry ASC
	`, orgID)
	if err != nil {
		return nil, fmt.Errorf("overdue supplier contracts: %w", err)
	}
	defer rowsC.Close()
	for rowsC.Next() {
		var item OverdueItem
		var expiry Epoch
		var daysUntil int
		if err := rowsC.Scan(&item.EntityID, &item.Title, &item.Criticality, &expiry, &daysUntil, &item.Owner); err != nil {
			return nil, fmt.Errorf("overdue supplier contracts: %w", err)
		}
		item.EntityType = "supplier_contract"
		item.NextReview = &expiry
		// Negative until the contract expires, so the shared "days late"
		// column reads correctly the moment it does.
		item.DaysLate = -daysUntil
		if daysUntil < 0 {
			item.State = "expired"
		} else {
			item.State = "expiring"
		}
		summary.SupplierContracts = append(summary.SupplierContracts, item)
	}
	rowsC.Close()
	if err := rowsC.Err(); err != nil {
		return nil, fmt.Errorf("overdue supplier contracts: %w", err)
	}

	// External evidence links on suppliers that expire within 30 days or have
	// expired (#316). Same SQL-side date arithmetic and exclusions as the
	// contract block above. Like a contract, a link gets a renewal task, owned
	// by the supplier's owner (#489).
	rowsL, err := d.pool.Query(ctx, `
		SELECT s.identifier, s.name, s.criticality, l.id, l.label, l.valid_until,
			(l.valid_until - CURRENT_DATE)::int AS days_until,
			COALESCE((SELECT email FROM users WHERE id = s.owner_id), '')
		FROM external_links l
		JOIN suppliers s ON s.id = l.entity_id AND s.organization_id = l.organization_id
		WHERE l.organization_id = $1
			AND l.entity_type = 'supplier'
			AND l.valid_until IS NOT NULL
			AND (l.valid_until - CURRENT_DATE)::int <= 30
			AND l.deleted_at IS NULL
			AND COALESCE(s.status, 'active') <> 'terminated'
			AND s.deleted_at IS NULL
		ORDER BY l.valid_until ASC, l.id ASC
	`, orgID)
	if err != nil {
		return nil, fmt.Errorf("overdue external links: %w", err)
	}
	defer rowsL.Close()
	for rowsL.Next() {
		var item OverdueItem
		var validUntil Epoch
		var daysUntil int
		if err := rowsL.Scan(&item.EntityID, &item.ParentTitle, &item.Criticality, &item.LinkID, &item.Title, &validUntil, &daysUntil, &item.Owner); err != nil {
			return nil, fmt.Errorf("overdue external links: %w", err)
		}
		item.EntityType = "external_link"
		item.NextReview = &validUntil
		item.DaysLate = -daysUntil
		if daysUntil < 0 {
			item.State = "expired"
		} else {
			item.State = "expiring"
		}
		summary.ExternalLinks = append(summary.ExternalLinks, item)
	}
	rowsL.Close()
	if err := rowsL.Err(); err != nil {
		return nil, fmt.Errorf("overdue external links: %w", err)
	}

	// Trust center certifications that expire within 30 days or have expired
	// (#521), same SQL-side date arithmetic as the external links above. Every
	// certification counts, published or not, and a certification has no owner.
	rowsT, err := d.pool.Query(ctx, `
		SELECT c.id, c.label, c.issuer, c.valid_until,
			(c.valid_until - CURRENT_DATE)::int AS days_until
		FROM trust_center_certifications c
		WHERE c.organization_id = $1
			AND c.valid_until IS NOT NULL
			AND (c.valid_until - CURRENT_DATE)::int <= 30
		ORDER BY c.valid_until ASC, c.id ASC
	`, orgID)
	if err != nil {
		return nil, fmt.Errorf("overdue trust certifications: %w", err)
	}
	defer rowsT.Close()
	for rowsT.Next() {
		var item OverdueItem
		var validUntil Epoch
		var daysUntil int
		if err := rowsT.Scan(&item.LinkID, &item.Title, &item.ParentTitle, &validUntil, &daysUntil); err != nil {
			return nil, fmt.Errorf("overdue trust certifications: %w", err)
		}
		item.EntityType = "trust_certification"
		item.EntityID = fmt.Sprintf("CERT-%d", item.LinkID)
		item.NextReview = &validUntil
		item.DaysLate = -daysUntil
		if daysUntil < 0 {
			item.State = "expired"
		} else {
			item.State = "expiring"
		}
		summary.TrustCertifications = append(summary.TrustCertifications, item)
	}
	rowsT.Close()
	if err := rowsT.Err(); err != nil {
		return nil, fmt.Errorf("overdue trust certifications: %w", err)
	}

	// Overdue systems (access reviews)
	rows3, err := d.pool.Query(ctx, `
		SELECT identifier, name, criticality, next_review,
			COALESCE((SELECT email FROM users WHERE id = systems.owner_id), '')
		FROM systems
		WHERE organization_id = $1
			AND next_review IS NOT NULL
			AND next_review < $2
			AND deleted_at IS NULL
		ORDER BY next_review ASC
	`, orgID, now)
	if err != nil {
		return nil, fmt.Errorf("overdue systems: %w", err)
	}
	defer rows3.Close()
	for rows3.Next() {
		var item OverdueItem
		var reviewDate Epoch
		if err := rows3.Scan(&item.EntityID, &item.Title, &item.Criticality, &reviewDate, &item.Owner); err != nil {
			return nil, fmt.Errorf("overdue systems: %w", err)
		}
		item.EntityType = "system"
		item.NextReview = &reviewDate
		item.DaysLate = int(now.Sub(reviewDate.Time).Hours() / 24)
		summary.Systems = append(summary.Systems, item)
	}
	rows3.Close()
	if err := rows3.Err(); err != nil {
		return nil, fmt.Errorf("overdue systems: %w", err)
	}

	// Overdue legal requirements
	rows4, err := d.pool.Query(ctx, `
		SELECT identifier, title,
			COALESCE((SELECT email FROM users WHERE id = legal_requirements.owner_id), ''),
			next_review, COALESCE(current_level, '')
		FROM legal_requirements
		WHERE organization_id = $1
			AND next_review IS NOT NULL
			AND next_review < $2
			AND deleted_at IS NULL
		ORDER BY next_review ASC
	`, orgID, now)
	if err != nil {
		return nil, fmt.Errorf("overdue legal requirements: %w", err)
	}
	defer rows4.Close()
	for rows4.Next() {
		var item OverdueItem
		var reviewDate Epoch
		if err := rows4.Scan(&item.EntityID, &item.Title, &item.Owner, &reviewDate, &item.Criticality); err != nil {
			return nil, fmt.Errorf("overdue legal requirements: %w", err)
		}
		item.EntityType = "legal"
		item.NextReview = &reviewDate
		item.DaysLate = int(now.Sub(reviewDate.Time).Hours() / 24)
		summary.Legal = append(summary.Legal, item)
	}
	rows4.Close()
	if err := rows4.Err(); err != nil {
		return nil, fmt.Errorf("overdue legal requirements: %w", err)
	}

	// Overdue tasks — scoped to the viewer so a private task's title/assignee
	// doesn't leak through the overdue widget (#178 review).
	visT, visArgs := viewer.visibilityClause(3)
	rows5, err := d.pool.Query(ctx, `
		SELECT t.id::text, t.title,
			COALESCE((SELECT email FROM users WHERE id = t.assignee_id), ''),
			t.due_date, t.priority
		FROM tasks t
		WHERE t.organization_id = $1
			AND t.status NOT IN ('done', 'cancelled')
			AND t.due_date IS NOT NULL
			AND t.due_date < $2
			AND t.deleted_at IS NULL`+visT+`
		ORDER BY t.due_date ASC
	`, append([]interface{}{orgID, now}, visArgs...)...)
	if err != nil {
		return nil, fmt.Errorf("overdue tasks: %w", err)
	}
	defer rows5.Close()
	for rows5.Next() {
		var item OverdueItem
		var dueDate Epoch
		if err := rows5.Scan(&item.EntityID, &item.Title, &item.Owner, &dueDate, &item.Criticality); err != nil {
			return nil, fmt.Errorf("overdue tasks: %w", err)
		}
		item.EntityType = "task"
		item.NextReview = &dueDate
		item.DaysLate = int(now.Sub(dueDate.Time).Hours() / 24)
		summary.Tasks = append(summary.Tasks, item)
	}
	rows5.Close()
	if err := rows5.Err(); err != nil {
		return nil, fmt.Errorf("overdue tasks: %w", err)
	}

	summary.TotalCount = len(summary.Risks) + len(summary.Suppliers) +
		len(summary.Systems) + len(summary.Legal) + len(summary.Tasks) +
		len(summary.SupplierContracts) + len(summary.ExternalLinks) +
		len(summary.TrustCertifications)

	return summary, nil
}

// CreatedReviewTasks is the result of auto-creating review tasks.
type CreatedReviewTasks struct {
	Created []Task `json:"created"`
	Skipped int    `json:"skipped"` // already had open task
	Total   int    `json:"total"`
	// Failed counts items whose task could not be created (each is logged).
	Failed int `json:"failed"`
	// Unassigned counts items with no owner and no fallback assignee, which are
	// skipped rather than attempted.
	Unassigned int `json:"unassigned"`
}

// CreateOverdueReviewTasks creates tasks for all overdue items.
// Deduplicates: skips if an open task with matching task_type and title substring already exists.
// OverdueDocumentReviews returns documents where the last approved version is older than review_cycle months.
// Joins document_versions with reviews to get owner and title.
// Uses owner and review_cycle_months from document_versions (snapshotted from frontmatter at approval time).
// Falls back to review requester and 12-month default for older versions without snapshots.
func (d *DB) OverdueDocumentReviews(ctx context.Context, orgID int) ([]OverdueItem, error) {
	rows, err := d.pool.Query(ctx, `
		SELECT DISTINCT ON (dv.document_id)
			dv.document_id, dv.version, dv.created_by, dv.created_at,
			COALESCE(r.title, dv.document_id),
			COALESCE(NULLIF(dv.owner, ''), (SELECT email FROM users WHERE id = r.requested_by_id), dv.created_by),
			COALESCE(dv.review_cycle_months, 12)
		FROM document_versions dv
		LEFT JOIN reviews r ON r.organization_id = dv.organization_id
			AND r.document_id = dv.document_id AND r.status = 'merged'
			-- only reviews of this incarnation of the document: not older than its
			-- first active version (a recreated id must not show an old review)
			AND r.updated_at >= (SELECT min(v2.created_at) FROM document_versions v2
				WHERE v2.organization_id = dv.organization_id AND v2.document_id = dv.document_id AND v2.archived_at IS NULL)
		WHERE dv.organization_id = $1 AND dv.archived_at IS NULL
		ORDER BY dv.document_id, dv.created_at DESC
	`, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	now := time.Now()
	var items []OverdueItem
	for rows.Next() {
		var docID, version, createdBy, title, owner string
		var createdAt Epoch
		var reviewCycleMonths int
		if err := rows.Scan(&docID, &version, &createdBy, &createdAt, &title, &owner, &reviewCycleMonths); err != nil {
			return nil, err
		}
		if reviewCycleMonths <= 0 {
			reviewCycleMonths = 12
		}
		nextReview := createdAt.AddDate(0, reviewCycleMonths, 0)
		if nextReview.After(now) {
			continue // not overdue
		}
		daysLate := int(now.Sub(nextReview).Hours() / 24)
		due := Epoch{Time: nextReview}
		items = append(items, OverdueItem{
			EntityType: "document",
			EntityID:   docID,
			Title:      title,
			Owner:      owner,
			NextReview: &due,
			DaysLate:   daysLate,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return items, nil
}

// OverdueObjectiveCheckins returns active objectives where the last checkin is older than checkin_cycle months.
// For objectives with no checkins yet, uses started_at (or created_at) as baseline.
func (d *DB) OverdueObjectiveCheckins(ctx context.Context, orgID int) ([]OverdueItem, error) {
	rows, err := d.pool.Query(ctx, `
		SELECT o.id, o.display_id, o.title,
			COALESCE((SELECT email FROM users WHERE id = o.owner_id), ''),
			COALESCE(o.checkin_cycle, 12),
			(SELECT MAX(c.occurred_at) FROM checkins c WHERE c.objective_id = o.id),
			COALESCE(o.started_at, o.created_at)
		FROM objectives o
		WHERE o.organization_id = $1 AND o.status = 'active' AND o.deleted_at IS NULL
	`, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	now := time.Now()
	var items []OverdueItem
	for rows.Next() {
		var id int64
		var displayID, title, owner string
		var cycle int
		var lastCheckin *Epoch
		var baseline Epoch
		if err := rows.Scan(&id, &displayID, &title, &owner, &cycle, &lastCheckin, &baseline); err != nil {
			return nil, err
		}
		if cycle <= 0 {
			cycle = 12
		}
		// Use last checkin if available, otherwise started_at/created_at
		var nextDue time.Time
		if lastCheckin != nil && !lastCheckin.IsZero() {
			nextDue = lastCheckin.AddDate(0, cycle, 0)
		} else {
			nextDue = baseline.AddDate(0, cycle, 0)
		}
		if nextDue.After(now) {
			continue
		}
		daysLate := int(now.Sub(nextDue).Hours() / 24)
		due := Epoch{Time: nextDue}
		items = append(items, OverdueItem{
			EntityType: "objective",
			EntityID:   displayID,
			Title:      title,
			Owner:      owner,
			NextReview: &due,
			DaysLate:   daysLate,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return items, nil
}

// Every task is a "review" task: the title says what it is for, and the tasks
// table accepts no other review-like type. An item with no owner goes to
// fallbackAssignee (a real user's email, e.g. whoever clicked the button); with
// an empty fallback it is skipped and counted in Unassigned. A failed insert is
// counted in Failed and logged, never ignored.
//
// Each task is linked to the record it reviews (both directions, in the same
// transaction as the task). An item skipped because its open task already exists
// has the link written again, which is idempotent; a failure there counts in
// Failed too. A trust certification has no linkable record.
func (d *DB) CreateOverdueReviewTasks(ctx context.Context, orgID int, createdBy, fallbackAssignee string) (*CreatedReviewTasks, error) {
	// System rollup — needs full visibility so review tasks are created for every
	// overdue task (incl. private) and dedup is correct.
	summary, err := d.GetOverdueSummary(ctx, orgID, TaskViewer{CanSeeAll: true})
	if err != nil {
		return nil, err
	}

	// Load existing open review tasks to deduplicate.
	existingTasks, err := d.ListTasksWhere(ctx, orgID, TaskViewer{CanSeeAll: true}, "status NOT IN ('done','cancelled')", 1000)
	if err != nil {
		return nil, fmt.Errorf("overdue tasks: listing open tasks: %w", err)
	}
	existing := map[string]string{} // type:title -> identifier of the open task
	for _, t := range existingTasks {
		existing[t.TaskType+":"+t.Title] = t.Identifier
	}

	result := &CreatedReviewTasks{}

	type pendingTask struct {
		title    string
		taskType string
		priority string
		dueDate  *Epoch
		owner    string
		// refType/refID name the record the task reviews, as an entity reference
		// (empty when there is none).
		refType, refID string
	}

	var pending []pendingTask

	for _, r := range summary.Risks {
		pending = append(pending, pendingTask{
			title:    "Risk review: " + r.Title + " (" + r.EntityID + ")",
			taskType: "review",
			priority: levelToPriority(r.Criticality),
			dueDate:  r.NextReview,
			owner:    r.Owner,
			refType:  "risk",
			refID:    r.EntityID,
		})
	}
	for _, s := range summary.Suppliers {
		pending = append(pending, pendingTask{
			title:    "Supplier review: " + s.Title + " (" + s.EntityID + ")",
			taskType: "review",
			priority: criticalityToPriority(s.Criticality),
			dueDate:  s.NextReview,
			owner:    s.Owner,
			refType:  "supplier",
			refID:    s.EntityID,
		})
	}
	for _, s := range summary.SupplierContracts {
		pending = append(pending, pendingTask{
			title:    "Contract renewal: " + s.Title + " (" + s.EntityID + ")",
			taskType: "review",
			priority: criticalityToPriority(s.Criticality),
			dueDate:  s.NextReview,
			owner:    s.Owner,
			refType:  "supplier",
			refID:    s.EntityID,
		})
	}
	for _, l := range summary.ExternalLinks {
		pending = append(pending, pendingTask{
			title:    "Renewal: " + l.Title + " - " + l.ParentTitle + " (" + l.EntityID + ")",
			taskType: "review",
			priority: criticalityToPriority(l.Criticality),
			dueDate:  l.NextReview,
			owner:    l.Owner,
			refType:  "supplier",
			refID:    l.EntityID,
		})
	}
	// A certification has no owner: the task goes to the fallback assignee, or
	// is counted Unassigned (which is how the manager cron skips it).
	for _, c := range summary.TrustCertifications {
		pending = append(pending, pendingTask{
			title:    "Renewal: " + c.Title + " (trust center)",
			taskType: "review",
			priority: "medium",
			dueDate:  c.NextReview,
		})
	}
	for _, s := range summary.Systems {
		pending = append(pending, pendingTask{
			title:    "Access review: " + s.Title + " (" + s.EntityID + ")",
			taskType: "review",
			priority: criticalityToPriority(s.Criticality),
			dueDate:  s.NextReview,
			owner:    s.Owner,
			refType:  "system",
			refID:    s.EntityID,
		})
	}
	for _, l := range summary.Legal {
		pending = append(pending, pendingTask{
			title:    "Legal review: " + l.Title + " (" + l.EntityID + ")",
			taskType: "review",
			priority: levelToPriority(l.Criticality),
			dueDate:  l.NextReview,
			owner:    l.Owner,
			refType:  "legal_requirement",
			refID:    l.EntityID,
		})
	}

	// Document reviews — from document_versions table (most recent per doc)
	docVersions, err := d.OverdueDocumentReviews(ctx, orgID)
	if err != nil {
		return nil, fmt.Errorf("overdue tasks: document reviews: %w", err)
	}
	for _, dv := range docVersions {
		pending = append(pending, pendingTask{
			title:    "Document review: " + dv.Title + " (" + dv.EntityID + ")",
			taskType: "review",
			priority: "medium",
			dueDate:  dv.NextReview,
			owner:    dv.Owner,
			refType:  "document",
			refID:    dv.EntityID,
		})
	}

	// Objective check-ins overdue
	objCheckins, err := d.OverdueObjectiveCheckins(ctx, orgID)
	if err != nil {
		return nil, fmt.Errorf("overdue tasks: objective check-ins: %w", err)
	}
	for _, oc := range objCheckins {
		pending = append(pending, pendingTask{
			title:    "Objective check-in: " + oc.Title + " (" + oc.EntityID + ")",
			taskType: "review",
			priority: "medium",
			dueDate:  oc.NextReview,
			owner:    oc.Owner,
			refType:  "objective",
			refID:    oc.EntityID,
		})
	}

	result.Total = len(pending)

	for _, p := range pending {
		key := p.taskType + ":" + p.title
		if ident, ok := existing[key]; ok {
			result.Skipped++
			if p.refType != "" {
				if err := d.linkTaskToRecord(ctx, orgID, createdBy, ident, p.refType, p.refID); err != nil {
					result.Failed++
					log.Printf("overdue tasks: org %d: linking existing task %s to %s %s failed: %v", orgID, ident, p.refType, p.refID, err)
				}
			}
			continue
		}
		assignee := p.owner
		if assignee == "" {
			assignee = fallbackAssignee
		}
		if assignee == "" {
			result.Unassigned++
			continue
		}
		task := Task{
			Title:     p.title,
			TaskType:  p.taskType,
			Assignee:  assignee,
			CreatedBy: createdBy,
			Status:    "open",
			Priority:  p.priority,
			DueDate:   p.dueDate,
		}
		// The task and its link rows are one unit: a failure leaves none of them.
		err := d.WithOrgTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
			if err := CreateTaskTx(ctx, tx, orgID, &task); err != nil {
				return err
			}
			if p.refType == "" {
				return nil
			}
			return createReferencePairTx(ctx, tx, orgID, createdBy, "task", task.Identifier, p.refType, p.refID)
		})
		if err != nil {
			result.Failed++
			log.Printf("overdue tasks: org %d: creating %q (assignee %q) failed: %v", orgID, p.title, assignee, err)
			continue
		}
		result.Created = append(result.Created, task)
		existing[key] = task.Identifier
	}

	return result, nil
}

// createReferencePairTx writes a link and its reverse, like the Links tab does.
func createReferencePairTx(ctx context.Context, tx pgx.Tx, orgID int, actor, aType, aID, bType, bID string) error {
	if err := CreateReferenceTx(ctx, tx, orgID, &EntityReference{
		SourceType: aType, SourceID: aID, TargetType: bType, TargetID: bID, CreatedBy: actor,
	}); err != nil {
		return err
	}
	return CreateReferenceTx(ctx, tx, orgID, &EntityReference{
		SourceType: bType, SourceID: bID, TargetType: aType, TargetID: aID, CreatedBy: actor,
	})
}

// linkTaskToRecord links an existing review task and the record it reviews.
func (d *DB) linkTaskToRecord(ctx context.Context, orgID int, actor, taskIdent, refType, refID string) error {
	return d.WithOrgTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		return createReferencePairTx(ctx, tx, orgID, actor, "task", taskIdent, refType, refID)
	})
}

func levelToPriority(level string) string {
	switch level {
	case "critical":
		return "critical"
	case "high":
		return "high"
	case "medium":
		return "medium"
	default:
		return "low"
	}
}

func criticalityToPriority(crit string) string {
	switch crit {
	case "critical":
		return "critical"
	case "high":
		return "high"
	case "medium":
		return "medium"
	default:
		return "low"
	}
}
