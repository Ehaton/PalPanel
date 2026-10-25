package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"testing/fstest"

	"repo.beanlab.tech/cfiaschetti/palpanel/internal/config"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/jobs"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/maint"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/mods"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/monitor"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/players"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/server"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/store"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/ue4ss"
)

const setupToken = "test-setup-token"

func newTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg := config.Defaults()
	// A process controller with no process name never finds a running server, so no game is needed
	cfg.Server.Control, cfg.Server.Command, cfg.Server.ProcessName = "process", []string{"none"}, ""
	mgr, err := server.NewManager(cfg.Server)
	if err != nil {
		t.Fatal(err)
	}
	runner := jobs.New(st)
	ue := ue4ss.For(t.TempDir())
	modMgr := &mods.Manager{Store: st, UE: ue, StoreDir: t.TempDir()}
	maintSvc := &maint.Service{Store: st, Mgr: mgr, Jobs: runner, BackupDir: t.TempDir(), Secrets: maint.Secrets{KeyFile: filepath.Join(t.TempDir(), "k")}}
	s := &Server{Cfg: cfg, Store: st, Mgr: mgr, Jobs: runner, SetupToken: setupToken, Version: "test",
		Players: players.New(st, ue, mgr.API), Mods: modMgr, Maint: maintSvc,
		Monitor: &monitor.Monitor{Store: st, Mgr: mgr, Mods: modMgr, Maint: maintSvc, Jobs: runner},
		Static:  fstest.MapFS{"index.html": {Data: []byte("app")}, "login.html": {Data: []byte("login")}, "setup.html": {Data: []byte("setup")}}}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return ts
}

type client struct {
	t    *testing.T
	base string
	http *http.Client
	csrf string
}

func newClient(t *testing.T, ts *httptest.Server) *client {
	jar, _ := cookiejar.New(nil)
	return &client{t: t, base: ts.URL, http: &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func (c *client) do(method, path string, body any) (int, map[string]any) {
	c.t.Helper()
	var buf bytes.Buffer
	if body != nil {
		json.NewEncoder(&buf).Encode(body)
	}
	req, _ := http.NewRequest(method, c.base+path, &buf)
	req.Header.Set("Content-Type", "application/json")
	if c.csrf != "" {
		req.Header.Set("X-CSRF-Token", c.csrf)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

// signIn logs in and picks up the CSRF token from /api/me.
func (c *client) signIn(user, pw string) {
	c.t.Helper()
	if code, out := c.do("POST", "/api/login", map[string]string{"username": user, "password": pw}); code != 200 {
		c.t.Fatalf("login %s: %d %v", user, code, out)
	}
	_, me := c.do("GET", "/api/me", nil)
	c.csrf = me["csrf"].(string)
}

func setupOwner(t *testing.T, ts *httptest.Server) *client {
	c := newClient(t, ts)
	code, out := c.do("POST", "/api/setup", map[string]string{"token": setupToken, "username": "owner", "password": "owner-password-1"})
	if code != 200 {
		t.Fatalf("setup: %d %v", code, out)
	}
	_, me := c.do("GET", "/api/me", nil)
	c.csrf = me["csrf"].(string)
	return c
}

func TestSetupNeedsToken(t *testing.T) {
	ts := newTestServer(t)
	c := newClient(t, ts)
	if code, _ := c.do("POST", "/api/setup", map[string]string{"token": "wrong", "username": "owner", "password": "owner-password-1"}); code != 403 {
		t.Fatalf("setup with wrong token: got %d, want 403", code)
	}
	setupOwner(t, ts)
	if code, _ := newClient(t, ts).do("POST", "/api/setup", map[string]string{"token": setupToken, "username": "second", "password": "owner-password-1"}); code != 409 {
		t.Fatalf("second setup: got %d, want 409", code)
	}
}

func TestPagesRedirectWhenSignedOut(t *testing.T) {
	ts := newTestServer(t)
	resp, _ := newClient(t, ts).http.Get(ts.URL + "/")
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/setup" {
		t.Fatalf("before setup: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	setupOwner(t, ts)
	resp, _ = newClient(t, ts).http.Get(ts.URL + "/")
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/login" {
		t.Fatalf("signed out: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp.Header.Get("X-Frame-Options") != "DENY" {
		t.Fatal("security headers missing")
	}
}

func TestCSRFAndAuthRequired(t *testing.T) {
	ts := newTestServer(t)
	owner := setupOwner(t, ts)
	if code, _ := newClient(t, ts).do("GET", "/api/status", nil); code != 401 {
		t.Fatalf("anonymous status: got %d, want 401", code)
	}
	token := owner.csrf
	owner.csrf = ""
	if code, _ := owner.do("POST", "/api/users", map[string]string{"username": "viewer1", "password": "password-123", "role": "viewer"}); code != 403 {
		t.Fatalf("POST without CSRF: got %d, want 403", code)
	}
	owner.csrf = token
	if code, out := owner.do("POST", "/api/users", map[string]string{"username": "viewer1", "password": "password-123", "role": "viewer"}); code != 200 {
		t.Fatalf("POST with CSRF: %d %v", code, out)
	}
}

func TestRolesAreEnforced(t *testing.T) {
	ts := newTestServer(t)
	owner := setupOwner(t, ts)
	owner.do("POST", "/api/users", map[string]string{"username": "mod", "password": "mod-password-1", "role": "moderator"})
	mod := newClient(t, ts)
	mod.signIn("mod", "mod-password-1")
	if code, _ := mod.do("GET", "/api/status", nil); code != 200 {
		t.Fatalf("moderator status: got %d", code)
	}
	for _, path := range []string{"/api/settings", "/api/audit", "/api/users"} {
		if code, _ := mod.do("GET", path, nil); code != 403 {
			t.Errorf("moderator GET %s: got %d, want 403", path, code)
		}
	}
	if code, _ := mod.do("POST", "/api/server/restart", map[string]string{}); code != 403 {
		t.Fatalf("moderator restart: got %d, want 403", code)
	}
}

func TestLoginLockout(t *testing.T) {
	ts := newTestServer(t)
	setupOwner(t, ts)
	c := newClient(t, ts)
	for i := 0; i < 5; i++ {
		if code, _ := c.do("POST", "/api/login", map[string]string{"username": "owner", "password": "wrong-password"}); code != 401 {
			t.Fatalf("attempt %d: got %d, want 401", i, code)
		}
	}
	if code, _ := c.do("POST", "/api/login", map[string]string{"username": "owner", "password": "owner-password-1"}); code != 429 {
		t.Fatalf("after 5 failures even the right password should be locked out: got %d", code)
	}
}

func TestLastOwnerIsProtected(t *testing.T) {
	ts := newTestServer(t)
	owner := setupOwner(t, ts)
	_, list := owner.do("GET", "/api/users", nil)
	id := list["users"].([]any)[0].(map[string]any)["id"].(float64)
	path := "/api/users/" + jsonNumber(id)
	if code, _ := owner.do("POST", path, map[string]any{"role": "admin"}); code != 400 {
		t.Fatalf("demoting yourself: got %d, want 400", code)
	}
	if code, _ := owner.do("DELETE", path, nil); code != 400 {
		t.Fatalf("deleting yourself: got %d, want 400", code)
	}
}

func TestCrossOriginLoginBlocked(t *testing.T) {
	ts := newTestServer(t)
	setupOwner(t, ts)
	req, _ := http.NewRequest("POST", ts.URL+"/api/login", bytes.NewBufferString(`{"username":"owner","password":"owner-password-1"}`))
	req.Header.Set("Origin", "https://evil.example")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 403 {
		t.Fatalf("cross-origin login: got %d, want 403", resp.StatusCode)
	}
}

func jsonNumber(f float64) string { b, _ := json.Marshal(int64(f)); return string(b) }
