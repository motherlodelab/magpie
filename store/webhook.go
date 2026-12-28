package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Webhook delivery statuses (the CHECK list on webhook_deliveries.status).
const (
	DeliveryPending    = "pending"
	DeliveryDelivering = "delivering"
	DeliveryDelivered  = "delivered"
	DeliveryDead       = "dead"
)

// webhookTimeLayout is fixed-width UTC RFC3339 with 9 fractional digits so
// SQLite string comparisons on next_retry_at and created_at are exact across
// whole-second and sub-second timestamps while remaining valid RFC3339Nano.
const webhookTimeLayout = "2006-01-02T15:04:05.000000000Z"

// ErrNoDelivery is returned when a delivery ID does not exist; it wraps
// sql.ErrNoRows when returned from a lookup.
var ErrNoDelivery = errors.New("store: unknown delivery")

// WebhookDelivery is one durable webhook_deliveries row. Signing secrets
// are never stored here.
type WebhookDelivery struct {
	ID          string `json:"id"`
	Endpoint    string `json:"endpoint"`
	Event       string `json:"event"`
	MsgID       string `json:"msg_id"`
	Payload     string `json:"payload"`
	Status      string `json:"status"`
	HTTPCode    int    `json:"http_code"`
	LatencyMs   int64  `json:"latency_ms"`
	Error       string `json:"error,omitempty"`
	Attempts    int    `json:"attempts"`
	NextRetryAt string `json:"next_retry_at"`
	CreatedAt   string `json:"created_at"`
	FinishedAt  string `json:"finished_at,omitempty"`
}

// DeliveryOutcome holds the result of one delivery attempt recorded by
// FinishDelivery.
type DeliveryOutcome struct {
	Status      string
	HTTPCode    int
	LatencyMs   int64
	Error       string
	Attempts    int
	NextRetryAt time.Time
	FinishedAt  time.Time
}

const webhookDeliveryCols = "id, endpoint, event, msg_id, payload, status, http_code, latency_ms, error, attempts, next_retry_at, created_at, finished_at"

func formatWebhookTime(t time.Time) string {
	return t.UTC().Format(webhookTimeLayout)
}

func normalizeWebhookTime(raw string, fallback time.Time) (string, error) {
	if raw == "" {
		return formatWebhookTime(fallback), nil
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return "", err
	}
	return formatWebhookTime(t), nil
}

func nullString(s string) sql.NullString {
	if s == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: s, Valid: true}
}

func scanWebhookDelivery(sc interface{ Scan(dest ...any) error }) (WebhookDelivery, error) {
	var d WebhookDelivery
	var errText, finished sql.NullString
	if err := sc.Scan(
		&d.ID, &d.Endpoint, &d.Event, &d.MsgID, &d.Payload,
		&d.Status, &d.HTTPCode, &d.LatencyMs, &errText,
		&d.Attempts, &d.NextRetryAt, &d.CreatedAt, &finished,
	); err != nil {
		return WebhookDelivery{}, err
	}
	d.Error = errText.String
	d.FinishedAt = finished.String
	return d, nil
}

// PutDelivery inserts one webhook_deliveries row. Empty Status defaults to
// pending; empty CreatedAt / NextRetryAt default to now.
func (d *DB) PutDelivery(w WebhookDelivery) error {
	if w.ID == "" {
		return fmt.Errorf("store: put delivery: empty id")
	}
	if w.Endpoint == "" {
		return fmt.Errorf("store: put delivery: empty endpoint")
	}
	if w.Event == "" {
		return fmt.Errorf("store: put delivery: empty event")
	}
	if w.MsgID == "" {
		return fmt.Errorf("store: put delivery: empty msg_id")
	}
	if w.Status == "" {
		w.Status = DeliveryPending
	}
	now := time.Now().UTC()
	created, err := normalizeWebhookTime(w.CreatedAt, now)
	if err != nil {
		return fmt.Errorf("store: put delivery: created_at: %w", err)
	}
	nextRetry := created
	if w.NextRetryAt != "" {
		nextRetry, err = normalizeWebhookTime(w.NextRetryAt, now)
		if err != nil {
			return fmt.Errorf("store: put delivery: next_retry_at: %w", err)
		}
	}
	var finished sql.NullString
	if w.FinishedAt != "" {
		f, ferr := normalizeWebhookTime(w.FinishedAt, now)
		if ferr != nil {
			return fmt.Errorf("store: put delivery: finished_at: %w", ferr)
		}
		finished = sql.NullString{String: f, Valid: true}
	}
	_, err = d.db.Exec(
		`INSERT INTO webhook_deliveries(`+webhookDeliveryCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		w.ID, w.Endpoint, w.Event, w.MsgID, w.Payload,
		w.Status, w.HTTPCode, w.LatencyMs, nullString(w.Error),
		w.Attempts, nextRetry, created, finished,
	)
	if err != nil {
		return fmt.Errorf("store: put delivery: %w", err)
	}
	return nil
}

// GetDelivery reads one delivery row; unknown ids return ErrNoDelivery.
func (d *DB) GetDelivery(id string) (WebhookDelivery, error) {
	row, err := scanWebhookDelivery(d.db.QueryRow(`SELECT `+webhookDeliveryCols+` FROM webhook_deliveries WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return WebhookDelivery{}, fmt.Errorf("%w %q: %w", ErrNoDelivery, id, sql.ErrNoRows)
	}
	if err != nil {
		return WebhookDelivery{}, fmt.Errorf("store: get delivery: %w", err)
	}
	return row, nil
}

const rawURLEndpointClause = `(endpoint LIKE 'http://%' OR endpoint LIKE 'https://%')`

// ClaimDueDelivery atomically claims the oldest due pending row — or a
// delivering row whose lease expired — for an endpoint that does not
// already hold an active delivering lease. Returns (zero, false, nil)
// when nothing is claimable.
func (d *DB) ClaimDueDelivery(now time.Time, lease time.Duration) (WebhookDelivery, bool, error) {
	return d.claimDueDelivery(now, lease, false)
}

// ClaimDueRawURLDelivery is like ClaimDueDelivery but restricts claims to
// rows whose endpoint is a raw http:// or https:// URL. Callers without an
// endpoint-ID resolver (e.g. CLI watch / webhook flush) use this so rows
// belonging to another caller's endpoint IDs are never claimed or dead-lettered.
func (d *DB) ClaimDueRawURLDelivery(now time.Time, lease time.Duration) (WebhookDelivery, bool, error) {
	return d.claimDueDelivery(now, lease, true)
}

func (d *DB) claimDueDelivery(now time.Time, lease time.Duration, rawURLOnly bool) (WebhookDelivery, bool, error) {
	if lease <= 0 {
		lease = 2 * time.Minute
	}
	nowStr := formatWebhookTime(now)
	leaseUntil := formatWebhookTime(now.Add(lease))
	filter := ""
	if rawURLOnly {
		filter = " AND " + rawURLEndpointClause
	}
	row, err := scanWebhookDelivery(d.db.QueryRow(`
		UPDATE webhook_deliveries
		SET status = ?, next_retry_at = ?
		WHERE id = (
			SELECT id FROM webhook_deliveries
			WHERE status IN (?, ?)
			  AND next_retry_at <= ?`+filter+`
			  AND endpoint NOT IN (
				SELECT endpoint FROM webhook_deliveries
				WHERE status = ? AND next_retry_at > ?
			  )
			ORDER BY next_retry_at ASC, created_at ASC, rowid ASC
			LIMIT 1
		)
		RETURNING `+webhookDeliveryCols,
		DeliveryDelivering, leaseUntil,
		DeliveryPending, DeliveryDelivering, nowStr,
		DeliveryDelivering, nowStr,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return WebhookDelivery{}, false, nil
	}
	if err != nil {
		return WebhookDelivery{}, false, fmt.Errorf("store: claim due delivery: %w", err)
	}
	return row, true, nil
}

// ClaimDeliveryByID atomically claims one specific pending (or lease-expired
// delivering) row by id, provided no other row for the same endpoint holds
// an active delivering lease. Returns (zero, false, nil) if not claimable.
func (d *DB) ClaimDeliveryByID(id string, now time.Time, lease time.Duration) (WebhookDelivery, bool, error) {
	if lease <= 0 {
		lease = 2 * time.Minute
	}
	nowStr := formatWebhookTime(now)
	leaseUntil := formatWebhookTime(now.Add(lease))
	row, err := scanWebhookDelivery(d.db.QueryRow(`
		UPDATE webhook_deliveries
		SET status = ?, next_retry_at = ?
		WHERE id = ?
		  AND (status = ? OR (status = ? AND next_retry_at <= ?))
		  AND endpoint NOT IN (
			SELECT endpoint FROM webhook_deliveries
			WHERE status = ? AND next_retry_at > ? AND id != ?
		  )
		RETURNING `+webhookDeliveryCols,
		DeliveryDelivering, leaseUntil,
		id, DeliveryPending, DeliveryDelivering, nowStr,
		DeliveryDelivering, nowStr, id,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return WebhookDelivery{}, false, nil
	}
	if err != nil {
		return WebhookDelivery{}, false, fmt.Errorf("store: claim delivery %q: %w", id, err)
	}
	return row, true, nil
}

// FinishDelivery updates a delivery row with one attempt's outcome.
func (d *DB) FinishDelivery(id string, o DeliveryOutcome) error {
	now := time.Now().UTC()
	var finished sql.NullString
	switch o.Status {
	case DeliveryDelivered, DeliveryDead:
		f := o.FinishedAt
		if f.IsZero() {
			f = now
		}
		finished = sql.NullString{String: formatWebhookTime(f), Valid: true}
	}
	nextRetry := o.NextRetryAt
	if nextRetry.IsZero() {
		if !o.FinishedAt.IsZero() {
			nextRetry = o.FinishedAt
		} else {
			nextRetry = now
		}
	}
	res, err := d.db.Exec(
		`UPDATE webhook_deliveries
		 SET status=?, http_code=?, latency_ms=?, error=?, attempts=?, next_retry_at=?, finished_at=?
		 WHERE id=?`,
		o.Status, o.HTTPCode, o.LatencyMs, nullString(o.Error),
		o.Attempts, formatWebhookTime(nextRetry), finished, id,
	)
	if err != nil {
		return fmt.Errorf("store: finish delivery: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: finish delivery: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("%w %q", ErrNoDelivery, id)
	}
	return nil
}

// ListDeliveries lists rows newest-first, optionally filtered by endpoint
// and/or status. limit <= 0 returns all matching rows.
func (d *DB) ListDeliveries(endpoint, status string, limit int) ([]WebhookDelivery, error) {
	var where []string
	var args []any
	if endpoint != "" {
		where = append(where, "endpoint=?")
		args = append(args, endpoint)
	}
	if status != "" {
		where = append(where, "status=?")
		args = append(args, status)
	}
	q := `SELECT ` + webhookDeliveryCols + ` FROM webhook_deliveries`
	if len(where) > 0 {
		q += ` WHERE ` + strings.Join(where, " AND ")
	}
	q += ` ORDER BY created_at DESC, rowid DESC`
	if limit > 0 {
		q += fmt.Sprintf(` LIMIT %d`, limit)
	}
	rows, err := d.db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list deliveries: %w", err)
	}
	defer func() { _ = rows.Close() }() //nolint:errcheck // read-only; close error unactionable
	out := []WebhookDelivery{}
	for rows.Next() {
		w, err := scanWebhookDelivery(rows)
		if err != nil {
			return nil, fmt.Errorf("store: list deliveries: %w", err)
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// RequeueDelivery atomically resets a dead/delivered (or pending) row back
// to pending with attempts=0 and next_retry_at=now, preserving msg_id.
// Refuses rows currently in status delivering without a TOCTOU race.
func (d *DB) RequeueDelivery(id string) error {
	nowStr := formatWebhookTime(time.Now().UTC())
	res, err := d.db.Exec(
		`UPDATE webhook_deliveries
		 SET status=?, http_code=0, latency_ms=0, error=NULL, attempts=0, next_retry_at=?, finished_at=NULL
		 WHERE id=? AND status != ?`,
		DeliveryPending, nowStr, id, DeliveryDelivering,
	)
	if err != nil {
		return fmt.Errorf("store: requeue delivery %q: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: requeue delivery %q: %w", id, err)
	}
	if n > 0 {
		return nil
	}
	// 0 rows updated: distinguish unknown id from an in-flight delivery.
	row, gerr := d.GetDelivery(id)
	if gerr != nil {
		return gerr
	}
	if row.Status == DeliveryDelivering {
		return fmt.Errorf("store: requeue delivery %q: currently delivering", id)
	}
	return fmt.Errorf("%w %q", ErrNoDelivery, id)
}

// CountDeliveries counts delivery rows; status "" counts every row.
func (d *DB) CountDeliveries(status string) (int, error) {
	return d.countDeliveries(status, false)
}

// CountRawURLDeliveries counts raw http:// / https:// delivery rows.
func (d *DB) CountRawURLDeliveries(status string) (int, error) {
	return d.countDeliveries(status, true)
}

func (d *DB) countDeliveries(status string, rawURLOnly bool) (int, error) {
	var n int
	var err error
	switch {
	case status == "" && !rawURLOnly:
		err = d.db.QueryRow(`SELECT COUNT(*) FROM webhook_deliveries`).Scan(&n)
	case status == "" && rawURLOnly:
		err = d.db.QueryRow(`SELECT COUNT(*) FROM webhook_deliveries WHERE ` + rawURLEndpointClause).Scan(&n)
	case status != "" && !rawURLOnly:
		err = d.db.QueryRow(`SELECT COUNT(*) FROM webhook_deliveries WHERE status=?`, status).Scan(&n)
	default:
		err = d.db.QueryRow(`SELECT COUNT(*) FROM webhook_deliveries WHERE status=? AND `+rawURLEndpointClause, status).Scan(&n)
	}
	if err != nil {
		return 0, fmt.Errorf("store: count deliveries: %w", err)
	}
	return n, nil
}

// NextDueDeliveryAt returns the earliest next_retry_at among active
// delivering leases and claimable pending/lease-expired rows (excluding
// endpoints that already hold an active delivering lease). Returns
// (zero, false, nil) when no pending or delivering rows exist.
func (d *DB) NextDueDeliveryAt(now time.Time) (time.Time, bool, error) {
	return d.nextDueDeliveryAt(now, false)
}

// NextDueRawURLDeliveryAt is NextDueDeliveryAt restricted to raw http(s)://
// endpoints.
func (d *DB) NextDueRawURLDeliveryAt(now time.Time) (time.Time, bool, error) {
	return d.nextDueDeliveryAt(now, true)
}

func (d *DB) nextDueDeliveryAt(now time.Time, rawURLOnly bool) (time.Time, bool, error) {
	nowStr := formatWebhookTime(now)
	filter := ""
	if rawURLOnly {
		filter = " AND " + rawURLEndpointClause
	}
	var raw sql.NullString
	err := d.db.QueryRow(`
		SELECT MIN(next_retry_at) FROM webhook_deliveries
		WHERE (
			(status = ? AND next_retry_at > ?)
			OR (
				(status = ? OR (status = ? AND next_retry_at <= ?))
				AND endpoint NOT IN (
					SELECT endpoint FROM webhook_deliveries
					WHERE status = ? AND next_retry_at > ?
				)
			)
		)`+filter,
		DeliveryDelivering, nowStr,
		DeliveryPending, DeliveryDelivering, nowStr,
		DeliveryDelivering, nowStr,
	).Scan(&raw)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("store: next due delivery: %w", err)
	}
	if !raw.Valid || raw.String == "" {
		return time.Time{}, false, nil
	}
	t, err := time.Parse(time.RFC3339Nano, raw.String)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("store: next due delivery: parse %q: %w", raw.String, err)
	}
	return t, true, nil
}
