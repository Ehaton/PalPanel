package api

import (
	"crypto/subtle"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"repo.beanlab.tech/cfiaschetti/palpanel/internal/auth"
	"repo.beanlab.tech/cfiaschetti/palpanel/internal/store"
)

var usernameRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{3,32}$`)

func (s *Server) startSession(w http.ResponseWriter, r *http.Request, u store.User, ip string) error {
	token := auth.NewToken()
	if err := s.Store.CreateSession(r.Context(), auth.HashToken(token), u.ID, auth.NewToken(), sessionTTL, ip, r.UserAgent()); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: token, Path: "/", MaxAge: int(sessionTTL.Seconds()),
		HttpOnly: true, Secure: s.Cfg.CookieSecure, SameSite: http.SameSiteLaxMode,
	})
	return s.Store.TouchLogin(r.Context(), u.ID)
}

func (s *Server) setupInfo(w http.ResponseWriter, r *http.Request, rq *req) error {
	return ok(w, map[string]bool{"needed": s.SetupToken != ""})
}

// setup creates the first (Owner) account; it needs the one-time token PalPanel printed at startup.
func (s *Server) setup(w http.ResponseWriter, r *http.Request, rq *req) error {
	var b struct{ Token, Username, Password string }
	if err := decode(r, &b); err != nil {
		return err
	}
	if s.SetupToken == "" {
		return errStatus(http.StatusConflict, "Setup is already done; sign in instead")
	}
	if blocked, _ := s.limiter.Blocked("setup:" + rq.ip); blocked {
		return errStatus(http.StatusTooManyRequests, "Too many attempts; try again later")
	}
	if subtle.ConstantTimeCompare([]byte(b.Token), []byte(s.SetupToken)) != 1 {
		s.limiter.Fail("setup:" + rq.ip)
		return errStatus(http.StatusForbidden, "Wrong setup token. It's in setup-token.txt in PalPanel's data folder and in its log.")
	}
	if !usernameRe.MatchString(b.Username) {
		return errStatus(http.StatusBadRequest, "Username must be 3-32 letters, numbers, dots, dashes, or underscores")
	}
	if err := auth.CheckPasswordPolicy(b.Password); err != nil {
		return errStatus(http.StatusBadRequest, err.Error())
	}
	hash, err := auth.HashPassword(b.Password)
	if err != nil {
		return err
	}
	u, err := s.Store.CreateUser(r.Context(), b.Username, hash, auth.Owner.String())
	if err != nil {
		return err
	}
	s.SetupToken = ""
	if s.OnSetupDone != nil {
		s.OnSetupDone()
	}
	rq.user = u
	s.audit(r, rq, "setup", u.Username, "created the owner account")
	if err := s.startSession(w, r, u, rq.ip); err != nil {
		return err
	}
	return ok(w, map[string]bool{"ok": true})
}

func (s *Server) login(w http.ResponseWriter, r *http.Request, rq *req) error {
	var b struct{ Username, Password string }
	if err := decode(r, &b); err != nil {
		return err
	}
	ipKey, userKey := "ip:"+rq.ip, "user:"+b.Username
	for _, k := range []string{ipKey, userKey} {
		if blocked, left := s.limiter.Blocked(k); blocked {
			return errStatus(http.StatusTooManyRequests, fmt.Sprintf("Too many failed sign-ins. Try again in %d minutes.", int(left.Minutes())+1))
		}
	}
	u, err := s.Store.UserByName(r.Context(), b.Username)
	if err != nil || u.Disabled {
		auth.BurnPasswordCheck(b.Password)
	}
	if err != nil || u.Disabled || !auth.CheckPassword(u.PasswordHash, b.Password) {
		s.limiter.Fail(ipKey)
		s.limiter.Fail(userKey)
		s.Store.Audit(r.Context(), b.Username, "login failed", b.Username, "", rq.ip)
		return errStatus(http.StatusUnauthorized, "Wrong username or password")
	}
	s.limiter.Reset(ipKey)
	s.limiter.Reset(userKey)
	if err := s.startSession(w, r, u, rq.ip); err != nil {
		return err
	}
	rq.user = u
	s.audit(r, rq, "login", u.Username, r.UserAgent())
	return ok(w, map[string]bool{"ok": true})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request, rq *req) error {
	s.Store.DeleteSession(r.Context(), rq.sess.TokenHash)
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: s.Cfg.CookieSecure, SameSite: http.SameSiteLaxMode})
	s.audit(r, rq, "logout", rq.user.Username, "")
	return ok(w, map[string]bool{"ok": true})
}

// me tells the UI who is signed in, their CSRF token, and which features exist.
func (s *Server) me(w http.ResponseWriter, r *http.Request, rq *req) error {
	return ok(w, map[string]any{
		"user":    map[string]any{"username": rq.user.Username, "role": rq.role.String(), "rank": int(rq.role)},
		"csrf":    rq.sess.CSRF,
		"version": s.Version,
		// Features the UI should show; Milestone 2 brings the rest back
		"features": map[string]bool{"players": true, "settings": true, "users": true, "audit": true,
			"mods": false, "maintenance": false, "allowlist": false, "roles": false, "roster": false},
	})
}

func (s *Server) changeOwnPassword(w http.ResponseWriter, r *http.Request, rq *req) error {
	var b struct{ Current, New string }
	if err := decode(r, &b); err != nil {
		return err
	}
	if !auth.CheckPassword(rq.user.PasswordHash, b.Current) {
		return errStatus(http.StatusForbidden, "Current password is wrong")
	}
	if err := auth.CheckPasswordPolicy(b.New); err != nil {
		return errStatus(http.StatusBadRequest, err.Error())
	}
	hash, err := auth.HashPassword(b.New)
	if err != nil {
		return err
	}
	if err := s.Store.UpdateUser(r.Context(), rq.user.ID, rq.user.Role, false, hash); err != nil {
		return err
	}
	// Sign out other browsers; this one gets a fresh session
	s.Store.DeleteUserSessions(r.Context(), rq.user.ID)
	if err := s.startSession(w, r, rq.user, rq.ip); err != nil {
		return err
	}
	s.audit(r, rq, "password changed", rq.user.Username, "")
	return ok(w, map[string]bool{"ok": true})
}

// ---------- user management (Owner only) ----------

func (s *Server) listUsers(w http.ResponseWriter, r *http.Request, rq *req) error {
	users, err := s.Store.ListUsers(r.Context())
	if err != nil {
		return err
	}
	if users == nil {
		users = []store.User{}
	}
	return ok(w, map[string]any{"users": users})
}

func (s *Server) createUser(w http.ResponseWriter, r *http.Request, rq *req) error {
	var b struct{ Username, Password, Role string }
	if err := decode(r, &b); err != nil {
		return err
	}
	if !usernameRe.MatchString(b.Username) {
		return errStatus(http.StatusBadRequest, "Username must be 3-32 letters, numbers, dots, dashes, or underscores")
	}
	role, err := auth.ParseRole(b.Role)
	if err != nil {
		return errStatus(http.StatusBadRequest, err.Error())
	}
	if err := auth.CheckPasswordPolicy(b.Password); err != nil {
		return errStatus(http.StatusBadRequest, err.Error())
	}
	if _, err := s.Store.UserByName(r.Context(), b.Username); err == nil {
		return errStatus(http.StatusConflict, "That username is taken")
	}
	hash, err := auth.HashPassword(b.Password)
	if err != nil {
		return err
	}
	u, err := s.Store.CreateUser(r.Context(), b.Username, hash, role.String())
	if err != nil {
		return err
	}
	s.audit(r, rq, "user created", u.Username, "role "+u.Role)
	return ok(w, u)
}

func (s *Server) userFromPath(r *http.Request) (store.User, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return store.User{}, errStatus(http.StatusBadRequest, "Bad user id")
	}
	u, err := s.Store.UserByID(r.Context(), id)
	if err != nil {
		return u, errStatus(http.StatusNotFound, "No such user")
	}
	return u, nil
}

// countOtherOwners guards against removing the last account that can manage users.
func (s *Server) countOtherOwners(r *http.Request, exceptID int64) (int, error) {
	users, err := s.Store.ListUsers(r.Context())
	if err != nil {
		return 0, err
	}
	n := 0
	for _, u := range users {
		if u.ID != exceptID && u.Role == auth.Owner.String() && !u.Disabled {
			n++
		}
	}
	return n, nil
}

func (s *Server) updateUser(w http.ResponseWriter, r *http.Request, rq *req) error {
	u, err := s.userFromPath(r)
	if err != nil {
		return err
	}
	var b struct {
		Role     *string
		Disabled *bool
		Password *string
	}
	if err := decode(r, &b); err != nil {
		return err
	}
	role, disabled, hash := u.Role, u.Disabled, ""
	var changes []string
	if b.Role != nil {
		rl, err := auth.ParseRole(*b.Role)
		if err != nil {
			return errStatus(http.StatusBadRequest, err.Error())
		}
		role = rl.String()
		changes = append(changes, "role "+role)
	}
	if b.Disabled != nil {
		disabled = *b.Disabled
		changes = append(changes, fmt.Sprintf("disabled=%v", disabled))
	}
	if b.Password != nil {
		if err := auth.CheckPasswordPolicy(*b.Password); err != nil {
			return errStatus(http.StatusBadRequest, err.Error())
		}
		if hash, err = auth.HashPassword(*b.Password); err != nil {
			return err
		}
		changes = append(changes, "password reset")
	}
	if u.ID == rq.user.ID && (role != u.Role || disabled) {
		return errStatus(http.StatusBadRequest, "You can't change your own role or disable yourself")
	}
	if u.Role == auth.Owner.String() && (role != u.Role || disabled) {
		if n, err := s.countOtherOwners(r, u.ID); err != nil {
			return err
		} else if n == 0 {
			return errStatus(http.StatusBadRequest, "At least one active Owner is required")
		}
	}
	if err := s.Store.UpdateUser(r.Context(), u.ID, role, disabled, hash); err != nil {
		return err
	}
	if disabled || hash != "" || role != u.Role {
		s.Store.DeleteUserSessions(r.Context(), u.ID)
	}
	s.audit(r, rq, "user updated", u.Username, fmt.Sprint(changes))
	return ok(w, map[string]bool{"ok": true})
}

func (s *Server) deleteUser(w http.ResponseWriter, r *http.Request, rq *req) error {
	u, err := s.userFromPath(r)
	if err != nil {
		return err
	}
	if u.ID == rq.user.ID {
		return errStatus(http.StatusBadRequest, "You can't delete your own account")
	}
	if u.Role == auth.Owner.String() {
		if n, err := s.countOtherOwners(r, u.ID); err != nil {
			return err
		} else if n == 0 {
			return errStatus(http.StatusBadRequest, "At least one active Owner is required")
		}
	}
	if err := s.Store.DeleteUser(r.Context(), u.ID); err != nil {
		return err
	}
	s.audit(r, rq, "user deleted", u.Username, "")
	return ok(w, map[string]bool{"ok": true})
}

func (s *Server) auditList(w http.ResponseWriter, r *http.Request, rq *req) error {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	entries, err := s.Store.ListAudit(r.Context(), r.URL.Query().Get("q"), limit)
	if err != nil {
		return err
	}
	return ok(w, map[string]any{"entries": entries, "now": time.Now().Unix()})
}
