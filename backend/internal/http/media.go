package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"petty/internal/api"
	"petty/internal/media"
	"petty/internal/provider"
)

func toAPIMedia(it media.Item) api.Media {
	m := api.Media{
		Id:              it.ID,
		Filename:        it.OriginalFilename,
		MimeType:        it.MimeType,
		Kind:            api.MediaKind(media.KindOf(it.MimeType)),
		SizeBytes:       it.SizeBytes,
		TakenAt:         it.TakenAt,
		CreatedAt:       it.CreatedAt,
		Status:          api.MediaStatus(it.Status),
		HasThumbnail:    it.HasThumbnail,
		DurationMs:      it.DurationMs,
		WaitingForSpace: it.WaitingForSpace,
	}
	if it.Width != nil && it.Height != nil {
		w, h := int(*it.Width), int(*it.Height)
		m.Width, m.Height = &w, &h
	}
	if it.Status == media.StatusFailed && it.LastError != nil {
		m.LastError = it.LastError
	}
	return m
}

func notFound() api.NotFoundJSONResponse {
	return api.NotFoundJSONResponse(apiErr("not_found", "Media not found."))
}

func notLinked() api.ConflictJSONResponse {
	return api.ConflictJSONResponse(apiErr("not_linked", "Connect a storage account before uploading."))
}

// maxUploadCheckSizes bounds POST /media/upload/check (maxItems in the spec).
const maxUploadCheckSizes = 10000

func (s *Server) CheckUpload(ctx context.Context, req api.CheckUploadRequestObject) (api.CheckUploadResponseObject, error) {
	if req.Body == nil || len(req.Body.Sizes) > maxUploadCheckSizes {
		return api.CheckUpload400JSONResponse{BadRequestJSONResponse: api.BadRequestJSONResponse(apiErr("bad_request", "sizes must list at most 10000 files."))}, nil
	}
	accounts, err := s.deps.Accounts.ListByUser(ctx, currentUser(ctx))
	if err != nil {
		return nil, err
	}
	if len(accounts) == 0 {
		return api.CheckUpload409JSONResponse{ConflictJSONResponse: notLinked()}, nil
	}
	fits, err := s.deps.Media.Fits(ctx, currentUser(ctx), req.Body.Sizes)
	if err != nil {
		return nil, err
	}
	return api.CheckUpload200JSONResponse{Fits: fits}, nil
}

func (s *Server) UploadMedia(ctx context.Context, req api.UploadMediaRequestObject) (api.UploadMediaResponseObject, error) {
	accounts, err := s.deps.Accounts.ListByUser(ctx, currentUser(ctx))
	if err != nil {
		return nil, err
	}
	if len(accounts) == 0 {
		return api.UploadMedia409JSONResponse{ConflictJSONResponse: notLinked()}, nil
	}

	items := []api.UploadResult{}
	for {
		part, err := req.Body.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return uploadError(err)
		}
		if part.FormName() != "files" || part.FileName() == "" {
			_ = part.Close()
			continue
		}
		it, dup, err := s.deps.Media.Ingest(ctx, currentUser(ctx), part.FileName(), part)
		_ = part.Close()
		if err != nil {
			// Files before this one were stored; the client sends one file
			// per request so a failure maps to exactly one file.
			return uploadError(err)
		}
		items = append(items, api.UploadResult{Media: toAPIMedia(it), Duplicate: dup})
	}
	if len(items) == 0 {
		return api.UploadMedia400JSONResponse{BadRequestJSONResponse: api.BadRequestJSONResponse(apiErr("no_files", "No files in the request (use the `files` field)."))}, nil
	}
	s.deps.Notify()
	return api.UploadMedia201JSONResponse{Items: items}, nil
}

func uploadError(err error) (api.UploadMediaResponseObject, error) {
	var mbe *http.MaxBytesError
	switch {
	case errors.As(err, &mbe):
		return api.UploadMedia413JSONResponse{TooLargeJSONResponse: api.TooLargeJSONResponse(apiErr("too_large", "The upload exceeds the maximum size."))}, nil
	case errors.Is(err, media.ErrUnsupported):
		return api.UploadMedia415JSONResponse{UnsupportedJSONResponse: api.UnsupportedJSONResponse(apiErr("unsupported_type", "Only photos and videos can be uploaded."))}, nil
	case errors.Is(err, media.ErrStorageFull):
		return api.UploadMedia507JSONResponse{InsufficientStorageJSONResponse: api.InsufficientStorageJSONResponse(apiErr("storage_full", "This file doesn't fit in any linked storage account."))}, nil
	case errors.Is(err, media.ErrEmpty):
		return api.UploadMedia400JSONResponse{BadRequestJSONResponse: api.BadRequestJSONResponse(apiErr("empty_file", "The file is empty."))}, nil
	case strings.Contains(err.Error(), "multipart"):
		return api.UploadMedia400JSONResponse{BadRequestJSONResponse: api.BadRequestJSONResponse(apiErr("bad_request", "Malformed multipart body."))}, nil
	}
	return nil, err
}

func (s *Server) ListMedia(ctx context.Context, req api.ListMediaRequestObject) (api.ListMediaResponseObject, error) {
	limit := 100
	if req.Params.Limit != nil {
		limit = *req.Params.Limit
	}
	if limit < 1 || limit > 500 {
		return api.ListMedia400JSONResponse{BadRequestJSONResponse: api.BadRequestJSONResponse(apiErr("bad_request", "limit must be between 1 and 500"))}, nil
	}
	cursor := ""
	if req.Params.Cursor != nil {
		cursor = *req.Params.Cursor
	}
	providerName := ""
	if req.Params.Provider != nil {
		providerName = string(*req.Params.Provider)
	}
	page, err := s.deps.Media.List(ctx, currentUser(ctx), cursor, limit, providerName)
	if errors.Is(err, media.ErrBadCursor) {
		return api.ListMedia400JSONResponse{BadRequestJSONResponse: api.BadRequestJSONResponse(apiErr("bad_cursor", "Invalid cursor."))}, nil
	}
	if err != nil {
		return nil, err
	}
	res := api.ListMedia200JSONResponse{Items: make([]api.Media, len(page.Items))}
	for i, it := range page.Items {
		res.Items[i] = toAPIMedia(it)
	}
	if page.NextCursor != "" {
		res.NextCursor = &page.NextCursor
	}
	return res, nil
}

func (s *Server) GetMedia(ctx context.Context, req api.GetMediaRequestObject) (api.GetMediaResponseObject, error) {
	it, err := s.deps.Media.Get(ctx, currentUser(ctx), req.Id)
	if errors.Is(err, media.ErrNotFound) {
		return api.GetMedia404JSONResponse{NotFoundJSONResponse: notFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	return api.GetMedia200JSONResponse(toAPIMedia(it)), nil
}

func (s *Server) DeleteMedia(ctx context.Context, req api.DeleteMediaRequestObject) (api.DeleteMediaResponseObject, error) {
	err := s.deps.Media.Delete(ctx, currentUser(ctx), req.Id)
	switch {
	case errors.Is(err, media.ErrNotFound):
		return api.DeleteMedia404JSONResponse{NotFoundJSONResponse: notFound()}, nil
	case errors.Is(err, provider.ErrNeedsReauth):
		return api.DeleteMedia409JSONResponse{ConflictJSONResponse: api.ConflictJSONResponse(apiErr("needs_reauth", "Reconnect the storage account holding this item to delete it."))}, nil
	case err != nil:
		return nil, err
	}
	return api.DeleteMedia204Response{}, nil
}

func (s *Server) RetryMedia(ctx context.Context, req api.RetryMediaRequestObject) (api.RetryMediaResponseObject, error) {
	it, err := s.deps.Media.Retry(ctx, currentUser(ctx), req.Id)
	switch {
	case errors.Is(err, media.ErrNotFound):
		return api.RetryMedia404JSONResponse{NotFoundJSONResponse: notFound()}, nil
	case errors.Is(err, media.ErrNotFailed):
		return api.RetryMedia409JSONResponse{ConflictJSONResponse: api.ConflictJSONResponse(apiErr("not_failed", "Only failed items or items waiting for space can be retried."))}, nil
	case err != nil:
		return nil, err
	}
	s.deps.Notify()
	return api.RetryMedia200JSONResponse(toAPIMedia(it)), nil
}

func (s *Server) GetMediaThumbnail(ctx context.Context, req api.GetMediaThumbnailRequestObject) (api.GetMediaThumbnailResponseObject, error) {
	size := api.Thumb400
	if req.Params.Size != nil {
		size = *req.Params.Size
	}
	if !size.Valid() {
		return api.GetMediaThumbnaildefaultJSONResponse{StatusCode: 400, Body: apiErr("bad_request", "Unknown thumbnail size.")}, nil
	}
	rc, err := s.deps.Media.Thumbnail(ctx, currentUser(ctx), req.Id, string(size))
	if errors.Is(err, media.ErrNotFound) {
		return api.GetMediaThumbnail404JSONResponse{NotFoundJSONResponse: notFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	var length int64
	if f, ok := rc.(*os.File); ok {
		if st, err := f.Stat(); err == nil {
			length = st.Size()
		}
	}
	// Derivatives never change for a given id and size.
	cache := "private, max-age=31536000, immutable"
	etag := fmt.Sprintf(`"%s-%s"`, req.Id, size)
	return api.GetMediaThumbnail200ImagejpegResponse{
		Body:          rc,
		ContentLength: length,
		Headers:       api.GetMediaThumbnail200ResponseHeaders{CacheControl: &cache, ETag: &etag},
	}, nil
}

func (s *Server) GetMediaOriginal(ctx context.Context, req api.GetMediaOriginalRequestObject) (api.GetMediaOriginalResponseObject, error) {
	url, expires, err := s.deps.Media.OriginalURL(ctx, currentUser(ctx), req.Id)
	conflict := func(code, msg string) (api.GetMediaOriginalResponseObject, error) {
		return api.GetMediaOriginal409JSONResponse{ConflictJSONResponse: api.ConflictJSONResponse(apiErr(code, msg))}, nil
	}
	switch {
	case errors.Is(err, media.ErrNotFound):
		return api.GetMediaOriginal404JSONResponse{NotFoundJSONResponse: notFound()}, nil
	case errors.Is(err, provider.ErrNotFound):
		return api.GetMediaOriginal404JSONResponse{NotFoundJSONResponse: api.NotFoundJSONResponse(apiErr("original_missing", "The original is no longer in your storage account."))}, nil
	case errors.Is(err, media.ErrNotReady):
		return conflict("not_ready", "The original is still being uploaded.")
	case errors.Is(err, media.ErrOriginalUnavailable):
		return conflict("original_unavailable", "Connect the storage account holding this original to view it.")
	case errors.Is(err, provider.ErrNeedsReauth):
		return conflict("needs_reauth", "Reconnect the storage account holding this original to view it.")
	case errors.Is(err, provider.ErrNoDirectLink):
		// The provider has no browser-openable links: stream it through us.
		cache := "private, max-age=300"
		return api.GetMediaOriginal302Response{Headers: api.GetMediaOriginal302ResponseHeaders{
			Location: originalContentPath(req.Id.String()), CacheControl: &cache,
		}}, nil
	case err != nil:
		return nil, err
	}
	// Short private caching keeps repeated opens from hitting the provider,
	// but never past half the link's life (OneDrive links last minutes).
	cache := "no-store"
	if secs := min(300, int(time.Until(expires).Seconds()/2)); secs > 0 {
		cache = fmt.Sprintf("private, max-age=%d", secs)
	}
	return api.GetMediaOriginal302Response{Headers: api.GetMediaOriginal302ResponseHeaders{Location: url, CacheControl: &cache}}, nil
}
