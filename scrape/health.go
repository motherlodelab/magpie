package scrape

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/motherlodelab/magpie/selector"
	"github.com/motherlodelab/magpie/store"
)

const (
	// HealthStatusDegraded indicates critical drift, low success rate, or a challenge spike.
	HealthStatusDegraded = "degraded"
	// HealthStatusDriftWarn indicates rising selector drift, elevated cache misses, or emerging challenges.
	HealthStatusDriftWarn = "drift-warn"
	// HealthStatusHealthy indicates nominal per-domain health.
	HealthStatusHealthy = "healthy"
)

// DomainHealthReport combines run_history window stats with cached selector
// null-rate drift for one domain.
type DomainHealthReport struct {
	Domain             string                   `json:"domain"`
	Status             string                   `json:"status"`
	Runs               int                      `json:"runs"`
	RunsOK             int                      `json:"runs_ok"`
	RunsErr            int                      `json:"runs_err"`
	SuccessRate        float64                  `json:"success_rate"`
	PagesOK            int                      `json:"pages_ok"`
	PagesErr           int                      `json:"pages_err"`
	CacheHits          int                      `json:"cache_hits"`
	CacheMisses        int                      `json:"cache_misses"`
	CacheMissRate      float64                  `json:"cache_miss_rate"`
	CacheHeals         int                      `json:"cache_heals"`
	Challenges         int                      `json:"challenges"`
	PriorChallenges    int                      `json:"prior_challenges"`
	ChallengeSpike     bool                     `json:"challenge_spike"`
	HasCachedSelectors bool                     `json:"has_cached_selectors"`
	MaxNullRate        float64                  `json:"max_null_rate"`
	WarningFields      []selector.DriftingField `json:"warning_fields"`
	DriftingFields     []selector.DriftingField `json:"drifting_fields"`
	LastRunAt          string                   `json:"last_run_at,omitempty"`
}

// DomainHealth computes per-domain health reports by composing store.DomainRunHealth
// and selector.InspectDrift. When projectID is non-empty, only domains with runs
// in that project are returned so cached selectors from other projects never leak.
func DomainHealth(db *store.DB, now time.Time, window time.Duration, projectID string) ([]DomainHealthReport, error) {
	if db == nil {
		return nil, fmt.Errorf("scrape: nil DB")
	}
	if window <= 0 {
		window = 7 * 24 * time.Hour
	}

	runRows, err := db.DomainRunHealth(now, window, projectID)
	if err != nil {
		return nil, fmt.Errorf("scrape: domain health: %w", err)
	}
	selEntries, err := db.ListSelectors("")
	if err != nil {
		return nil, fmt.Errorf("scrape: domain health: %w", err)
	}

	docsByDomain := map[string][]selector.SelectorDoc{}
	for _, entry := range selEntries {
		dom := strings.ToLower(strings.TrimSpace(entry.Domain))
		if dom == "" {
			continue
		}
		var doc selector.SelectorDoc
		if jerr := json.Unmarshal([]byte(entry.FieldsJSON), &doc); jerr != nil {
			continue
		}
		if doc.SchemaHash == "" {
			doc.SchemaHash = entry.SchemaHash
		}
		if doc.Domain == "" {
			doc.Domain = dom
		}
		docsByDomain[dom] = append(docsByDomain[dom], doc)
	}

	byDomain := map[string]*DomainHealthReport{}
	for _, rr := range runRows {
		dom := strings.ToLower(strings.TrimSpace(rr.Domain))
		if dom == "" {
			continue
		}
		rep := &DomainHealthReport{
			Domain:          dom,
			Runs:            rr.Runs,
			RunsOK:          rr.RunsOK,
			RunsErr:         rr.RunsErr,
			PagesOK:         rr.PagesOK,
			PagesErr:        rr.PagesErr,
			CacheHits:       rr.CacheHits,
			CacheMisses:     rr.CacheMisses,
			CacheHeals:      rr.CacheHeals,
			Challenges:      rr.Challenges,
			PriorChallenges: rr.PriorChallenges,
			LastRunAt:       rr.LastRunAt,
		}
		byDomain[dom] = rep
	}

	// Only on "All Projects" (projectID == "") include cached-selector domains
	// that had zero runs in the window so stale/drifting caches remain visible.
	if projectID == "" {
		for dom := range docsByDomain {
			if _, exists := byDomain[dom]; !exists {
				byDomain[dom] = &DomainHealthReport{Domain: dom}
			}
		}
	}

	out := make([]DomainHealthReport, 0, len(byDomain))
	for dom, rep := range byDomain {
		if rep.Runs > 0 {
			rep.SuccessRate = float64(rep.RunsOK) / float64(rep.Runs)
		} else {
			rep.SuccessRate = 1.0
		}
		if totalCache := rep.CacheHits + rep.CacheMisses; totalCache > 0 {
			rep.CacheMissRate = float64(rep.CacheMisses) / float64(totalCache)
		}
		rep.ChallengeSpike = rep.Challenges >= 3 && (rep.PriorChallenges == 0 || rep.Challenges >= rep.PriorChallenges*2)

		docs := docsByDomain[dom]
		rep.HasCachedSelectors = len(docs) > 0
		drift := selector.InspectDrift(docs, selector.DriftWarnThreshold, selector.DriftCriticalThreshold)
		rep.MaxNullRate = drift.MaxNullRate
		rep.WarningFields = drift.WarningFields
		rep.DriftingFields = drift.DriftingFields

		rep.Status = classifyDomainHealth(rep)
		out = append(out, *rep)
	}

	sort.Slice(out, func(i, j int) bool {
		ri, rj := healthSeverityRank(out[i].Status), healthSeverityRank(out[j].Status)
		if ri != rj {
			return ri < rj
		}
		if out[i].MaxNullRate != out[j].MaxNullRate {
			return out[i].MaxNullRate > out[j].MaxNullRate
		}
		if out[i].Challenges != out[j].Challenges {
			return out[i].Challenges > out[j].Challenges
		}
		return out[i].Domain < out[j].Domain
	})
	return out, nil
}

func classifyDomainHealth(r *DomainHealthReport) string {
	switch {
	case len(r.DriftingFields) > 0:
		return HealthStatusDegraded
	case r.Runs >= 3 && r.SuccessRate < 0.70:
		return HealthStatusDegraded
	case r.ChallengeSpike:
		return HealthStatusDegraded
	case len(r.WarningFields) > 0:
		return HealthStatusDriftWarn
	case r.Runs >= 3 && r.SuccessRate < 0.90:
		return HealthStatusDriftWarn
	case r.HasCachedSelectors && r.CacheMisses >= 2 && r.CacheMissRate >= 0.25:
		return HealthStatusDriftWarn
	case r.Challenges > 0:
		return HealthStatusDriftWarn
	default:
		return HealthStatusHealthy
	}
}

func healthSeverityRank(status string) int {
	switch status {
	case HealthStatusDegraded:
		return 0
	case HealthStatusDriftWarn:
		return 1
	default:
		return 2
	}
}
