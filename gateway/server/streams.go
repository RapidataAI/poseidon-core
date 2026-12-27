package server

import (
	"context"
	"net/http"
	"strings"
)

// endStreamsOnShutdown ends every event-stream GET when srv starts shutting down: http.Server.Shutdown
// waits for open requests, and a stream stays open until its client leaves.
func endStreamsOnShutdown(srv *http.Server, next http.Handler) http.Handler {
	streams, endStreams := context.WithCancel(context.Background())
	srv.RegisterOnShutdown(endStreams)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
			next.ServeHTTP(w, r)
			return
		}
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		stop := context.AfterFunc(streams, cancel)
		defer stop()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
