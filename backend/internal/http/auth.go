package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"unicloud/internal/api"
	"unicloud/internal/auth"
)

const sessionCookie = "unicloud_session"

// authMiddleware resolves the session cookie. It runs per route, before the
// generated code decodes any request body, so unauthenticated requests are
// rejected without touching their payload. Routes the spec marks
// `security: []` may run without a session.
func (s *Server) authMiddleware(public map[string]bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			pattern := strings.TrimPrefix(chi.RouteContext(r.Context()).RoutePattern(), APIPrefix)
			if public[r.Method+" "+pattern] {
				next.ServeHTTP(w, r)
				return
			}
			var token string
			if c, err := r.Cookie(sessionCookie); err == nil {
				token = c.Value
			}
			user, err := s.deps.Auth.Authenticate(r.Context(), token)
			if errors.Is(err, auth.ErrNoSession) {
				writeError(w, http.StatusUnauthorized, "unauthorized", "not logged in")
				return
			}
			if err != nil {
				s.responseErrorHandler(w, r, err)
				return
			}
			ctx := context.WithValue(auth.WithUser(r.Context(), user), tokenKey{}, token)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

type tokenKey struct{}

func sessionTokenFrom(ctx context.Context) (string, bool) {
	t, ok := ctx.Value(tokenKey{}).(string)
	return t, ok && t != ""
}

// currentUser returns the authenticated user; only valid in non-public handlers.
func currentUser(ctx context.Context) auth.User {
	u, ok := auth.UserFrom(ctx)
	if !ok {
		panic("httpapi: currentUser called on an unauthenticated request")
	}
	return u
}

func (s *Server) sessionCookie(sess auth.Session) *string {
	c := &http.Cookie{ //nolint:gosec // Secure is configurable (COOKIE_SECURE) for http dev setups
		Name:     sessionCookie,
		Value:    sess.Token,
		Path:     "/",
		Expires:  sess.ExpiresAt,
		MaxAge:   int(time.Until(sess.ExpiresAt).Seconds()),
		HttpOnly: true,
		Secure:   s.opts.CookieSecure,
		SameSite: http.SameSiteLaxMode,
	}
	v := c.String()
	return &v
}

func (s *Server) clearSessionCookie() *string {
	c := &http.Cookie{ //nolint:gosec // Secure is configurable (COOKIE_SECURE) for http dev setups
		Name:     sessionCookie,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   s.opts.CookieSecure,
		SameSite: http.SameSiteLaxMode,
	}
	v := c.String()
	return &v
}

func toAPIUser(u auth.User) api.User {
	return api.User{Id: u.ID, Email: u.Email, CreatedAt: u.CreatedAt}
}

func (s *Server) Register(ctx context.Context, req api.RegisterRequestObject) (api.RegisterResponseObject, error) {
	if req.Body == nil {
		return api.Register400JSONResponse{BadRequestJSONResponse: api.BadRequestJSONResponse(apiErr("bad_request", "missing body"))}, nil
	}
	user, sess, err := s.deps.Auth.Register(ctx, string(req.Body.Email), req.Body.Password)
	switch {
	case errors.Is(err, auth.ErrInvalidInput):
		return api.Register400JSONResponse{BadRequestJSONResponse: api.BadRequestJSONResponse(apiErr("invalid_input", err.Error()))}, nil
	case errors.Is(err, auth.ErrEmailTaken):
		return api.Register409JSONResponse{ConflictJSONResponse: api.ConflictJSONResponse(apiErr("email_taken", "An account with this email already exists."))}, nil
	case err != nil:
		return nil, err
	}
	return api.Register201JSONResponse{Body: toAPIUser(user), Headers: api.Register201ResponseHeaders{SetCookie: s.sessionCookie(sess)}}, nil
}

func (s *Server) Login(ctx context.Context, req api.LoginRequestObject) (api.LoginResponseObject, error) {
	if req.Body == nil {
		return api.Login400JSONResponse{BadRequestJSONResponse: api.BadRequestJSONResponse(apiErr("bad_request", "missing body"))}, nil
	}
	user, sess, err := s.deps.Auth.Login(ctx, string(req.Body.Email), req.Body.Password)
	if errors.Is(err, auth.ErrInvalidCredentials) {
		return api.Login401JSONResponse{UnauthorizedJSONResponse: api.UnauthorizedJSONResponse(apiErr("invalid_credentials", "Incorrect email or password."))}, nil
	}
	if err != nil {
		return nil, err
	}
	return api.Login200JSONResponse{Body: toAPIUser(user), Headers: api.Login200ResponseHeaders{SetCookie: s.sessionCookie(sess)}}, nil
}

func (s *Server) Logout(ctx context.Context, _ api.LogoutRequestObject) (api.LogoutResponseObject, error) {
	if token, ok := sessionTokenFrom(ctx); ok {
		if err := s.deps.Auth.Logout(ctx, token); err != nil {
			return nil, err
		}
	}
	return api.Logout204Response{Headers: api.Logout204ResponseHeaders{SetCookie: s.clearSessionCookie()}}, nil
}

func (s *Server) GetMe(ctx context.Context, _ api.GetMeRequestObject) (api.GetMeResponseObject, error) {
	return api.GetMe200JSONResponse(toAPIUser(currentUser(ctx))), nil
}
