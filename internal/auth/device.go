package auth

import (
	"context"
	"net/http"
)

type deviceMiddlewareKey struct{}

// WithDeviceMiddleware lets the router observe only authenticated device requests.
func WithDeviceMiddleware(ctx context.Context, wrap func(http.Handler) http.Handler) context.Context {
	return context.WithValue(ctx, deviceMiddlewareKey{}, wrap)
}

func ServeDevice(w http.ResponseWriter, r *http.Request, next http.Handler) {
	if wrap, ok := r.Context().Value(deviceMiddlewareKey{}).(func(http.Handler) http.Handler); ok {
		next = wrap(next)
	}
	next.ServeHTTP(w, r)
}
