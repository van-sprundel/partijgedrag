package inspect

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"partijgedrag/internal/analysis"
)

func PrintMotion(ctx context.Context, pool *pgxpool.Pool, writer io.Writer, motionKey string) error {
	var motion struct {
		MotionKey     string
		SourceID      string
		Title         *string
		Subject       *string
		Status        *string
		ProposedAt    *time.Time
		VotesSyncedAt *time.Time
	}

	err := pool.QueryRow(ctx, `
		SELECT motion_key,
		       source_id,
		       title,
		       subject,
		       status,
		       proposed_at,
		       votes_synced_at
		FROM motions
		WHERE motion_key = $1
	`, motionKey).Scan(
		&motion.MotionKey,
		&motion.SourceID,
		&motion.Title,
		&motion.Subject,
		&motion.Status,
		&motion.ProposedAt,
		&motion.VotesSyncedAt,
	)
	if err == pgx.ErrNoRows {
		return fmt.Errorf("motion not found: %s", motionKey)
	}
	if err != nil {
		return err
	}

	fmt.Fprintf(writer, "motion_key: %s\n", motion.MotionKey)
	fmt.Fprintf(writer, "source_id: %s\n", motion.SourceID)
	fmt.Fprintf(writer, "title: %s\n", value(motion.Title))
	fmt.Fprintf(writer, "subject: %s\n", value(motion.Subject))
	fmt.Fprintf(writer, "status: %s\n", value(motion.Status))
	fmt.Fprintf(writer, "proposed_at: %s\n", timeValue(motion.ProposedAt))
	fmt.Fprintf(writer, "votes_synced_at: %s\n", timeValue(motion.VotesSyncedAt))

	if err := printDecisions(ctx, pool, writer, motionKey); err != nil {
		return err
	}

	return printPartyPositions(ctx, pool, writer, motionKey)
}

func printDecisions(ctx context.Context, pool *pgxpool.Pool, writer io.Writer, motionKey string) error {
	decisions, err := analysis.LoadDecisions(ctx, pool, motionKey)
	if err != nil {
		return err
	}
	fmt.Fprintln(writer, "\ndecisions:")
	for _, d := range decisions {
		fmt.Fprintf(writer, "- %s source_id=%s type=%s status=%s order=%s votes=%d mistakes=%d text=%s\n",
			d.DecisionKey, d.SourceID, value(d.DecisionType), value(d.Status), intValue(d.DecisionOrder), d.VoteCount, d.MistakeCount, value(d.DecisionText))
	}
	if len(decisions) == 0 {
		fmt.Fprintln(writer, "- none")
	}
	return nil
}

func printPartyPositions(ctx context.Context, pool *pgxpool.Pool, writer io.Writer, motionKey string) error {
	tallies, err := analysis.LoadPartyTallies(ctx, pool, motionKey)
	if err != nil {
		return err
	}
	fmt.Fprintln(writer, "\nparty_positions:")
	for _, tally := range tallies {
		fmt.Fprintf(writer, "- %s party_id=%s position=%s voor=%d tegen=%d total=%d\n",
			tally.PartyName, value(tally.PartySourceID), tally.Position, tally.VotesFor, tally.VotesAgainst, tally.TotalVotes)
	}
	if len(tallies) == 0 {
		fmt.Fprintln(writer, "- none")
	}
	return nil
}

func value(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func timeValue(value *time.Time) string {
	if value == nil {
		return ""
	}
	return value.Format(time.RFC3339)
}

func intValue(value *int) string {
	if value == nil {
		return ""
	}
	return fmt.Sprintf("%d", *value)
}
