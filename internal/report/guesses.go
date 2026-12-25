package report

import (
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Wrong passwords are counted for guessWindow. An address may get guessPerPair wrong on one account
// and guessPerAddr in all. guessPerUser caps one account over all addresses, high enough that
// someone elsewhere can't easily lock its owner out.
const (
	guessWindow  = 15 * time.Minute
	guessPerPair = 10
	guessPerAddr = 50
	guessPerUser = 100
	// also counted per window: new accounts from one address, and one account's address searches,
	// which cost the instance's API keys (typing an address takes about ten)
	signUpsPerAddr  = 10
	searchesPerUser = 300

	guessMaxKeys = 10000 // counters kept before the expired ones are swept
)

type guessKey struct {
	key string
	max int
}

type guessCount struct {
	n     int
	since time.Time
}

// guessLimit counts sign-in tries in memory; a restart forgets them.
type guessLimit struct {
	mu sync.Mutex
	m  map[string]*guessCount
}

// guessKeys are the counters one sign-in try falls under.
func guessKeys(r *http.Request, user string) []guessKey {
	addr, user := clientAddr(r), strings.ToLower(user[:min(len(user), 64)]) // no account has a longer name
	return []guessKey{{"pair:" + addr + " " + user, guessPerPair}, {"addr:" + addr, guessPerAddr}, {"user:" + user, guessPerUser}}
}

// clientAddr is the browser's address: behind a proxy the one it added last to X-Forwarded-For.
func clientAddr(r *http.Request) string {
	if xs := r.Header.Values("X-Forwarded-For"); len(xs) > 0 {
		last := xs[len(xs)-1]
		if a := net.ParseIP(strings.TrimSpace(last[strings.LastIndex(last, ",")+1:])); a != nil {
			return a.String()
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// take counts a try before the password is checked, so tries sent at once can't slip past the
// limit. When a counter is full nothing is counted, and wait says how long until it starts over.
func (g *guessLimit) take(keys []guessKey, now time.Time) (wait time.Duration, ok bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.m == nil {
		g.m = map[string]*guessCount{}
	}
	if len(g.m) > guessMaxKeys {
		for k, c := range g.m {
			if now.Sub(c.since) >= guessWindow {
				delete(g.m, k)
			}
		}
	}
	for _, k := range keys {
		if c := g.m[k.key]; c != nil && c.n >= k.max {
			if left := guessWindow - now.Sub(c.since); left > 0 {
				wait = max(wait, left)
			}
		}
	}
	if wait > 0 {
		return wait, false
	}
	for _, k := range keys {
		c := g.m[k.key]
		if c == nil || now.Sub(c.since) >= guessWindow {
			c = &guessCount{since: now}
			g.m[k.key] = c
		}
		c.n++
	}
	return 0, true
}

// waitText phrases what take returned: "12 minutes".
func waitText(wait time.Duration) string { return plural(int(wait/time.Minute)+1, "minute") }

// refund takes back a try that turned out right.
func (g *guessLimit) refund(keys []guessKey) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, k := range keys {
		if c := g.m[k.key]; c != nil && c.n > 0 {
			c.n--
		}
	}
}
