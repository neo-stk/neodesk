package listen

import (
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/console/limits"
)

// UpdateFiles is files, the handler of the update files, for a port that
// serves them outside ClientAPI (the server's API port,
// api.Server.SetCompanionUpdateFiles), with the client API port's limits:
// the same number of requests a minute per address
// (limits.CompanionUpdates) and the same time for every 64 KB of an
// answer. clientIP is the client's address.
func UpdateFiles(files http.Handler, clientIP func(*http.Request) string) http.Handler {
	return Deadlines{WriteStall: clientWriteStall}.Wrap(limits.CompanionUpdates(clientIP).Middleware(files))
}
