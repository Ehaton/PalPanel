// Package api serves PalPanel's JSON API and web pages.
package api

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"repo.beanlab.tech/cfiaschetti/palpanel/internal/auth"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/config"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/jobs"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/maint"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/mods"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/monitor"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/players"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/server"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/store"
)

const (
	sessionCookie = "palpanel_session"
	sessionTTL    = 14 * 24 * time.Hour
)

// Server holds everything the handlers need.
type Server struct {
	Cfg     config.Config
	Store   *store.Store
	Mgr     *server.Manager
	Jobs    *jobs.Runner
	Players *players.Service
	Mods    *mods.Manager
	Maint   *maint.Service
	Monitor *monitor.Monitor
	Static  fs.FS
	Version string
	// SetupToken must be presented to create the first account; empty once an account exists.
	SetupToken  string
	OnSetupDone func()
	limiter     *auth.Limiter
}

// req carries the signed-in user through a handler.
type req struct {
	user store.User
	role auth.Role
	sess store.Session
	ip   string
}

type handler func(w http.ResponseWriter, r *http.Request, rq *req) error

// httpError carries a status code; other errors become 500s.
type httpError struct {
	status int
	msg    string
}

func (e *httpError) Error() string { return e.msg }

func errStatus(status int, msg string) error { return &httpError{status, msg} }

// Handler returns the routed, header-hardened HTTP handler.
func (s *Server) Handler() http.Handler {
	s.limiter = auth.NewLimiter(5, 15*time.Minute, 15*time.Minute)
	mux := http.NewServeMux()

	mux.HandleFunc("GET /{$}", s.page("index.html", true))
	mux.HandleFunc("GET /login", s.page("login.html", false))
	mux.HandleFunc("GET /setup", s.page("setup.html", false))

	mux.HandleFunc("GET /api/setup", s.plain(s.setupInfo))
	mux.HandleFunc("POST /api/setup", s.plain(s.setup))
	mux.HandleFunc("POST /api/login", s.plain(s.login))

	s.route(mux, "GET /api/me", auth.Viewer, s.me)
	s.route(mux, "POST /api/logout", auth.Viewer, s.logout)
	s.route(mux, "POST /api/account/password", auth.Viewer, s.changeOwnPassword)

	s.route(mux, "GET /api/status", auth.Viewer, s.status)
	s.route(mux, "GET /api/players", auth.Viewer, s.players)
	s.route(mux, "GET /api/jobs", auth.Viewer, s.jobList)
	s.route(mux, "POST /api/announce", auth.Moderator, s.announce)
	s.route(mux, "POST /api/kick", auth.Moderator, s.kick)
	s.route(mux, "POST /api/ban", auth.Moderator, s.ban)
	s.route(mux, "POST /api/unban", auth.Moderator, s.unban)
	s.route(mux, "POST /api/save", auth.Moderator, s.save)
	s.route(mux, "POST /api/server/{action}", auth.Admin, s.serverAction)
	s.route(mux, "GET /api/settings", auth.Admin, s.getSettings)
	s.route(mux, "POST /api/settings", auth.Admin, s.saveSettings)
	s.route(mux, "GET /api/audit", auth.Admin, s.auditList)

	s.route(mux, "GET /api/allow", auth.Moderator, s.allowList)
	s.route(mux, "POST /api/allow/add", auth.Moderator, s.allowAdd)
	s.route(mux, "POST /api/allow/remove", auth.Moderator, s.allowRemove)
	s.route(mux, "POST /api/allow/enforce", auth.Admin, s.allowEnforce)
	s.route(mux, "GET /api/roles", auth.Moderator, s.rolesInfo)
	s.route(mux, "POST /api/roles/set", auth.Admin, s.rolesSet)
	s.route(mux, "GET /api/roster", auth.Moderator, s.roster)
	s.route(mux, "POST /api/roster/note", auth.Moderator, s.rosterNote)
	s.route(mux, "POST /api/roster/forget", auth.Admin, s.rosterForget)

	s.route(mux, "GET /api/mods", auth.Admin, s.modsInfo)
	s.route(mux, "POST /api/mods/upload", auth.Admin, s.modsUpload)
	s.route(mux, "POST /api/mods/toggle", auth.Admin, s.modsToggle)
	s.route(mux, "POST /api/mods/global", auth.Admin, s.modsGlobal)
	s.route(mux, "POST /api/mods/delete", auth.Admin, s.modsDelete)
	s.route(mux, "POST /api/mods/root", auth.Admin, s.modsRoot)
	s.route(mux, "POST /api/manual/toggle", auth.Admin, s.manualToggle)
	s.route(mux, "POST /api/manual/remove", auth.Admin, s.manualRemove)

	s.route(mux, "GET /api/schedule", auth.Admin, s.scheduleInfo)
	s.route(mux, "POST /api/schedule", auth.Admin, s.scheduleSave)
	s.route(mux, "POST /api/nas", auth.Admin, s.nasSave)
	s.route(mux, "POST /api/nas/test", auth.Admin, s.nasTest)
	s.route(mux, "POST /api/jobs/run", auth.Admin, s.jobRun)

	s.route(mux, "GET /api/users", auth.Owner, s.listUsers)
	s.route(mux, "POST /api/users", auth.Owner, s.createUser)
	s.route(mux, "POST /api/users/{id}", auth.Owner, s.updateUser)
	s.route(mux, "DELETE /api/users/{id}", auth.Owner, s.deleteUser)

	return securityHeaders(mux)
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'")
		next.ServeHTTP(w, r)
	})
}

// page serves an embedded HTML file; protected pages send signed-out visitors to /login or /setup.
func (s *Server) page(name string, protected bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if protected {
			if s.SetupToken != "" {
				http.Redirect(w, r, "/setup", http.StatusSeeOther)
				return
			}
			if _, err := s.authenticate(r); err != nil {
				http.Redirect(w, r, "/login", http.StatusSeeOther)
				return
			}
		}
		data, err := fs.ReadFile(s.Static, name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(data)
	}
}

// plain wraps unauthenticated endpoints (login, setup) with an origin check.
func (s *Server) plain(h handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && !sameOrigin(r) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "Cross-site request blocked"})
			return
		}
		s.finish(w, h(w, r, &req{ip: s.clientIP(r)}))
	}
}

// route registers an endpoint that needs a session with at least role min.
// State-changing requests must also echo the session's CSRF token.
func (s *Server) route(mux *http.ServeMux, pattern string, min auth.Role, h handler) {
	mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		rq, err := s.authenticate(r)
		if err != nil {
			s.finish(w, errStatus(http.StatusUnauthorized, "Please sign in"))
			return
		}
		if r.Method != http.MethodGet {
			got := r.Header.Get("X-CSRF-Token")
			if subtle.ConstantTimeCompare([]byte(got), []byte(rq.sess.CSRF)) != 1 {
				s.finish(w, errStatus(http.StatusForbidden, "Missing or invalid CSRF token; reload the page"))
				return
			}
		}
		if rq.role < min {
			s.finish(w, errStatus(http.StatusForbidden, "Your role ("+rq.role.String()+") can't do this"))
			return
		}
		s.finish(w, h(w, r, rq))
	})
}

func (s *Server) authenticate(r *http.Request) (*req, error) {
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return nil, errors.New("no session")
	}
	sess, err := s.Store.SessionByHash(r.Context(), auth.HashToken(c.Value))
	if err != nil {
		return nil, err
	}
	u, err := s.Store.UserByID(r.Context(), sess.UserID)
	if err != nil || u.Disabled {
		return nil, errors.New("account unavailable")
	}
	role, err := auth.ParseRole(u.Role)
	if err != nil {
		return nil, err
	}
	return &req{user: u, role: role, sess: sess, ip: s.clientIP(r)}, nil
}

func (s *Server) finish(w http.ResponseWriter, err error) {
	if err == nil {
		return
	}
	var he *httpError
	if errors.As(err, &he) {
		writeJSON(w, he.status, map[string]string{"error": he.msg})
		return
	}
	log.Printf("api error: %v", err)
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func ok(w http.ResponseWriter, v any) error {
	writeJSON(w, http.StatusOK, v)
	return nil
}

func decode(r *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	if err := dec.Decode(v); err != nil {
		return errStatus(http.StatusBadRequest, "Invalid JSON: "+err.Error())
	}
	return nil
}

// sameOrigin rejects browser requests whose Origin doesn't match the Host.
func sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true // non-browser clients
	}
	u, err := url.Parse(origin)
	return err == nil && strings.EqualFold(u.Host, r.Host)
}

func (s *Server) clientIP(r *http.Request) string {
	if s.Cfg.TrustProxy {
		if ip := r.Header.Get("CF-Connecting-IP"); ip != "" {
			return ip
		}
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			return strings.TrimSpace(strings.Split(xff, ",")[0])
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (s *Server) audit(r *http.Request, rq *req, action, target, detail string) {
	name := ""
	if rq != nil {
		name = rq.user.Username
	}
	if err := s.Store.Audit(r.Context(), name, action, target, detail, rq.ip); err != nil {
		log.Printf("audit write failed: %v", err)
	}
}
