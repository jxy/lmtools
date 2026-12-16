package auth

import (
	"crypto/subtle"
	"net/http"
	"strings"
	"time"
)

// RequireClientKey consumes incoming credentials before the proxy's
// logging and provider selection. Every supplied credential must agree.
func RequireClientKey(next http.Handler, key string) http.Handler {
	match := func(value string) bool {
		return key != "" && subtle.ConstantTimeCompare([]byte(value), []byte(key)) == 1
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		api, bearer := r.Header.Values("X-Api-Key"), r.Header.Values("Authorization")
		ok := len(api)+len(bearer) > 0
		if len(api) > 0 {
			ok = len(api) == 1 && match(api[0])
		}
		if len(bearer) > 0 {
			scheme, value, _ := strings.Cut(bearer[0], " ")
			ok = ok && len(bearer) == 1 && strings.EqualFold(scheme, "Bearer") && match(value)
		}
		if !ok {
			// An HTTP/1 client may still be waiting to send the body.
			// Avoid a blocking drain before delivering the rejection.
			if r.ProtoMajor == 1 && r.ContentLength != 0 {
				w.Header().Set("Connection", "close")
				_ = http.NewResponseController(w).SetReadDeadline(time.Now())
			}
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "invalid client credential", http.StatusUnauthorized)
			return
		}
		r.Header.Del("Authorization")
		r.Header.Del("X-Api-Key")
		next.ServeHTTP(w, r)
	})
}
