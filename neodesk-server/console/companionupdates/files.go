package companionupdates

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/clientrelease"
	"github.com/neodeskapp/neodesk/neodesk-server/console/companionreleases"
	"github.com/neodeskapp/neodesk/neodesk-server/console/safepath"
)

// LatestAlias is the tag of the newest generic release in the address of
// its files (/api/companion-update/generic/latest/manifest.json), and of the
// list of releases for NeoDesk Headless.
const LatestAlias = "latest"

// HeadlessListFile is the list of releases NeoDesk Headless looks at first.
const HeadlessListFile = "neodesk-desktop-releases.json"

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
	updateFiles{
		texts: signedManifest(signed.Manifest, signed.Signature),
		pkg: func(name string) (*os.File, bool) {
			if !listed(signed.Manifest, name) {
				return nil, false
			}
			return openFile(releases.ResolveAsset(signed.Tag, name))
		},
	}.serve(w, r, name)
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
	updateFiles{
		texts: signedManifest(release.Manifest, release.Signature),
		pkg:   func(name string) (*os.File, bool) { return openFile(release.Files[name]) },
	}.serve(w, r, name)
}

// ServeHeadless answers GET /api/headless-update/{tag}/{name} for NeoDesk
// Headless on a computer that can't reach GitHub, from the release the
// server made ready (clientrelease.PrepareHeadless): under its tag the
// signed list of the release's files, its signature, the manifest of NeoDesk
// Headless and the packages that one lists, and under LatestAlias only the
// list of releases, which names this one. Everything else is 404. No request
// makes the server fetch or read anything else. The device checks what it
// gets against the release key compiled into it.
func (s *Service) ServeHeadless(w http.ResponseWriter, r *http.Request, tag, name string) {
	var release *clientrelease.HeadlessRelease
	if s.opts.Headless != nil {
		release = s.opts.Headless()
	}
	switch {
	case release == nil:
		http.NotFound(w, r)
	case tag == LatestAlias:
		updateFiles{texts: map[string]updateText{HeadlessListFile: {jsonType, headlessList(release)}}}.serve(w, r, name)
	case tag == release.Tag:
		updateFiles{
			texts: map[string]updateText{
				clientrelease.SumsFile:             {plainType, release.Sums},
				clientrelease.SignatureFile:        {plainType, release.Signature},
				clientrelease.HeadlessManifestFile: {jsonType, release.Manifest},
			},
			pkg: release.Package,
		}.serve(w, r, name)
	default:
		http.NotFound(w, r)
	}
}

// headlessList is the list of releases as the updater reads GitHub's. The
// file GitHub has isn't signed, so this one is made from the release that was
// checked and names no other.
func headlessList(release *clientrelease.HeadlessRelease) []byte {
	list, _ := json.Marshal([]map[string]any{{
		"tag_name": release.Tag, "draft": false, "prerelease": strings.Contains(release.Version, "-"),
	}})
	return list
}

// updateFiles are the files of one update: the texts by name, held in
// memory, and the packages, opened by name. Every kind of update is served
// from here, and a name that is neither is 404.
type updateFiles struct {
	texts map[string]updateText
	pkg   func(name string) (f *os.File, ok bool)
}

type updateText struct {
	contentType string
	body        []byte
}

const (
	jsonType  = "application/json"
	plainType = "text/plain; charset=utf-8"
)

// signedManifest are the texts of a Companion's update.
func signedManifest(manifest, signature []byte) map[string]updateText {
	return map[string]updateText{manifestName: {jsonType, manifest}, signatureName: {plainType, signature}}
}

func (f updateFiles) serve(w http.ResponseWriter, r *http.Request, name string) {
	if text, ok := f.texts[name]; ok {
		serveBytes(w, r, name, text.contentType, text.body)
		return
	}
	if f.pkg != nil {
		if file, ok := f.pkg(name); ok {
			defer file.Close()
			serveFile(w, r, name, file)
			return
		}
	}
	http.NotFound(w, r)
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

// openFile opens a package at its path, false for none ("") and for anything
// that is no regular file, a link too.
func openFile(path string) (*os.File, bool) {
	if path == "" {
		return nil, false
	}
	f, err := safepath.OpenRegular(path)
	return f, err == nil
}

// serveFile sends the open file: its size, its time and its bytes are all
// taken from there.
func serveFile(w http.ResponseWriter, r *http.Request, name string, f *os.File) {
	info, err := f.Stat()
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	http.ServeContent(w, r, name, info.ModTime(), f)
}

// Handler serves the update files at their addresses below PathPrefix and
// HeadlessPath, for a listener that has no route table of its own for them
// (the server's API port, api.Server.SetCompanionUpdateFiles).
func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+GenericPath+"{tag}/{name}", func(w http.ResponseWriter, r *http.Request) {
		s.ServeGeneric(w, r, r.PathValue("tag"), r.PathValue("name"))
	})
	mux.HandleFunc("GET "+EmbeddedPath+"{bundle}/{name}", func(w http.ResponseWriter, r *http.Request) {
		s.ServeEmbedded(w, r, r.PathValue("bundle"), r.PathValue("name"))
	})
	mux.HandleFunc("GET "+HeadlessPath+"{tag}/{name}", func(w http.ResponseWriter, r *http.Request) {
		s.ServeHeadless(w, r, r.PathValue("tag"), r.PathValue("name"))
	})
	return mux
}
