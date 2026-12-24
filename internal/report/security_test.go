package report

import (
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func newClient(t *testing.T) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func signInAs(t *testing.T, c *http.Client, base, user, pw string, header http.Header) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("POST", base+"/login", strings.NewReader(url.Values{"username": {user}, "password": {pw}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for k, v := range header {
		req.Header[k] = v
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp
}

func TestSessionCookieAndHeaders(t *testing.T) {
	srv, _, _ := setupServer(t)
	register(t, newClient(t), srv)
	for proto, secure := range map[string]bool{"http": false, "https": true} {
		resp := signInAs(t, newClient(t), srv.URL, "admin", "correct horse", http.Header{"X-Forwarded-Proto": {proto}})
		cs := resp.Cookies()
		if resp.StatusCode != http.StatusSeeOther || len(cs) != 1 || cs[0].Name != "wannlos_session" || cs[0].Secure != secure || !cs[0].HttpOnly {
			t.Errorf("%s: status %d, cookies %v", proto, resp.StatusCode, cs)
		}
		if resp.Header.Get("X-Frame-Options") != "DENY" || resp.Header.Get("Content-Security-Policy") != "frame-ancestors 'none'" || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: headers %v", proto, resp.Header)
		}
	}
}

func TestPasswordChangeSignsOutElsewhere(t *testing.T) {
	srv, _, _ := setupServer(t)
	here, there := newClient(t), newClient(t)
	register(t, here, srv)
	signInAs(t, there, srv.URL, "admin", "correct horse", nil)
	if code, _ := do(t, there, srv, "GET", "/profile", nil); code != 200 {
		t.Fatalf("second device before: %d", code)
	}
	code, loc := do(t, here, srv, "POST", "/profile", url.Values{"action": {"password"}, "current": {"correct horse"}, "password": {"battery staple"}, "password2": {"battery staple"}})
	if code != http.StatusSeeOther || !strings.Contains(loc, "done=") {
		t.Fatalf("change: %d %s", code, loc)
	}
	if code, _ := do(t, here, srv, "GET", "/profile", nil); code != 200 {
		t.Errorf("the device that changed it: %d", code)
	}
	if code, loc := do(t, there, srv, "GET", "/profile", nil); code != http.StatusSeeOther || loc != "/login?next=%2Fprofile" {
		t.Errorf("second device after: %d %s", code, loc)
	}
	if resp := signInAs(t, there, srv.URL, "admin", "battery staple", nil); resp.StatusCode != http.StatusSeeOther {
		t.Errorf("sign in again: %d", resp.StatusCode)
	}
}

func TestAdminResetSignsOut(t *testing.T) {
	srv, _, _ := setupServer(t)
	admin, kim := newClient(t), newClient(t)
	register(t, admin, srv)
	do(t, admin, srv, "POST", "/users", url.Values{"action": {"create"}, "username": {"kim"}, "role": {"user"}, "password": {"first password"}, "password2": {"first password"}})
	signInAs(t, kim, srv.URL, "kim", "first password", nil)
	if code, _ := do(t, kim, srv, "GET", "/profile", nil); code != 200 {
		t.Fatalf("kim before: %d", code)
	}
	do(t, admin, srv, "POST", "/users", url.Values{"action": {"password"}, "id": {"2"}, "password": {"second password"}})
	if code, _ := do(t, kim, srv, "GET", "/profile", nil); code != http.StatusSeeOther {
		t.Errorf("kim after: %d", code)
	}
	if code, _ := do(t, admin, srv, "GET", "/profile", nil); code != 200 {
		t.Errorf("admin after: %d", code)
	}
}

func TestLoginGuessLimit(t *testing.T) {
	srv, _, _ := setupServer(t)
	register(t, newClient(t), srv)
	var mu sync.Mutex
	got := map[int]int{}
	var wg sync.WaitGroup
	for i := range 30 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp := signInAs(t, newClient(t), srv.URL, "Admin", "wrong"+strconv.Itoa(i), http.Header{"X-Forwarded-For": {"203.0.113.5"}})
			mu.Lock()
			got[resp.StatusCode]++
			mu.Unlock()
		}()
	}
	wg.Wait()
	if got[http.StatusUnauthorized] != guessPerPair || got[http.StatusTooManyRequests] != 30-guessPerPair {
		t.Errorf("sent at once: %v", got)
	}
	resp := signInAs(t, newClient(t), srv.URL, "admin", "correct horse", http.Header{"X-Forwarded-For": {"203.0.113.5"}})
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") == "" {
		t.Errorf("same address: %d", resp.StatusCode)
	}
	// the first entry is whatever the browser sent, the last is the proxy's
	resp = signInAs(t, newClient(t), srv.URL, "admin", "correct horse", http.Header{"X-Forwarded-For": {"203.0.113.5, 198.51.100.7"}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Errorf("another address: %d", resp.StatusCode)
	}
}

func TestGuessLimitStartsOver(t *testing.T) {
	var g guessLimit
	now := time.Date(2026, 1, 5, 8, 0, 0, 0, time.UTC)
	keys := []guessKey{{"k", 2}}
	for range 5 { // right passwords never add up
		if _, ok := g.take(keys, now); !ok {
			t.Fatal("refused after refunds")
		}
		g.refund(keys)
	}
	g.take(keys, now)
	g.take(keys, now)
	if wait, ok := g.take(keys, now.Add(5*time.Minute)); ok || wait != 10*time.Minute {
		t.Errorf("full: %v %v", wait, ok)
	}
	if _, ok := g.take(keys, now.Add(guessWindow)); !ok {
		t.Error("still refused after the window")
	}
}
