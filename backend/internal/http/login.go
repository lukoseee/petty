package httpapi

import (
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"net/url"
	"time"
)

const sessionCookie = "session"

// loginState travels through Keycloak in the signed `state` parameter.
type loginState struct {
	Nonce string `json:"n"`
}

type sessionClaims struct {
	Sub string `json:"sub"`
}

// login starts the Keycloak authorization-code flow.
// shortcut: with no client configured, continue into the app; remove once the session gates the API.
func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if s.deps.OIDC == nil {
		http.Redirect(w, r, s.opts.FrontendURL+"/library", http.StatusFound)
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
	sub, err := s.deps.OIDC.Exchange(r.Context(), q.Get("code"), s.pkceVerifier(st.Nonce), st.Nonce)
	if err != nil {
		s.log.ErrorContext(r.Context(), "login code exchange", "err", err)
		s.finishLogin(w, r, "error")
		return
	}
	if err := s.setSession(w, sub); err != nil {
		s.log.ErrorContext(r.Context(), "login session", "err", err)
		s.finishLogin(w, r, "error")
		return
	}
	s.log.InfoContext(r.Context(), "logged in")
	s.finishLogin(w, r, "")
}

func (s *Server) finishLogin(w http.ResponseWriter, r *http.Request, result string) {
	loc := s.opts.FrontendURL + "/library"
	if result != "" {
		loc = s.opts.FrontendURL + "/?" + url.Values{"login": {result}}.Encode()
	}
	http.Redirect(w, r, loc, http.StatusFound)
}

func (s *Server) setSession(w http.ResponseWriter, sub string) error {
	tok, err := s.deps.Signer.Sign(sessionClaims{Sub: sub}, s.opts.SessionTTL)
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
