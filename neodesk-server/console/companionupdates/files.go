package companionupdates

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/companionreleases"
)

// LatestAlias is the tag of the newest generic release in the address of
// its files (/api/companion-update/generic/latest/manifest.json).
const LatestAlias = "latest"

// The files of an update every kind has besides its packages.
const (
	manifestName  = "manifest.json"
	signatureName = "manifest.sig"
)

// ServeGeneric answers GET /api/companion-update/generic/{tag}/{name}
// from the releases generic Companions update from (Releases().Updates()):
// manifest.json is the release's manifest as it was signed, manifest.sig
// its signature, and any other name a package the signed manifest lists.
// Everything else, and a release imported before the import kept the
// signed manifest, is 404. Anyone may load these: the packages are the
// public release's, and the app checks every byte against the signature.
//
// The tag LatestAlias stands for the newest release with its signed
// manifest: the root service of a macOS Companion, which doesn't see the
// heartbeat's answer, loads its updates from there.
func (s *Service) ServeGeneric(w http.ResponseWriter, r *http.Request, tag, name string) {
	releases := s.opts.Releases.Updates()
	var signed companionreleases.Signed
	var ok bool
	if tag == LatestAlias {
		signed, ok = releases.LatestSigned()
	} else {
		signed, ok = releases.SignedRelease(tag)
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	tag = signed.Tag
	switch name {
	case manifestName:
		serveBytes(w, r, name, "application/json", signed.Manifest)
		return
	case signatureName:
		serveBytes(w, r, name, "text/plain; charset=utf-8", signed.Signature)
		return
	}
	if !listed(signed.Manifest, name) {
		http.NotFound(w, r)
		return
	}
	path := releases.ResolveAsset(tag, name)
	if path == "" {
		http.NotFound(w, r)
		return
	}
	serveFile(w, r, name, path)
}

// ServeEmbedded answers GET /api/companion-update/embedded/{bundle}/{name}
// with the manifest, the signature or a package of the build the profile
// hands out. A package another generation of the profile had is 404.
func (s *Service) ServeEmbedded(w http.ResponseWriter, r *http.Request, bundle, name string) {
	if s.opts.Generator == nil {
		http.NotFound(w, r)
		return
	}
	// A generation-qualified address serves the same manifest throughout
	// a rollout even as the profile is rebuilt.
	release, ok, err := s.opts.Generator.EmbeddedUpdate(r.Context(), bundle)
	if separator := strings.LastIndexByte(bundle, '.'); separator > 0 && !ok && err == nil {
		release, ok, err = s.opts.Generator.EmbeddedUpdateGeneration(r.Context(), s.opts.Store, bundle[:separator], bundle[separator+1:])
	}
	if err != nil {
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	switch name {
	case manifestName:
		serveBytes(w, r, name, "application/json", release.Manifest)
		return
	case signatureName:
		serveBytes(w, r, name, "text/plain; charset=utf-8", release.Signature)
		return
	}
	path, ok := release.Files[name]
	if !ok {
		http.NotFound(w, r)
		return
	}
	serveFile(w, r, name, path)
}

// listed reports whether a signed Companion manifest lists a package of
// that name.
func listed(manifest []byte, name string) bool {
	var parsed struct {
		Assets []struct {
			Name string `json:"name"`
		} `json:"assets"`
	}
	if json.Unmarshal(manifest, &parsed) != nil {
		return false
	}
	for _, a := range parsed.Assets {
		if a.Name == name {
			return true
		}
	}
	return false
}

func serveBytes(w http.ResponseWriter, r *http.Request, name, contentType string, body []byte) {
	w.Header().Set("Content-Type", contentType)
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(body))
}

func serveFile(w http.ResponseWriter, r *http.Request, name, path string) {
	f, err := os.Open(path)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	http.ServeContent(w, r, name, info.ModTime(), f)
}

// Handler serves the update files at their addresses below PathPrefix,
// for a listener that has no route table of its own for them (the
// server's API port, api.Server.SetCompanionUpdateFiles).
func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+GenericPath+"{tag}/{name}", func(w http.ResponseWriter, r *http.Request) {
		s.ServeGeneric(w, r, r.PathValue("tag"), r.PathValue("name"))
	})
	mux.HandleFunc("GET "+EmbeddedPath+"{bundle}/{name}", func(w http.ResponseWriter, r *http.Request) {
		s.ServeEmbedded(w, r, r.PathValue("bundle"), r.PathValue("name"))
	})
	return mux
}
