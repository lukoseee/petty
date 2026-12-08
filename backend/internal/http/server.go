// Package httpapi implements the generated strict server interface and wires
// it into a chi router.
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"petty/internal/api"
)

// APIPrefix is where the generated API is mounted (matches `servers` in the spec).
const APIPrefix = "/api"

// UploadTimeout bounds how long a single upload request may take to stream in.
const UploadTimeout = 2 * time.Hour

// Options are the HTTP-level settings.
type Options struct {
	FrontendURL    string
	MaxUploadBytes int64
	SessionTTL     time.Duration
	CookieSecure   bool
}

// Server implements api.StrictServerInterface.
type Server struct {
	log  *slog.Logger
	opts Options
	deps Deps
}

var _ api.StrictServerInterface = (*Server)(nil)

// NewServer creates the API server.
func NewServer(log *slog.Logger, opts Options, deps Deps) *Server {
	return &Server{log: log, opts: opts, deps: deps}
}

// Handler builds the full HTTP handler: middleware, the generated routes under
// /api and a health check.
func (s *Server) Handler() (http.Handler, error) {
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(requestLogger(s.log))
	r.Use(recoverer(s.log))

	r.Get("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	// Login redirects. Outside /api so a static host can proxy /auth on its own.
	r.Get("/auth/login", s.login)
	r.Get("/auth/callback", s.callback)
	r.Get("/auth/logout", s.logout)
	r.Post("/auth/backchannel-logout", s.backchannelLogout)

	// Provider webhooks need the raw request (signatures cover the exact body),
	// so they are plain handlers outside the generated /api routes.
	for _, n := range s.deps.Notifiers {
		n.RegisterRoutes(r)
	}

	strict := api.NewStrictHandlerWithOptions(s, nil, api.StrictHTTPServerOptions{
		RequestErrorHandlerFunc:  s.requestErrorHandler,
		ResponseErrorHandlerFunc: s.responseErrorHandler,
	})

	r.Route(APIPrefix, func(r chi.Router) {
		r.Use(s.requireUser)
		r.Use(s.uploadLimits)
		// Plain handler: streams originals for providers without direct links.
		r.Get("/media/{id}/original/content", s.streamOriginal)
		api.HandlerWithOptions(strict, api.ChiServerOptions{
			BaseRouter:       r,
			ErrorHandlerFunc: s.requestErrorHandler,
		})
		r.NotFound(func(w http.ResponseWriter, r *http.Request) {
			writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
		})
		r.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
			writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		})
	})
	return r, nil
}

// uploadLimits caps the body size of upload requests and gives them a longer
// deadline than the server-wide read/write timeouts.
func (s *Server) uploadLimits(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == APIPrefix+"/media/upload" {
			if r.ContentLength > s.opts.MaxUploadBytes {
				writeError(w, http.StatusRequestEntityTooLarge, "too_large", "upload exceeds the maximum size")
				return
			}
			rc := http.NewResponseController(w)
			deadline := time.Now().Add(UploadTimeout)
			_ = rc.SetReadDeadline(deadline)
			_ = rc.SetWriteDeadline(deadline)
			r.Body = http.MaxBytesReader(w, r.Body, s.opts.MaxUploadBytes)
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) requestErrorHandler(w http.ResponseWriter, r *http.Request, err error) {
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		writeError(w, http.StatusRequestEntityTooLarge, "too_large", "upload exceeds the maximum size")
		return
	}
	writeError(w, http.StatusBadRequest, "bad_request", err.Error())
}

func (s *Server) responseErrorHandler(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, context.Canceled) {
		// Client went away; nothing useful to write.
		return
	}
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		writeError(w, http.StatusRequestEntityTooLarge, "too_large", "upload exceeds the maximum size")
		return
	}
	s.log.ErrorContext(r.Context(), "request failed", "err", err, "path", r.URL.Path,
		"request_id", middleware.GetReqID(r.Context()))
	writeError(w, http.StatusInternalServerError, "internal", "internal server error")
}

// apiErr builds the JSON error body shared by every endpoint.
func apiErr(code, message string) api.Error {
	return api.Error{Error: api.ErrorDetail{Code: code, Message: message}}
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(apiErr(code, message))
}

func requestLogger(log *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
			start := time.Now()
			next.ServeHTTP(ww, r)
			log.InfoContext(r.Context(), "http request",
				"method", r.Method,
				"path", r.URL.Path,
				"status", ww.Status(),
				"bytes", ww.BytesWritten(),
				"duration_ms", time.Since(start).Milliseconds(),
				"request_id", middleware.GetReqID(r.Context()),
			)
		})
	}
}

func recoverer(log *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				if rec := recover(); rec != nil {
					if err, ok := rec.(error); ok && errors.Is(err, http.ErrAbortHandler) {
						panic(rec)
					}
					log.ErrorContext(r.Context(), "panic", "panic", rec, "path", r.URL.Path,
						"stack", string(debugStack()))
					writeError(w, http.StatusInternalServerError, "internal", "internal server error")
				}
			}()
			next.ServeHTTP(w, r)
		})
	}
}
