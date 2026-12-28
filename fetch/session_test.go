package fetch_test

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/motherlodelab/magpie/fetch"
	"github.com/motherlodelab/magpie/session"
)

func TestAttach_HostScoped(t *testing.T) {
	t.Parallel()

	var (
		mu       sync.Mutex
		cookiesA []string
		uaA      []string
		cookiesB []string
	)

	// Server B runs on a distinct loopback IP (127.0.0.2) so host-scoping
	// sees two completely different hosts while staying 100% hermetic.
	lnB, err := net.Listen("tcp4", "127.0.0.2:0")
	if err != nil {
		t.Skipf("cannot listen on 127.0.0.2: %v", err)
	}
	srvB := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		cookiesB = append(cookiesB, r.Header.Get("Cookie"))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html><body><p>target B</p></body></html>")) //nolint:errcheck // test server
	}))
	srvB.Listener = lnB
	srvB.Start()
	t.Cleanup(srvB.Close)

	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		cookiesA = append(cookiesA, r.Header.Get("Cookie"))
		uaA = append(uaA, r.Header.Get("User-Agent"))
		mu.Unlock()
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, srvB.URL+"/landed", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html><body><p>target A</p></body></html>")) //nolint:errcheck // test server
	}))
	t.Cleanup(srvA.Close)

	sess := &session.Session{
		Domain: "127.0.0.1",
		Cookies: []session.Cookie{
			{
				Name:    "sid",
				Value:   "FETCH_SENTINEL_9911",
				Domain:  "127.0.0.1",
				Path:    "/",
				Expires: time.Now().Add(time.Hour),
			},
			{
				Name:    "expired",
				Value:   "EXPIRED_NEVER_SEND",
				Domain:  "127.0.0.1",
				Path:    "/",
				Expires: time.Now().Add(-time.Minute),
			},
		},
		UserAgent:  "CapturedSessionUA/3.0",
		CapturedAt: time.Now(),
	}

	f, err := fetch.NewStaticFetcherWithOptions(fetch.SSRFOptions{AllowPrivate: true})
	if err != nil {
		t.Fatalf("NewStaticFetcherWithOptions: %v", err)
	}
	t.Cleanup(func() { _ = f.Close() }) //nolint:errcheck // test cleanup

	// 1. Matching host (127.0.0.1): sentinel cookie + capture UA ride the request.
	if _, err := f.Fetch(t.Context(), fetch.FetchRequest{URL: srvA.URL + "/ok", Session: sess}); err != nil {
		t.Fatalf("Fetch A: %v", err)
	}
	mu.Lock()
	if len(cookiesA) != 1 || cookiesA[0] != "sid=FETCH_SENTINEL_9911" {
		t.Errorf("server A Cookie = %v, want [sid=FETCH_SENTINEL_9911]", cookiesA)
	}
	if len(uaA) != 1 || uaA[0] != "CapturedSessionUA/3.0" {
		t.Errorf("server A User-Agent = %v, want [CapturedSessionUA/3.0]", uaA)
	}
	mu.Unlock()

	// 2. Direct request to a different host (127.0.0.2) with the same session: ZERO cookies.
	if _, err := f.Fetch(t.Context(), fetch.FetchRequest{URL: srvB.URL + "/direct", Session: sess}); err != nil {
		t.Fatalf("Fetch B: %v", err)
	}
	mu.Lock()
	if len(cookiesB) != 1 || cookiesB[0] != "" {
		t.Errorf("server B direct Cookie = %v, want empty (cross-host leak!)", cookiesB)
	}
	mu.Unlock()

	// 3. Redirect from matching host A -> non-matching host B: A receives cookie, B receives ZERO cookies.
	if _, err := f.Fetch(t.Context(), fetch.FetchRequest{URL: srvA.URL + "/redirect", Session: sess}); err != nil {
		t.Fatalf("Fetch redirect: %v", err)
	}
	mu.Lock()
	if len(cookiesA) != 2 || cookiesA[1] != "sid=FETCH_SENTINEL_9911" {
		t.Errorf("server A redirect hop Cookie = %v, want second entry sid=FETCH_SENTINEL_9911", cookiesA)
	}
	if len(cookiesB) != 2 || strings.Contains(cookiesB[1], "FETCH_SENTINEL_9911") || cookiesB[1] != "" {
		t.Errorf("server B after redirect Cookie = %v, want empty (redirect leaked session cookie!)", cookiesB)
	}
	mu.Unlock()

	// 4. Explicit FetchRequest.Cookies wins over Session.
	if _, err := f.Fetch(t.Context(), fetch.FetchRequest{URL: srvA.URL + "/override", Cookies: "explicit=1", Session: sess}); err != nil {
		t.Fatalf("Fetch override: %v", err)
	}
	mu.Lock()
	if len(cookiesA) != 3 || cookiesA[2] != "explicit=1" {
		t.Errorf("server A override Cookie = %v, want explicit=1", cookiesA)
	}
	mu.Unlock()
}
