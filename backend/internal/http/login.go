package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"net/http"
	"net/url"
	"time"

	"petty/internal/api"
	"petty/internal/auth"
	"petty/internal/db/dbq"
)

const sessionCookie = "session"

// loginNonceCookie ties a login flow to the browser that started it. The
// callback only accepts a state whose nonce matches this cookie, so a
// state+code pair captured by an attacker cannot log a victim's browser into
// the attacker's account (login CSRF).
const (
	loginNonceCookie = "login_nonce"
	loginNoncePath   = "/auth/callback"
)

// loginState travels through Keycloak in the signed `state` parameter.
type loginState struct {
	Nonce string `json:"n"`
}

type sessionClaims struct {
	Sub   string `json:"sub"`
	Sid   string `json:"sid,omitempty"`
	Email string `json:"email,omitempty"`
	Name  string `json:"name,omitempty"`
}

// login starts the Keycloak authorization-code flow.
func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if s.deps.OIDC == nil {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "Keycloak is not configured on this server.")
		return
	}
	nonceRaw := make([]byte, 16)
	if _, err := rand.Read(nonceRaw); err != nil {
		s.log.ErrorContext(r.Context(), "login nonce", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "internal server error")
		return
	}
	nonce := base64.RawURLEncoding.EncodeToString(nonceRaw)
	state, err := s.deps.Signer.Sign(loginState{Nonce: nonce}, oauthStateTTL)
	if err != nil {
		s.log.ErrorContext(r.Context(), "login state", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "internal server error")
		return
	}
	verifier := s.pkceVerifier(nonce)
	authURL, err := s.deps.OIDC.AuthorizeURL(r.Context(), state, nonce, verifier)
	if err != nil {
		s.log.ErrorContext(r.Context(), "login authorize", "err", err)
		s.finishLogin(w, r, "error")
		return
	}
	s.setLoginNonce(w, nonce, int(oauthStateTTL/time.Second))
	http.Redirect(w, r, authURL, http.StatusFound)
}

// callback is Keycloak's redirect URI. It checks the id token and sets the
// session cookie, then sends the browser back to the app.
func (s *Server) callback(w http.ResponseWriter, r *http.Request) {
	if s.deps.OIDC == nil {
		http.Redirect(w, r, s.opts.FrontendURL+"/library", http.StatusFound)
		return
	}
	q := r.URL.Query()
	if q.Get("error") != "" {
		s.log.InfoContext(r.Context(), "login declined", "error", q.Get("error"))
		s.finishLogin(w, r, "denied")
		return
	}
	var st loginState
	if s.deps.Signer.Verify(q.Get("state"), &st) != nil || st.Nonce == "" || q.Get("code") == "" {
		s.log.WarnContext(r.Context(), "login callback with invalid state")
		s.finishLogin(w, r, "error")
		return
	}
	c, err := r.Cookie(loginNonceCookie)
	s.setLoginNonce(w, "", -1) // one use, whatever the outcome
	if err != nil || subtle.ConstantTimeCompare([]byte(c.Value), []byte(st.Nonce)) != 1 {
		s.log.WarnContext(r.Context(), "login callback not started by this browser")
		s.finishLogin(w, r, "error")
		return
	}
	id, err := s.deps.OIDC.Exchange(r.Context(), q.Get("code"), s.pkceVerifier(st.Nonce), st.Nonce)
	if err != nil {
		s.log.ErrorContext(r.Context(), "login code exchange", "err", err)
		s.finishLogin(w, r, "error")
		return
	}
	if err := s.setSession(r.Context(), w, id); err != nil {
		s.log.ErrorContext(r.Context(), "login session", "err", err)
		s.finishLogin(w, r, "error")
		return
	}
	s.log.InfoContext(r.Context(), "logged in")
	s.finishLogin(w, r, "")
}

// logout clears Petty's session cookie and ends the Keycloak browser session.
func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if claims, ok := s.sessionUser(r); ok {
		s.revokeSession(r.Context(), claims.Sid, "")
	}
	s.clearSession(w)
	home := s.opts.FrontendURL + "/"
	if s.deps.OIDC == nil {
		http.Redirect(w, r, home, http.StatusFound)
		return
	}
	loc, err := s.deps.OIDC.EndSessionURL(r.Context(), home)
	if err != nil {
		s.log.ErrorContext(r.Context(), "logout", "err", err)
		http.Redirect(w, r, home, http.StatusFound)
		return
	}
	http.Redirect(w, r, loc, http.StatusFound)
}

func (s *Server) clearSession(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   s.opts.CookieSecure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
}

func (s *Server) setLoginNonce(w http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:     loginNonceCookie,
		Value:    value,
		Path:     loginNoncePath,
		HttpOnly: true,
		Secure:   s.opts.CookieSecure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   maxAge,
	})
}

func (s *Server) finishLogin(w http.ResponseWriter, r *http.Request, result string) {
	loc := s.opts.FrontendURL + "/library"
	if result != "" {
		loc = s.opts.FrontendURL + "/?" + url.Values{"login": {result}}.Encode()
	}
	http.Redirect(w, r, loc, http.StatusFound)
}

func (s *Server) setSession(ctx context.Context, w http.ResponseWriter, id auth.Identity) error {
	if id.SessionID != "" && s.deps.Q != nil {
		if err := s.deps.Q.InsertLoginSession(ctx, dbq.InsertLoginSessionParams{
			Sid: id.SessionID, Sub: id.Subject, ExpiresAt: time.Now().Add(s.opts.SessionTTL),
		}); err != nil {
			return err
		}
	}
	tok, err := s.deps.Signer.Sign(sessionClaims{Sub: id.Subject, Sid: id.SessionID, Email: id.Email, Name: id.Name}, s.opts.SessionTTL)
	if err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    tok,
		Path:     "/",
		HttpOnly: true,
		Secure:   s.opts.CookieSecure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(s.opts.SessionTTL / time.Second),
	})
	return nil
}

type userContextKey struct{}

func withUser(ctx context.Context, claims sessionClaims) context.Context {
	return context.WithValue(ctx, userContextKey{}, claims)
}

func currentUser(ctx context.Context) string {
	return currentSession(ctx).Sub
}

func currentSession(ctx context.Context) sessionClaims {
	claims, _ := ctx.Value(userContextKey{}).(sessionClaims)
	return claims
}

func (s *Server) sessionUser(r *http.Request) (sessionClaims, bool) {
	if s.deps.Signer == nil {
		return sessionClaims{}, false
	}
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return sessionClaims{}, false
	}
	var claims sessionClaims
	if s.deps.Signer.Verify(c.Value, &claims) != nil || claims.Sub == "" {
		return sessionClaims{}, false
	}
	return claims, true
}

func (s *Server) requireUser(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims, ok := s.sessionUser(r)
		if !ok {
			writeError(w, http.StatusUnauthorized, "unauthorized", "Sign in required.")
			return
		}
		// shortcut: cookies minted before sid was stored cannot be revoked
		if claims.Sid != "" && s.deps.Q != nil {
			active, err := s.deps.Q.LoginSessionExists(r.Context(), claims.Sid)
			if err != nil {
				s.log.ErrorContext(r.Context(), "session lookup", "err", err)
				writeError(w, http.StatusInternalServerError, "internal", "internal server error")
				return
			}
			if !active {
				writeError(w, http.StatusUnauthorized, "unauthorized", "Sign in required.")
				return
			}
		}
		next.ServeHTTP(w, r.WithContext(withUser(r.Context(), claims)))
	})
}

func (s *Server) GetMe(ctx context.Context, _ api.GetMeRequestObject) (api.GetMeResponseObject, error) {
	claims := currentSession(ctx)
	return api.GetMe200JSONResponse{Email: claims.Email, Name: claims.Name}, nil
}

// backchannelLogout is Keycloak's server-to-server session logout. The logout
// token is the same when an admin ends a session and when deleting a user
// ends that user's sessions, so both revoke the matching Petty session.
func (s *Server) backchannelLogout(w http.ResponseWriter, r *http.Request) {
	if s.deps.OIDC == nil {
		http.Error(w, "logout is not configured", http.StatusNotImplemented)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	raw := r.PostForm.Get("logout_token")
	if raw == "" {
		http.Error(w, "missing logout_token", http.StatusBadRequest)
		return
	}
	sid, sub, err := s.deps.OIDC.Logout(r.Context(), raw)
	if err != nil {
		s.log.WarnContext(r.Context(), "backchannel logout", "err", err)
		http.Error(w, "invalid logout_token", http.StatusBadRequest)
		return
	}
	if err := s.revokeSession(r.Context(), sid, sub); err != nil {
		s.log.ErrorContext(r.Context(), "revoke session", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// revokeSession drops one Keycloak session, or every session for sub when sid is empty.
func (s *Server) revokeSession(ctx context.Context, sid, sub string) error {
	if s.deps.Q == nil {
		return nil
	}
	if sid != "" {
		return s.deps.Q.DeleteLoginSession(ctx, sid)
	}
	if sub != "" {
		return s.deps.Q.DeleteLoginSessionsBySub(ctx, sub)
	}
	return nil
}
