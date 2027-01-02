package webui

import (
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// fileSystem is the file access a Host needs. Every file it reads or sends
// goes through it.
type fileSystem interface {
	Stat(name string) (fs.FileInfo, error)
	Open(name string) (io.ReadSeekCloser, error)
	ReadFile(name string) ([]byte, error)
}

type osFiles struct{}

func (osFiles) Stat(name string) (fs.FileInfo, error)       { return os.Stat(name) }
func (osFiles) Open(name string) (io.ReadSeekCloser, error) { return os.Open(name) }
func (osFiles) ReadFile(name string) ([]byte, error)        { return os.ReadFile(name) }

// noFiles is the file system of a Host without a build directory.
type noFiles struct{}

func (noFiles) Stat(string) (fs.FileInfo, error)       { return nil, fs.ErrNotExist }
func (noFiles) Open(string) (io.ReadSeekCloser, error) { return nil, fs.ErrNotExist }
func (noFiles) ReadFile(string) ([]byte, error)        { return nil, fs.ErrNotExist }

// httpError is a request that Handle could not serve and that is answered
// like a failure of the server (ServerError) with its own status.
type httpError struct {
	status  int
	message string
	// cause is the error the message was taken from, if any
	cause error
}

func (e *httpError) Error() string { return e.message }

func (e *httpError) Unwrap() error { return e.cause }

func decodeFailure(param string) *httpError {
	return &httpError{status: http.StatusBadRequest, message: "Failed to decode param '" + param + "'"}
}

// hashedDir is the folder of the build's hashed files.
const hashedDir = "_ui/immutable"

// immutableTypes are the content types of hashed build output.
var immutableTypes = map[string]string{
	".js":    "application/javascript; charset=utf-8",
	".css":   "text/css; charset=utf-8",
	".json":  "application/json; charset=utf-8",
	".svg":   "image/svg+xml",
	".woff2": "font/woff2",
	".png":   "image/png",
	".wasm":  "application/wasm",
}

var (
	wantsBrotli = regexp.MustCompile(`\bbr\b`)
	wantsGzip   = regexp.MustCompile(`\bgzip\b`)
	upPath      = regexp.MustCompile(`(?:^|[\\/])\.\.(?:[\\/]|$)`)
)

// inBuild turns a slash-separated path into the name of a file in the
// build directory. It refuses what could name something else on any system
// this runs on: a backslash, a NUL, a path that leaves the directory, and
// on Windows a device or a drive.
func (h *Host) inBuild(rel string) (string, bool) {
	if rel == "" || strings.ContainsAny(rel, "\\\x00") || !filepath.IsLocal(filepath.FromSlash(rel)) {
		return "", false
	}
	return filepath.Join(h.dir, filepath.FromSlash(rel)), true
}

// serveImmutable answers a GET for hashed build output. rel is the request
// path without the base, not decoded: these files have plain names. The
// precompressed copy of the file (.br, then .gz) is sent when the browser
// names its encoding in Accept-Encoding and the copy exists.
//
// It answers false, with no header set, when there is no such file; a
// directory is no file, also with a slash at the end. A path whose dot
// segments lead out of the hashed files gets an empty 404: the build's
// other files are not sent with the year-long caching, and index.html
// only comes from the page handler.
func (h *Host) serveImmutable(w http.ResponseWriter, r *http.Request, rel string) (bool, *httpError) {
	root := strings.TrimSuffix(filepath.ToSlash(h.dir), "/")
	full := path.Clean(root + "/" + rel)
	inside, ok := strings.CutPrefix(full, root+"/")
	if !ok || !(asciiEqualFold(inside, hashedDir) || hasPrefixFold(inside, hashedDir+"/")) {
		endEmpty(w, r, http.StatusNotFound)
		return true, nil
	}
	if strings.HasSuffix(rel, "/") {
		return false, nil
	}

	type candidate struct{ suffix, encoding string }
	var candidates []candidate
	accept := strings.Join(r.Header.Values("Accept-Encoding"), ", ")
	if wantsBrotli.MatchString(accept) {
		candidates = append(candidates, candidate{".br", "br"})
	}
	if wantsGzip.MatchString(accept) {
		candidates = append(candidates, candidate{".gz", "gzip"})
	}
	candidates = append(candidates, candidate{"", ""})

	contentType, ok := immutableTypes[Extname(full)]
	if !ok {
		contentType = "application/octet-stream"
	}
	for _, c := range candidates {
		name, ok := h.inBuild(inside + c.suffix)
		if !ok {
			continue
		}
		info, err := h.files.Stat(name)
		if err != nil {
			continue
		}
		if info.IsDir() {
			return false, nil
		}
		header := w.Header()
		header.Set("Content-Type", contentType)
		header.Set("Cache-Control", "public, max-age=31536000, immutable")
		header.Set("Vary", "Accept-Encoding")
		if c.encoding != "" {
			header.Set("Content-Encoding", c.encoding)
		}
		if base := filepath.Base(name); strings.HasPrefix(base, ".") && len(base) > 1 {
			return true, &httpError{status: http.StatusNotFound, message: "Not Found"}
		}
		h.static.Send(w, r, name, info)
		return true, nil
	}
	return false, nil
}

// serveStatic answers a GET for one of the other files of the build. decoded
// is the request path without the base, percent-decoded. It answers false
// when there is no such file, for a directory, for a name that starts with
// a dot, and for a path that leaves the build.
func (h *Host) serveStatic(w http.ResponseWriter, r *http.Request, decoded string) (bool, *httpError) {
	if strings.ContainsRune(decoded, 0) {
		return false, nil
	}
	rel := path.Clean("./" + decoded)
	if upPath.MatchString(rel) || strings.HasSuffix(decoded, "/") {
		return false, nil
	}
	if base := path.Base(rel); len(base) > 1 && base[0] == '.' {
		return false, nil
	}
	name, ok := h.inBuild(rel)
	if !ok {
		return false, nil
	}
	info, err := h.files.Stat(name)
	if err != nil {
		if httpx.NoSuchFile(err) {
			return false, nil
		}
		return true, &httpError{status: http.StatusInternalServerError, message: err.Error(), cause: err}
	}
	if info.IsDir() {
		return false, nil
	}
	// The file's own rule replaces the one the steps before have set
	cacheControl := "public, max-age=3600"
	if strings.HasSuffix(name, "version.json") {
		cacheControl = "no-cache"
	}
	w.Header().Set("Cache-Control", cacheControl)
	h.static.Send(w, r, name, info)
	return true, nil
}
