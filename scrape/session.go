package scrape

import (
	"errors"
	"fmt"

	"github.com/motherlodelab/magpie/config"
	"github.com/motherlodelab/magpie/session"
)

// resolveSession loads the saved login session for domain from the shared
// config directory and optionally bumps LastUsedAt when targetURL matches.
// Missing sessions return an actionable error wrapping session.ErrNoSession
// (exit 7) naming `magpie session ls`.
func resolveSession(domain, targetURL string) (*session.Session, error) {
	if domain == "" {
		return nil, nil
	}
	st, err := session.Open(config.DefaultConfigDir())
	if err != nil {
		return nil, fmt.Errorf("scrape: open session store: %w", err)
	}
	sess, err := st.Get(domain)
	if err != nil {
		if errors.Is(err, session.ErrNoSession) {
			return nil, fmt.Errorf("scrape: %w for %q (see `magpie session ls`)", err, domain)
		}
		return nil, fmt.Errorf("scrape: load session %q: %w", domain, err)
	}
	if targetURL != "" {
		// Best-effort LastUsedAt update when cookies apply to targetURL.
		_, _, _ = st.Attach(domain, targetURL) //nolint:errcheck // LastUsedAt bump is telemetry; sess is already loaded
	}
	return &sess, nil
}
