package scrape

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/motherlodelab/magpie/clean"
	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/store"
	"github.com/motherlodelab/magpie/webhook"
)

// ErrNotJSON marks a JSON-aware watch (--jq / --json-diff) whose target
// returned a non-JSON body (ExitCode → 8).
var ErrNotJSON = errors.New("scrape: watch: expected JSON response")

// WatchResult is one watch check. WebhookStatus: "" (not fired —
// no change or no webhook), "sent", or "failed: …".
type WatchResult struct {
	URL           string
	Changed       bool
	OldHash       string
	NewHash       string
	Diff          string
	WebhookStatus string
	CheckedAt     time.Time
	// WordsDelta is the new snapshot's word count minus the old one's
	// (strings.Fields, as DiffWords counts) — net, so a same-length rewrite
	// reads 0. LinksAdded/LinksRemoved are link targets (clean.MarkdownLinks)
	// present only in the new / only in the old snapshot, sorted. All zero
	// on the baseline and on an unchanged check.
	// ponytail: net, not gross — gross added/removed words would need
	// DiffWords to return its op counts; the upgrade path is a
	// DiffWordsStats beside it.
	WordsDelta   int
	LinksAdded   []string
	LinksRemoved []string
	// JSONDiff is populated when JQ or JSONDiff watch mode detects a
	// structural change; nil for markdown/word-diff watches.
	JSONDiff *JSONDiff
}

// CheckForChange runs one zero-LLM check: scrape the URL markdown-only,
// hash it, compare against watch's own latest snapshot (a scrape or research
// read in between is not a baseline), diff on change, ALWAYS
// store the snapshot (first run = baseline), then fire the webhook once
// on change. A webhook failure is recorded in WatchResult.WebhookStatus,
// never returned — the snapshot is already stored and a dead sink must
// not fail the check (cron re-runs are the retry). The hash covers
// markdown only: an explicit Vertical would run record-discarding
// sub-fetches per check — pass none.
func CheckForChange(ctx context.Context, d Deps, rawURL string, o Options) (WatchResult, error) {
	// Zero-LLM is enforced, not hoped for: a caller-supplied schema must
	// never turn a price watch into token spend.
	o.Schema = nil
	if o.JQ != "" || o.JSONDiff {
		return checkForJSONChange(ctx, d, rawURL, o)
	}
	res, err := runAs(ctx, d, rawURL, o, "watch")
	if err != nil {
		return WatchResult{}, err
	}
	newHash := sha256Hex(res.Markdown)
	out := WatchResult{URL: rawURL, NewHash: newHash}
	prev, ok, err := d.DB.LatestWatchSnapshot(rawURL)
	if err != nil {
		return WatchResult{}, err
	}
	if ok {
		out.OldHash = prev.ContentHash
		if prev.ContentHash != newHash {
			diff, derr := DiffWords(prev.Markdown, res.Markdown)
			if derr != nil { // QA W1: past the diff window is still a change, and the snapshot below must become the baseline
				diff = fmt.Sprintf("(changed — edit spans more than %d words, too large to diff)\n", maxDiffWindowWords)
			}
			// QA §3: a spacing-only edit (a re-flowed <pre>) words-diffs to
			// nothing — not a change, but still stored below as the baseline.
			if diff != "" {
				out.Changed = true
				out.Diff = diff
				out.WordsDelta = len(strings.Fields(res.Markdown)) - len(strings.Fields(prev.Markdown))
				out.LinksAdded, out.LinksRemoved = linkDelta(clean.MarkdownLinks(prev.Markdown), clean.MarkdownLinks(res.Markdown))
			}
		}
	}
	// CheckedAt is the stored key, so the webhook below carries it too.
	if out.CheckedAt, err = d.DB.PutSnapshot(rawURL, newHash, res.Markdown, out.Changed); err != nil {
		return WatchResult{}, err
	}
	if out.Changed && o.Webhook != "" {
		out.WebhookStatus = postWebhook(ctx, d.DB, rawURL, o.Webhook, out)
	}
	return out, nil
}

// checkForJSONChange runs the JSON-aware watch path (--jq / --json-diff):
// fetches raw response bytes (bypassing HTML->Markdown cleaning), applies
// any JQ filter, canonicalizes JSON, diffs semantically against the stored
// snapshot, stores the new canonical JSON snapshot, and fires the webhook
// once on structural change.
func checkForJSONChange(ctx context.Context, d Deps, rawURL string, o Options) (WatchResult, error) {
	if err := ValidateOptions(o); err != nil {
		return WatchResult{}, err
	}
	var filter *JSONFilter
	if o.JQ != "" {
		var err error
		filter, err = ParseJSONFilter(o.JQ)
		if err != nil {
			return WatchResult{}, &OptionsError{fmt.Sprintf("scrape: watch: %v", err)}
		}
	}
	f := d.Fetcher
	if f == nil {
		sf, err := fetch.NewStaticFetcher()
		if err != nil {
			return WatchResult{}, err
		}
		defer func() { _ = sf.Close() }() //nolint:errcheck // close unactionable
		f = sf
	}
	resp, err := f.Fetch(ctx, fetch.FetchRequest{
		URL:     rawURL,
		Lang:    o.Lang,
		Headers: o.Headers,
		Proxy:   o.Proxy,
		Timeout: o.Timeout,
	})
	if err != nil {
		return WatchResult{}, err
	}
	if resp == nil || resp.StatusCode < 200 || resp.StatusCode > 299 {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		return WatchResult{}, fmt.Errorf("scrape: watch: GET %s: HTTP %d", rawURL, status)
	}
	var val any
	if err := json.Unmarshal(resp.HTML, &val); err != nil {
		return WatchResult{}, fmt.Errorf("%w for --jq/--json-diff: %v", ErrNotJSON, err)
	}
	if filter != nil {
		val, err = filter.Eval(val)
		if err != nil {
			return WatchResult{}, fmt.Errorf("scrape: watch: jq eval: %w", err)
		}
	}
	canonical, err := CanonicalJSON(val)
	if err != nil {
		return WatchResult{}, fmt.Errorf("scrape: watch: canonicalize json: %w", err)
	}
	newHash := sha256Hex(canonical)
	out := WatchResult{URL: rawURL, NewHash: newHash}
	prev, ok, err := d.DB.LatestWatchSnapshot(rawURL)
	if err != nil {
		return WatchResult{}, err
	}
	if ok {
		out.OldHash = prev.ContentHash
		if prev.ContentHash != newHash {
			jd, derr := DiffJSON(prev.Markdown, canonical)
			if derr != nil {
				// Previous snapshot might not be JSON (e.g. switching modes); treat as changed.
				out.Changed = true
				out.Diff = "(changed — previous snapshot was not JSON)\n"
			} else if !jd.Empty() {
				out.Changed = true
				out.JSONDiff = jd
				out.Diff = jd.Summary
			}
		}
	}
	if out.CheckedAt, err = d.DB.PutSnapshot(rawURL, newHash, canonical, out.Changed); err != nil {
		return WatchResult{}, err
	}
	if out.Changed && o.Webhook != "" {
		out.WebhookStatus = postWebhook(ctx, d.DB, rawURL, o.Webhook, out)
	}
	return out, nil
}

// linkDelta returns targets only in cur (added) and only in prev (removed),
// sorted. Inputs are already deduped by MarkdownLinks.
func linkDelta(prev, cur []string) (added, removed []string) {
	p, c := make(map[string]bool, len(prev)), make(map[string]bool, len(cur))
	for _, u := range prev {
		p[u] = true
	}
	for _, u := range cur {
		c[u] = true
		if !p[u] {
			added = append(added, u)
		}
	}
	for _, u := range prev {
		if !c[u] {
			removed = append(removed, u)
		}
	}
	slices.Sort(added)
	slices.Sort(removed)
	return added, removed
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

type webhookPayload struct {
	URL     string `json:"url"`
	Changed bool   `json:"changed"`
	OldHash string `json:"old_hash"`
	NewHash string `json:"new_hash"`
	Diff    string `json:"diff"`
}

// postWebhook fires the change notification inline once (CLI contract:
// exactly once, unsigned; cron re-runs or `magpie webhook flush` retry)
// and persists the delivery row in webhook_deliveries. The message id
// derives from the new content hash, so a replay of the same change
// carries the exact same webhook-id.
func postWebhook(ctx context.Context, db *store.DB, rawURL, webhookURL string, res WatchResult) string {
	body, err := json.Marshal(webhookPayload{
		URL: rawURL, Changed: res.Changed,
		OldHash: res.OldHash, NewHash: res.NewHash, Diff: res.Diff,
	})
	if err != nil {
		return "failed: " + err.Error()
	}
	msgID := "msg_" + res.NewHash[:24]
	if db != nil {
		q := webhook.NewQueue(db, webhook.QueueOptions{})
		if deliveryID, qerr := q.Enqueue(ctx, webhook.Delivery{
			Endpoint: webhookURL,
			Event:    "watch.changed",
			MsgID:    msgID,
			Payload:  body,
		}); qerr == nil && deliveryID != "" {
			if derr := q.DeliverID(ctx, deliveryID); derr == nil {
				if row, gerr := db.GetDelivery(deliveryID); gerr == nil {
					if row.Status == store.DeliveryDelivered {
						return "sent"
					}
					if row.Error != "" {
						return "failed: " + row.Error
					}
					return "failed: " + row.Status
				}
			}
			// If DeliverID could not claim (a sibling drainer already claimed
			// this row), treat it as queued rather than sending a duplicate.
			return "queued"
		}
	}
	r := webhook.Send(ctx, webhookURL, "", msgID, body, webhook.Options{Tries: 1}) // CLI contract: exactly once, unsigned
	if r.Err != nil {
		return "failed: " + r.Err.Error()
	}
	return "sent"
}
