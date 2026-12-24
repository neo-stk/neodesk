package companionreleases

import (
	"context"
	"path/filepath"
)

// Installed generic Companions check an update with the Companion release
// key compiled into them, which is the official one (DefaultPublicKey). A
// server whose own key is set (EnvPublicKey) imports releases signed with
// that key, which no generic Companion takes, so it also keeps the official
// releases of DefaultRepo, checked with the official key, in a folder of
// their own, and offers those as updates (Updates).
const (
	officialRootName  = "neodesk-companion-releases-official"
	officialStateFile = "neodesk-companion-auto-import-official.json"
)

// officialPublicKey is the key the official releases are signed with; a
// variable so that tests can sign releases of their own.
var officialPublicKey = DefaultPublicKey

// Updates is the release cache installed generic Companions update from:
// this one when its key is the official one, else the cache of the
// official releases next to it.
func (s *Service) Updates() *Service {
	if s.publicKey() == officialPublicKey {
		return s
	}
	s.officialOnce.Do(func() {
		opts := s.opts
		opts.Repo, opts.PublicKey = DefaultRepo, officialPublicKey
		// The official releases always come from the official GitHub repo,
		// never from a server's configured folder or mirror.
		opts.ImportSourceFunc = nil
		s.official = &Service{opts: opts, root: filepath.Join(filepath.Dir(s.root), officialRootName), stateFile: officialStateFile}
	})
	return s.official
}

// ImportOfficial imports the newest official release for the updates of
// generic Companions, on a server with a key of its own; it does nothing
// on a server with the official key, whose own import takes those. Its
// state is kept apart from the import of the server's own releases. The
// automatic import (auto) does nothing while the server's own automatic
// import is paused; an import by hand runs anyway.
func (s *Service) ImportOfficial(ctx context.Context, auto bool) (*Imported, error) {
	official := s.Updates()
	if official == s || (auto && s.AutoImport().Paused) {
		return nil, nil
	}
	imported, _, err := official.ImportIfDue(ctx)
	return imported, err
}
