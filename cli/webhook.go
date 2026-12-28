package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/motherlodelab/magpie/store"
	"github.com/motherlodelab/magpie/webhook"

	"github.com/spf13/cobra"
)

var validDeliveryStatuses = []string{
	store.DeliveryPending,
	store.DeliveryDelivering,
	store.DeliveryDelivered,
	store.DeliveryDead,
}

func newWebhookCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "webhook",
		Short: "Inspect, replay, and flush durable webhook deliveries",
		Long: `Manage durable webhook deliveries stored in the SQLite cache DB.

Subcommands:
  magpie webhook deliveries [--endpoint id] [--status ...] [--limit N] [--json]
  magpie webhook replay <id>
  magpie webhook flush [--wait 30s]`,
	}
	cmd.AddCommand(
		newWebhookDeliveriesCmd(),
		newWebhookReplayCmd(),
		newWebhookFlushCmd(),
	)
	return cmd
}

func newWebhookDeliveriesCmd() *cobra.Command {
	var endpoint, status string
	var limit int
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "deliveries",
		Short: "List webhook delivery rows newest-first",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			return runWebhookDeliveries(endpoint, status, limit, asJSON)
		},
	}
	cmd.Flags().StringVar(&endpoint, "endpoint", "", "filter by endpoint ID or URL")
	cmd.Flags().StringVar(&status, "status", "", "filter by status: pending|delivering|delivered|dead")
	cmd.Flags().IntVar(&limit, "limit", 20, "maximum rows to show (0 = all)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print rows as a JSON array")
	return cmd
}

func runWebhookDeliveries(endpoint, status string, limit int, asJSON bool) error {
	if status != "" && !slices.Contains(validDeliveryStatuses, status) {
		return fail(2, "webhook deliveries: invalid --status %q (want pending|delivering|delivered|dead)", status)
	}
	if limit < 0 {
		return fail(2, "webhook deliveries: --limit must be >= 0")
	}
	cfg, err := resolveConfig()
	if err != nil {
		return err
	}
	db, err := openCmdDB(cfg)
	if err != nil {
		return err
	}
	defer closeDB(db)

	rows, err := db.ListDeliveries(endpoint, status, limit)
	if err != nil {
		return err
	}
	if asJSON {
		doc, merr := marshalOut(rows, "webhook deliveries")
		if merr != nil {
			return merr
		}
		return writeOut("", doc)
	}
	if len(rows) == 0 {
		fmt.Fprintln(os.Stderr, "webhook: no matching deliveries")
		return nil
	}
	return writeDeliveriesTable(os.Stdout, rows)
}

func writeDeliveriesTable(w io.Writer, rows []store.WebhookDelivery) error {
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tENDPOINT\tEVENT\tMSG_ID\tSTATUS\tHTTP\tATTEMPTS\tCREATED_AT\tERROR") //nolint:errcheck // tabwriter buffers; Flush reports write errors
	for _, r := range rows {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%d\t%d\t%s\t%s\n", //nolint:errcheck // tabwriter buffers; Flush reports write errors
			r.ID, r.Endpoint, r.Event, r.MsgID, r.Status, r.HTTPCode, r.Attempts, r.CreatedAt, r.Error)
	}
	return tw.Flush()
}

func newWebhookReplayCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "replay <id>",
		Short: "Requeue and attempt a delivery using the same webhook-id",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runWebhookReplay(cmd.Context(), args[0])
		},
	}
}

func runWebhookReplay(ctx context.Context, id string) error {
	cfg, err := resolveConfig()
	if err != nil {
		return err
	}
	db, err := openCmdDB(cfg)
	if err != nil {
		return err
	}
	defer closeDB(db)

	existing, err := db.GetDelivery(id)
	if err != nil {
		return err
	}
	if !strings.HasPrefix(existing.Endpoint, "http://") && !strings.HasPrefix(existing.Endpoint, "https://") {
		return fail(2, "webhook replay: delivery %s targets named endpoint %q, which requires its owning app to resolve", id, existing.Endpoint)
	}
	if err := db.RequeueDelivery(id); err != nil {
		return err
	}
	q := webhook.NewQueue(db, webhook.QueueOptions{})
	if err := q.DeliverID(ctx, id); err != nil {
		return err
	}
	row, err := db.GetDelivery(id)
	if err != nil {
		return err
	}
	if row.Error != "" {
		fmt.Printf("id=%s msg_id=%s status=%s http=%d attempts=%d error=%q\n",
			row.ID, row.MsgID, row.Status, row.HTTPCode, row.Attempts, row.Error)
		return nil
	}
	fmt.Printf("id=%s msg_id=%s status=%s http=%d attempts=%d\n",
		row.ID, row.MsgID, row.Status, row.HTTPCode, row.Attempts)
	return nil
}

func newWebhookFlushCmd() *cobra.Command {
	var wait time.Duration
	cmd := &cobra.Command{
		Use:   "flush",
		Short: "Drain due webhook deliveries from the queue",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runWebhookFlush(cmd.Context(), wait)
		},
	}
	cmd.Flags().DurationVar(&wait, "wait", 30*time.Second, "maximum time to wait for retries to drain (0 = due now only)")
	return cmd
}

func runWebhookFlush(ctx context.Context, wait time.Duration) error {
	if wait < 0 {
		return fail(2, "webhook flush: --wait must be >= 0")
	}
	cfg, err := resolveConfig()
	if err != nil {
		return err
	}
	db, err := openCmdDB(cfg)
	if err != nil {
		return err
	}
	defer closeDB(db)

	pending, err := db.CountRawURLDeliveries(store.DeliveryPending)
	if err != nil {
		return err
	}
	delivering, err := db.CountRawURLDeliveries(store.DeliveryDelivering)
	if err != nil {
		return err
	}
	if pending == 0 && delivering == 0 {
		fmt.Println("nothing due")
		return nil
	}

	q := webhook.NewQueue(db, webhook.QueueOptions{})
	if err := q.Drain(ctx, wait); err != nil {
		return err
	}
	remPending, err := db.CountRawURLDeliveries(store.DeliveryPending)
	if err != nil {
		return err
	}
	delivered, err := db.CountRawURLDeliveries(store.DeliveryDelivered)
	if err != nil {
		return err
	}
	dead, err := db.CountRawURLDeliveries(store.DeliveryDead)
	if err != nil {
		return err
	}
	fmt.Printf("delivered=%d dead=%d pending=%d\n", delivered, dead, remPending)
	return nil
}
