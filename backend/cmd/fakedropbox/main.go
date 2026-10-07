// Command fakedropbox runs an in-memory fake of the Dropbox API for offline
// development and end-to-end testing. It auto-approves OAuth requests.
//
// Point the backend at it with:
//
//	DROPBOX_APP_KEY=test-key DROPBOX_APP_SECRET=test-secret
//	DROPBOX_AUTHORIZE_URL=http://localhost:8090/oauth2/authorize
//	DROPBOX_API_URL=http://localhost:8090 DROPBOX_CONTENT_URL=http://localhost:8090
package main

import (
	"flag"
	"log/slog"
	"net/http"
	"os"
	"time"

	"unicloud/internal/provider/dropbox/dropboxtest"
)

func main() {
	addr := flag.String("addr", "localhost:8090", "listen address")
	flag.Parse()

	fake := dropboxtest.New()
	fake.BaseURL = "http://" + *addr
	mux := http.NewServeMux()
	// Test controls, handy for exercising error paths by hand.
	mux.HandleFunc("POST /_control/revoke", func(w http.ResponseWriter, r *http.Request) {
		fake.RevokeAll()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.Handle("/", fake)

	slog.Info("fake dropbox listening", "addr", *addr)
	srv := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	if err := srv.ListenAndServe(); err != nil {
		slog.Error("fakedropbox", "err", err)
		os.Exit(1)
	}
}
