package httpx

import (
	"context"
	"net/http"
)

// ClientAPIPath is where the console's own port answers the client API as
// well (console/clientapipath.go), so a client's API address can be
// "https://<host>/client-api".
const ClientAPIPath = "/client-api"

type underClientAPIPath struct{}

// WithClientAPIPath marks a request that came to ClientAPIPath and goes on
// without it. Only the console sets the mark, and it stays in this process:
// nothing a client sends can carry it.
func WithClientAPIPath(ctx context.Context) context.Context {
	return context.WithValue(ctx, underClientAPIPath{}, true)
}

// UnderClientAPIPath reports whether the request came to ClientAPIPath.
func UnderClientAPIPath(r *http.Request) bool {
	under, _ := r.Context().Value(underClientAPIPath{}).(bool)
	return under
}

// SignedPaths are the paths a client may have signed for r, which the server
// sees at path. A client signs the path of the address it calls; under
// ClientAPIPath that has the prefix, which the console has cut off.
func SignedPaths(r *http.Request, path string) []string {
	if UnderClientAPIPath(r) {
		return []string{ClientAPIPath + path, path}
	}
	return []string{path}
}
