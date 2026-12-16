package main

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"isms.sh/internal/isms/client"
	"isms.sh/internal/isms/timefmt"
)

func reviewCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "review",
		Short: "Document review workflow",
	}

	cmd.AddCommand(reviewSendCmd(), reviewListCmd(), reviewShowCmd(), reviewCloseCmd(), reviewApproveCmd(), reviewAssignCmd())
	return cmd
}

func reviewSendCmd() *cobra.Command {
	var reviewers []string

	cmd := &cobra.Command{
		Use:   "send <document-id>",
		Short: "Send a document for review",
		Long: `Sends a document for review. A first send needs at least one reviewer (--to).
When changes were requested (or an approved review was edited since it was
sent), the review is resubmitted; --to is then optional and the existing
reviewers are kept and notified again.
Use 'isms review assign' to add reviewers to an open review later.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			docID := args[0]

			c := requireAPI()
			result, err := c.SendReview(docID, &client.ReviewSendRequest{
				Reviewers: reviewers,
			})
			if err != nil {
				return err
			}
			list := strings.Join(reviewers, ", ")
			// Template documents have no version.
			ver := ""
			if result.Version != "" {
				ver = "v" + result.Version
			}
			switch {
			case result.Round > 0:
				fmt.Printf("Review #%d for %s resubmitted (%s)\n", result.ReviewID, docID, strings.Join(nonEmpty("round "+strconv.Itoa(result.Round), ver), ", "))
				if len(reviewers) > 0 {
					fmt.Printf("Reviewers added: %s\n", list)
				}
			case result.Message != "":
				fmt.Printf("Review #%d for %s is already open: %s\n", result.ReviewID, docID, result.Message)
				if len(reviewers) > 0 {
					fmt.Printf("Reviewers: %s\n", list)
				}
			default:
				fmt.Printf("Review #%d created for %s%s\n", result.ReviewID, docID, paren(ver))
				fmt.Printf("Reviewers: %s\n", list)
			}
			return nil
		},
	}

	cmd.Flags().StringArrayVar(&reviewers, "to", nil, "Reviewer email (repeatable; required for a first send, optional when resubmitting)")
	return cmd
}

func reviewListCmd() *cobra.Command {
	var status string

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List reviews",
		RunE: func(cmd *cobra.Command, args []string) error {
			c := requireAPI()
			reviews, err := c.ListReviews(status)
			if err != nil {
				return err
			}
			if len(reviews) == 0 {
				fmt.Println("No reviews found.")
				return nil
			}
			fmt.Printf("  %-6s %-10s %-14s %-36s %-20s %s\n",
				"ID", "STATUS", "DOCUMENT", "TITLE", "REQUESTED BY", "DATE")
			fmt.Printf("  %s\n", strings.Repeat("-", 100))
			for _, r := range reviews {
				fmt.Printf("  %-6d %-10s %-14s %-36s %-20s %s\n",
					r.ID,
					r.Status,
					r.DocumentID,
					truncate(r.Title, 36),
					truncate(r.RequestedBy, 20),
					timefmt.LocalDay(r.CreatedAt),
				)
			}
			fmt.Printf("\n%d review(s)\n", len(reviews))
			return nil
		},
	}

	cmd.Flags().StringVar(&status, "status", "", "Filter by status (open, closed)")
	return cmd
}

func reviewShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "show <review-id>",
		Short: "Show review details",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := strconv.Atoi(args[0])
			if err != nil {
				return fmt.Errorf("invalid review ID: %s", args[0])
			}

			c := requireAPI()
			review, err := c.GetReview(id)
			if err != nil {
				return err
			}
			fmt.Printf("Review #%d\n", review.ID)
			fmt.Printf("  Document:     %s\n", review.DocumentID)
			fmt.Printf("  Type:         %s\n", review.DocumentType)
			fmt.Printf("  Title:        %s\n", review.Title)
			fmt.Printf("  Version:      %s\n", review.Version)
			fmt.Printf("  Status:       %s\n", review.Status)
			fmt.Printf("  Requested by: %s\n", review.RequestedBy)
			fmt.Printf("  Created:      %s\n", timefmt.LocalTime(review.CreatedAt))
			fmt.Printf("  Updated:      %s\n", timefmt.LocalTime(review.UpdatedAt))
			fmt.Printf("  Comments:     %d (%d open)\n", review.CommentCount, review.OpenComments)
			return nil
		},
	}
}

func reviewApproveCmd() *cobra.Command {
	var comment string

	cmd := &cobra.Command{
		Use:   "approve <review-id>",
		Short: "Approve a review (sets document to approved status)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := strconv.Atoi(args[0])
			if err != nil {
				return fmt.Errorf("invalid review ID: %s", args[0])
			}

			c := requireAPI()
			// The status endpoint only accepts "closed"; other transitions go
			// through dedicated handlers — approve via the real approval handler (#51).
			if err := c.ApproveReview(id, "approved", comment); err != nil {
				return err
			}
			fmt.Printf("Review #%d approved.\n", id)
			return nil
		},
	}

	cmd.Flags().StringVar(&comment, "comment", "", "Approval comment")
	return cmd
}

func reviewAssignCmd() *cobra.Command {
	var (
		reviewers []string
		message   string
	)

	cmd := &cobra.Command{
		Use:   "assign <review-id>",
		Short: "Assign reviewers to a review",
		Long:  "Adds reviewers to an open or changes-requested review; its status does not change. An approved review is refused, and so is a changes-requested one that holds a proposed revision. All assigned reviewers must approve before the review is complete.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := strconv.Atoi(args[0])
			if err != nil {
				return fmt.Errorf("invalid review ID: %s", args[0])
			}
			if len(reviewers) == 0 {
				return fmt.Errorf("at least one reviewer required (use --to)")
			}

			c := requireAPI()
			if err := c.ForwardReview(id, reviewers, message); err != nil {
				return err
			}
			fmt.Printf("Review #%d forwarded to %s\n", id, strings.Join(reviewers, ", "))
			if message != "" {
				fmt.Printf("Note: %s\n", message)
			}
			return nil
		},
	}

	cmd.Flags().StringArrayVar(&reviewers, "to", nil, "Reviewer email (repeatable, required)")
	cmd.Flags().StringVar(&message, "message", "", "Optional note to the reviewers")
	return cmd
}

func reviewCloseCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "close <review-id>",
		Short: "Close a review",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := strconv.Atoi(args[0])
			if err != nil {
				return fmt.Errorf("invalid review ID: %s", args[0])
			}

			c := requireAPI()
			if err := c.UpdateReviewStatus(id, "closed"); err != nil {
				return err
			}
			fmt.Printf("Review #%d closed.\n", id)
			return nil
		},
	}
}

// paren returns " (s)", or "" when s is empty.
func paren(s string) string {
	if s == "" {
		return ""
	}
	return " (" + s + ")"
}

func nonEmpty(ss ...string) []string {
	var out []string
	for _, s := range ss {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}
