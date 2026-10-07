package httpapi

import (
	"context"

	"unicloud/internal/api"
)

// Endpoints not implemented yet (filled in by later milestones).

func notImplemented() api.Error { return apiErr("not_implemented", "not implemented yet") }

func (s *Server) ConnectDropbox(ctx context.Context, _ api.ConnectDropboxRequestObject) (api.ConnectDropboxResponseObject, error) {
	return api.ConnectDropboxdefaultJSONResponse{Body: notImplemented(), StatusCode: 501}, nil
}

func (s *Server) DropboxCallback(ctx context.Context, _ api.DropboxCallbackRequestObject) (api.DropboxCallbackResponseObject, error) {
	return api.DropboxCallback302Response{Headers: api.DropboxCallback302ResponseHeaders{Location: s.opts.FrontendURL}}, nil
}

func (s *Server) GetProviderAccount(ctx context.Context, _ api.GetProviderAccountRequestObject) (api.GetProviderAccountResponseObject, error) {
	return api.GetProviderAccount200JSONResponse{Linked: false}, nil
}

func (s *Server) UnlinkProviderAccount(ctx context.Context, _ api.UnlinkProviderAccountRequestObject) (api.UnlinkProviderAccountResponseObject, error) {
	return api.UnlinkProviderAccountdefaultJSONResponse{Body: notImplemented(), StatusCode: 501}, nil
}

func (s *Server) UploadMedia(ctx context.Context, _ api.UploadMediaRequestObject) (api.UploadMediaResponseObject, error) {
	return api.UploadMediadefaultJSONResponse{Body: notImplemented(), StatusCode: 501}, nil
}

func (s *Server) ListMedia(ctx context.Context, _ api.ListMediaRequestObject) (api.ListMediaResponseObject, error) {
	return api.ListMedia200JSONResponse{Items: []api.Media{}}, nil
}

func (s *Server) GetMedia(ctx context.Context, _ api.GetMediaRequestObject) (api.GetMediaResponseObject, error) {
	return api.GetMedia404JSONResponse{NotFoundJSONResponse: api.NotFoundJSONResponse(apiErr("not_found", "media not found"))}, nil
}

func (s *Server) DeleteMedia(ctx context.Context, _ api.DeleteMediaRequestObject) (api.DeleteMediaResponseObject, error) {
	return api.DeleteMediadefaultJSONResponse{Body: notImplemented(), StatusCode: 501}, nil
}

func (s *Server) RetryMedia(ctx context.Context, _ api.RetryMediaRequestObject) (api.RetryMediaResponseObject, error) {
	return api.RetryMediadefaultJSONResponse{Body: notImplemented(), StatusCode: 501}, nil
}

func (s *Server) GetMediaThumbnail(ctx context.Context, _ api.GetMediaThumbnailRequestObject) (api.GetMediaThumbnailResponseObject, error) {
	return api.GetMediaThumbnaildefaultJSONResponse{Body: notImplemented(), StatusCode: 501}, nil
}

func (s *Server) GetMediaOriginal(ctx context.Context, _ api.GetMediaOriginalRequestObject) (api.GetMediaOriginalResponseObject, error) {
	return api.GetMediaOriginaldefaultJSONResponse{Body: notImplemented(), StatusCode: 501}, nil
}
