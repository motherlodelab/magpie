package webhook

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/motherlodelab/magpie/store"
)

const (
	defaultMaxAttempts = 4
	defaultBackoff     = 2 * time.Second
	defaultLease       = 2 * time.Minute
	maxRetryInterval   = 30 * time.Second
	maxQueueWorkers    = 8
)

// QueueOptions configures a durable SQLite webhook Queue. Zero values use
// defaults (MaxAttempts 4, Backoff 2s, Lease 2m, time.Now, unsigned raw URLs).
type QueueOptions struct {
	MaxAttempts int
	Backoff     time.Duration
	Lease       time.Duration
	Now         func() time.Time
	Resolve     func(endpoint string) (url, secret string, err error)
}

// Delivery is one message submitted to Queue.Enqueue.
type Delivery struct {
	ID       string // optional; auto-generated when empty
	Endpoint string // endpoint ID (with Resolve) or raw unsigned URL (when Resolve == nil)
	Event    string // event type, e.g. "watch.changed"
	MsgID    string // optional; auto-generated "msg_<24 hex>" when empty
	Payload  []byte // JSON payload (must never contain secrets)
}

// Queue drains durable webhook_deliveries rows stored in SQLite, preserving
// per-endpoint delivery order while interleaving distinct endpoints.
type Queue struct {
	db          *store.DB
	maxAttempts int
	backoff     time.Duration
	lease       time.Duration
	nowFn       func() time.Time
	resolve     func(endpoint string) (url, secret string, err error)
	wake        chan struct{}
}

// NewQueue constructs a durable webhook Queue backed by db.
func NewQueue(db *store.DB, o QueueOptions) *Queue {
	maxAttempts := o.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = defaultMaxAttempts
	}
	backoff := o.Backoff
	if backoff <= 0 {
		backoff = defaultBackoff
	}
	if backoff > maxRetryInterval {
		backoff = maxRetryInterval
	}
	lease := o.Lease
	if lease <= 0 {
		lease = defaultLease
	}
	nowFn := o.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &Queue{
		db:          db,
		maxAttempts: maxAttempts,
		backoff:     backoff,
		lease:       lease,
		nowFn:       nowFn,
		resolve:     o.Resolve,
		wake:        make(chan struct{}, 1),
	}
}

func (q *Queue) now() time.Time { return q.nowFn().UTC() }

func (q *Queue) signalWake() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// Enqueue writes a pending webhook delivery to SQLite before any attempt
// (write-ahead) and returns its durable delivery ID.
func (q *Queue) Enqueue(ctx context.Context, d Delivery) (string, error) {
	if q == nil || q.db == nil {
		return "", errors.New("webhook: queue store is nil")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if d.Endpoint == "" {
		return "", errors.New("webhook: empty endpoint")
	}
	if d.Event == "" {
		return "", errors.New("webhook: empty event")
	}
	if len(d.Payload) == 0 {
		return "", errors.New("webhook: empty payload")
	}
	id := d.ID
	if id == "" {
		h, err := randHex(12)
		if err != nil {
			return "", err
		}
		id = "whd_" + h
	}
	msgID := d.MsgID
	if msgID == "" {
		h, err := randHex(12)
		if err != nil {
			return "", err
		}
		msgID = "msg_" + h
	}
	ts := q.now().Format(time.RFC3339Nano)
	err := q.db.PutDelivery(store.WebhookDelivery{
		ID:          id,
		Endpoint:    d.Endpoint,
		Event:       d.Event,
		MsgID:       msgID,
		Payload:     string(d.Payload),
		Status:      store.DeliveryPending,
		CreatedAt:   ts,
		NextRetryAt: ts,
	})
	if err != nil {
		return "", err
	}
	q.signalWake()
	return id, nil
}

// Run continuously drains due deliveries until ctx is cancelled, then waits
// for all in-flight attempts to finish before returning.
func (q *Queue) Run(ctx context.Context) error {
	if q == nil || q.db == nil {
		return errors.New("webhook: queue store is nil")
	}
	return q.loop(ctx, false)
}

// Drain delivers due rows and returns once the queue is empty or maxWait
// elapses. When maxWait <= 0, Drain completes all currently due rows
// (including rows unlocked on the same endpoint as earlier rows finish)
// without waiting for future retry backoffs.
func (q *Queue) Drain(ctx context.Context, maxWait time.Duration) error {
	if q == nil || q.db == nil {
		return errors.New("webhook: queue store is nil")
	}
	if maxWait <= 0 {
		return q.drainNow(ctx)
	}
	drainCtx, cancel := context.WithTimeout(ctx, maxWait)
	defer cancel()
	err := q.loop(drainCtx, true)
	if err != nil && ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
		return nil
	}
	return err
}

// DeliverID claims one specific pending delivery by id and performs a single
// delivery attempt, updating its row in SQLite.
func (q *Queue) DeliverID(ctx context.Context, id string) error {
	if q == nil || q.db == nil {
		return errors.New("webhook: queue store is nil")
	}
	row, ok, err := q.db.ClaimDeliveryByID(id, q.now(), q.lease)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("webhook: delivery %q is not claimable", id)
	}
	q.deliverOne(ctx, row)
	return nil
}

func (q *Queue) claimDue() (store.WebhookDelivery, bool, error) {
	if q.resolve == nil {
		return q.db.ClaimDueRawURLDelivery(q.now(), q.lease)
	}
	return q.db.ClaimDueDelivery(q.now(), q.lease)
}

func (q *Queue) nextDueAt() (time.Time, bool, error) {
	if q.resolve == nil {
		return q.db.NextDueRawURLDeliveryAt(q.now())
	}
	return q.db.NextDueDeliveryAt(q.now())
}

func (q *Queue) countStatus(status string) (int, error) {
	if q.resolve == nil {
		return q.db.CountRawURLDeliveries(status)
	}
	return q.db.CountDeliveries(status)
}

// drainNow drains all currently due rows (next_retry_at <= now) without
// waiting for future backoffs.
func (q *Queue) drainNow(ctx context.Context) error {
	var wg sync.WaitGroup
	var active atomic.Int32
	sem := make(chan struct{}, maxQueueWorkers)
	done := make(chan struct{}, 1)

	for ctx.Err() == nil {
		claimedAny := false
		for ctx.Err() == nil {
			select {
			case sem <- struct{}{}:
			default:
				// Worker pool full; wait for one worker to complete.
				goto waitActive
			}
			row, ok, err := q.claimDue()
			if err != nil {
				<-sem
				wg.Wait()
				return err
			}
			if !ok {
				<-sem
				break
			}
			claimedAny = true
			active.Add(1)
			wg.Add(1)
			go func(r store.WebhookDelivery) {
				defer func() {
					<-sem
					active.Add(-1)
					select {
					case done <- struct{}{}:
					default:
					}
					wg.Done()
				}()
				q.deliverOne(ctx, r)
			}(row)
		}
	waitActive:
		if active.Load() == 0 && !claimedAny {
			break
		}
		if active.Load() > 0 {
			select {
			case <-ctx.Done():
			case <-done:
			}
		}
	}
	wg.Wait()
	return ctx.Err()
}

// loop drives both Run (stopWhenIdle=false) and bounded Drain (stopWhenIdle=true).
func (q *Queue) loop(ctx context.Context, stopWhenIdle bool) error {
	var wg sync.WaitGroup
	var active atomic.Int32
	sem := make(chan struct{}, maxQueueWorkers)
	done := make(chan struct{}, 1)

	for ctx.Err() == nil {
		claimedAny := false
		for ctx.Err() == nil {
			select {
			case sem <- struct{}{}:
			default:
				goto waitNext
			}
			row, ok, err := q.claimDue()
			if err != nil {
				<-sem
				wg.Wait()
				return err
			}
			if !ok {
				<-sem
				break
			}
			claimedAny = true
			active.Add(1)
			wg.Add(1)
			go func(r store.WebhookDelivery) {
				defer func() {
					<-sem
					active.Add(-1)
					select {
					case done <- struct{}{}:
					default:
					}
					wg.Done()
				}()
				q.deliverOne(ctx, r)
			}(row)
		}

	waitNext:
		if stopWhenIdle && active.Load() == 0 {
			pending, err := q.countStatus(store.DeliveryPending)
			if err != nil {
				wg.Wait()
				return err
			}
			delivering, err := q.countStatus(store.DeliveryDelivering)
			if err != nil {
				wg.Wait()
				return err
			}
			if pending == 0 && delivering == 0 {
				wg.Wait()
				return nil
			}
		}

		nextAt, hasNext, err := q.nextDueAt()
		if err != nil {
			wg.Wait()
			return err
		}
		if !hasNext {
			select {
			case <-ctx.Done():
			case <-done:
			case <-q.wake:
			}
			continue
		}
		delay := nextAt.Sub(q.now())
		if delay <= 0 {
			if active.Load() >= maxQueueWorkers {
				select {
				case <-ctx.Done():
				case <-done:
				}
				continue
			}
			if !claimedAny {
				// Nothing was claimable despite a past next_retry_at (e.g. a
				// sibling lease racing); pause briefly instead of spinning CPU.
				delay = min(50*time.Millisecond, q.backoff)
			} else {
				continue
			}
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
		case <-done:
		case <-q.wake:
		case <-timer.C:
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
	}

	wg.Wait()
	if stopWhenIdle {
		return ctx.Err()
	}
	return nil
}

func (q *Queue) deliverOne(ctx context.Context, row store.WebhookDelivery) {
	rawURL := row.Endpoint
	var secret string
	if q.resolve != nil {
		var err error
		rawURL, secret, err = q.resolve(row.Endpoint)
		if err != nil {
			if ctx.Err() != nil {
				_ = q.db.FinishDelivery(row.ID, store.DeliveryOutcome{ //nolint:errcheck // best-effort rollback on shutdown
					Status:      store.DeliveryPending,
					Attempts:    row.Attempts,
					NextRetryAt: q.now(),
				})
				return
			}
			_ = q.db.FinishDelivery(row.ID, store.DeliveryOutcome{ //nolint:errcheck // best-effort dead-letter record
				Status:     store.DeliveryDead,
				Error:      err.Error(),
				Attempts:   row.Attempts,
				FinishedAt: q.now(),
			})
			return
		}
	}
	if rawURL == "" {
		_ = q.db.FinishDelivery(row.ID, store.DeliveryOutcome{ //nolint:errcheck // best-effort dead-letter record
			Status:     store.DeliveryDead,
			Error:      "webhook: empty URL",
			Attempts:   row.Attempts,
			FinishedAt: q.now(),
		})
		return
	}

	res := Send(ctx, rawURL, secret, row.MsgID, []byte(row.Payload), Options{Tries: 1})
	now := q.now()
	if res.Err == nil {
		attempts := row.Attempts + max(res.Attempts, 1)
		_ = q.db.FinishDelivery(row.ID, store.DeliveryOutcome{ //nolint:errcheck // delivery succeeded; store update best-effort
			Status:     store.DeliveryDelivered,
			HTTPCode:   res.Status,
			LatencyMs:  res.Latency.Milliseconds(),
			Attempts:   attempts,
			FinishedAt: now,
		})
		return
	}
	if res.Status == 0 && ctx.Err() != nil {
		_ = q.db.FinishDelivery(row.ID, store.DeliveryOutcome{ //nolint:errcheck // best-effort rollback on cancel
			Status:      store.DeliveryPending,
			Attempts:    row.Attempts,
			NextRetryAt: now,
		})
		return
	}

	attempts := row.Attempts + max(res.Attempts, 1)
	if IsRetryable(res) && attempts < q.maxAttempts {
		_ = q.db.FinishDelivery(row.ID, store.DeliveryOutcome{ //nolint:errcheck // best-effort retry schedule
			Status:      store.DeliveryPending,
			HTTPCode:    res.Status,
			LatencyMs:   res.Latency.Milliseconds(),
			Error:       res.Err.Error(),
			Attempts:    attempts,
			NextRetryAt: now.Add(q.retryDelay(attempts)),
		})
		return
	}
	_ = q.db.FinishDelivery(row.ID, store.DeliveryOutcome{ //nolint:errcheck // best-effort dead-letter record
		Status:     store.DeliveryDead,
		HTTPCode:   res.Status,
		LatencyMs:  res.Latency.Milliseconds(),
		Error:      res.Err.Error(),
		Attempts:   attempts,
		FinishedAt: now,
	})
}

// IsRetryable reports whether a failed single-attempt Send result should be
// retried (transport error, HTTP 408, 429, or 5xx). Non-retryable 3xx/4xx,
// malformed secrets (Attempts == 0), and invalid URLs return false.
func IsRetryable(r Result) bool {
	if r.Err == nil {
		return false
	}
	if r.Status == 408 || r.Status == 429 || r.Status/100 == 5 {
		return true
	}
	if r.Status == 0 && r.Attempts > 0 && r.Err.Error() != "webhook: invalid URL" {
		return true
	}
	return false
}

// retryDelay returns the exponential backoff after attempt n (1-indexed),
// matching Send's ×3 progression capped at 30s.
func (q *Queue) retryDelay(attempt int) time.Duration {
	d := q.backoff
	for i := 1; i < attempt; i++ {
		if d >= maxRetryInterval/3 {
			return maxRetryInterval
		}
		d *= 3
	}
	if d > maxRetryInterval {
		return maxRetryInterval
	}
	return d
}

func randHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("webhook: random id: %w", err)
	}
	return hex.EncodeToString(b), nil
}
