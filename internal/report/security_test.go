package report

import (
	"bytes"
	"context"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/samumatic/wannlos/internal/config"
	"github.com/samumatic/wannlos/internal/provider"
	"github.com/samumatic/wannlos/internal/store"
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
		if resp.Header.Get("X-Frame-Options") != "DENY" || !strings.Contains(resp.Header.Get("Content-Security-Policy"), "frame-ancestors 'none'") || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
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

func get(t *testing.T, c *http.Client, url string) (*http.Response, string) {
	t.Helper()
	resp, err := c.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func TestPagesRunOnlyTheirOwnScripts(t *testing.T) {
	srv, _, _ := setupServer(t)
	c := newClient(t)
	register(t, c, srv)
	seen := map[string]bool{}
	for _, path := range []string{"/profile", "/profile", "/settings", "/users", "/roadworks", "/trips", "/commute", "/setup"} {
		resp, body := get(t, c, srv.URL+path)
		m := regexp.MustCompile(`'nonce-(\w+)'`).FindStringSubmatch(resp.Header.Get("Content-Security-Policy"))
		if resp.StatusCode != 200 || m == nil || seen[m[1]] {
			t.Fatalf("%s: %d, nonce %v (each answer needs its own)", path, resp.StatusCode, m)
		}
		seen[m[1]] = true
		if n := strings.Count(body, "<script"); n == 0 || n != strings.Count(body, `<script nonce="`+m[1]+`"`) || strings.Contains(body, nonceMark) {
			t.Errorf("%s: %d scripts, not all marked", path, n)
		}
	}
}

func TestRequestBodyIsCapped(t *testing.T) {
	srv, _, _ := setupServer(t)
	register(t, newClient(t), srv)
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	mw.WriteField("username", "admin")
	fw, _ := mw.CreateFormFile("f", "x")
	fw.Write(make([]byte, 2*maxBody))
	mw.WriteField("password", "correct horse")
	mw.Close()
	resp, err := newClient(t).Post(srv.URL+"/login", mw.FormDataContentType(), &b)
	if err == nil {
		resp.Body.Close()
		if resp.StatusCode == http.StatusSeeOther {
			t.Error("read past the cap")
		}
	}
}

func TestDeletedAccountsSessionStaysOut(t *testing.T) {
	srv, _, _ := setupServer(t)
	admin, kim := newClient(t), newClient(t)
	register(t, admin, srv)
	create := func(name string) {
		do(t, admin, srv, "POST", "/users", url.Values{"action": {"create"}, "username": {name}, "role": {"admin"}, "password": {"first password"}, "password2": {"first password"}})
	}
	create("kim")
	signInAs(t, kim, srv.URL, "kim", "first password", nil)
	do(t, admin, srv, "POST", "/users", url.Values{"action": {"delete"}, "id": {"2"}})
	create("lee") // gets kim's old id
	if code, _ := do(t, kim, srv, "GET", "/users", nil); code != http.StatusSeeOther {
		t.Errorf("kim's old session opens lee's account: %d", code)
	}
}

func TestSessionTokenIsStoredHashed(t *testing.T) {
	srv, _, st := setupServer(t)
	c := newClient(t)
	register(t, c, srv)
	u, _ := url.Parse(srv.URL)
	var n int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM sessions WHERE token=?`, c.Jar.Cookies(u)[0].Value).Scan(&n); err != nil || n != 0 {
		t.Errorf("token found in the database: %d %v", n, err)
	}
}

func TestCurrentPasswordGuessLimit(t *testing.T) {
	srv, _, _ := setupServer(t)
	c := newClient(t)
	register(t, c, srv)
	change := func(cur string) string {
		_, body := do(t, c, srv, "POST", "/profile", url.Values{"action": {"password"}, "current": {cur}, "password": {"battery staple"}, "password2": {"battery staple"}})
		return body
	}
	for range guessPerPair {
		if !strings.Contains(change("wrong"), "current password is wrong") {
			t.Fatal("wrong password not refused")
		}
	}
	if !strings.Contains(change("correct horse"), "Too many wrong passwords") {
		t.Error("guessing goes on")
	}
}

func TestSignUpLimit(t *testing.T) {
	srv, live, _ := setupServer(t)
	register(t, newClient(t), srv)
	cfg := *live.Get()
	cfg.SignUp = true
	live.Set(&cfg)
	last := 0
	for i := range signUpsPerAddr {
		last, _ = do(t, newClient(t), srv, "POST", "/register", url.Values{"username": {"u" + strconv.Itoa(i)}, "password": {"first password"}, "password2": {"first password"}})
	}
	if last != http.StatusTooManyRequests { // the admin's own sign-up counted too
		t.Errorf("sign-up %d: %d", signUpsPerAddr, last)
	}
}

func TestAddressSearchLimit(t *testing.T) {
	s := &Server{Live: config.NewLive(&config.Config{}), Searchers: func(*config.Config) []provider.Searcher { return []provider.Searcher{oneHit{}} }}
	r := withUser(httptest.NewRequest("GET", "/settings/search", nil), store.User{ID: 7})
	for range searchesPerUser {
		if _, err := searchAll(r.Context(), s.userSearchers(r), "Main St", 1); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := searchAll(r.Context(), s.userSearchers(r), "Main St", 1); err == nil {
		t.Error("no limit")
	}
	other := withUser(httptest.NewRequest("GET", "/settings/search", nil), store.User{ID: 8})
	if _, err := searchAll(other.Context(), s.userSearchers(other), "Main St", 1); err != nil {
		t.Errorf("someone else: %v", err)
	}
}

type oneHit struct{}

func (oneHit) Name() string { return "tomtom" }
func (oneHit) Search(context.Context, string, int) ([]provider.Place, error) {
	return []provider.Place{{Label: "Main St"}}, nil
}

func TestAllowListEmailIsNotAUserName(t *testing.T) {
	for _, c := range []struct {
		claims oidcClaims
		want   bool
	}{
		{oidcClaims{Email: "kim@example.com"}, true},
		{oidcClaims{Email: "lee@example.com", PreferredUsername: "kim@example.com"}, false},
		{oidcClaims{PreferredUsername: "kim@example.com"}, true}, // a provider that sends no email
		{oidcClaims{Email: "lee@example.com", PreferredUsername: "sam"}, true},
	} {
		if got := allowed("kim@example.com, sam", c.claims); got != c.want {
			t.Errorf("%+v: %v", c.claims, got)
		}
	}
}
