package httpapi

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"petty/internal/media"
	"petty/internal/provider"
)

// originalContentPath is where originals without a direct provider link are
// streamed (GET /media/{id}/original redirects here).
func originalContentPath(id string) string {
	return APIPrefix + "/media/" + id + "/original/content"
}

// streamTimeout bounds one streamed original (large videos take a while).
const streamTimeout = 2 * time.Hour

// streamOriginal proxies an original from a provider without direct links
// (Google Drive). Range requests are passed through so videos can seek. It is
// a plain handler so it can stream and set headers freely.
func (s *Server) streamOriginal(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "Media not found.")
		return
	}
	content, item, err := s.deps.Media.OpenOriginal(r.Context(), currentUser(r.Context()), id, r.Header.Get("Range"))
	switch {
	case errors.Is(err, media.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "Media not found.")
		return
	case errors.Is(err, provider.ErrNotFound):
		writeError(w, http.StatusNotFound, "original_missing", "The original is no longer in your storage account.")
		return
	case errors.Is(err, media.ErrNotReady):
		writeError(w, http.StatusConflict, "not_ready", "The original is still being uploaded.")
		return
	case errors.Is(err, media.ErrOriginalUnavailable):
		writeError(w, http.StatusConflict, "original_unavailable", "Connect the storage account holding this original to view it.")
		return
	case errors.Is(err, provider.ErrNeedsReauth):
		writeError(w, http.StatusConflict, "needs_reauth", "Reconnect the storage account holding this original to view it.")
		return
	case errors.Is(err, provider.ErrNoDirectLink):
		writeError(w, http.StatusBadRequest, "not_streamed", "Open this original with /original instead.")
		return
	case err != nil:
		s.log.ErrorContext(r.Context(), "open original", "err", err, "media_id", id)
		writeError(w, http.StatusBadGateway, "provider_unavailable", "Could not reach the storage provider.")
		return
	}
	defer func() { _ = content.Body.Close() }()

	// The server-wide write timeout is too short for a large video.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(streamTimeout))
	h := w.Header()
	h.Set("Content-Type", item.MimeType)
	h.Set("Accept-Ranges", "bytes")
	h.Set("Cache-Control", "private, max-age=300")
	h.Set("X-Content-Type-Options", "nosniff")
	if content.ContentLength >= 0 {
		h.Set("Content-Length", strconv.FormatInt(content.ContentLength, 10))
	}
	status := http.StatusOK
	if content.Status == http.StatusPartialContent && content.ContentRange != "" {
		status = http.StatusPartialContent
		h.Set("Content-Range", content.ContentRange)
	}
	w.WriteHeader(status)
	if _, err := io.Copy(w, content.Body); err != nil && r.Context().Err() == nil {
		s.log.WarnContext(r.Context(), "stream original", "err", err, "media_id", id)
	}
}
