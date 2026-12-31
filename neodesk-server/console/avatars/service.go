// Package avatars keeps the profile pictures of console users.
//
// A picture is stored as checked bytes in the table user_avatars and
// served by GET /api/users/{id}/avatar. It comes from the identity
// provider's "picture" claim at a single sign-on (source "oidc", refreshed
// at every sign-in and removed when the claim is gone), from the avatar
// address a user saves in their profile (source "profile") or from a file
// the user uploads in Your account (source "upload"). An uploaded picture
// stays until its owner removes or replaces it: single sign-on does not
// replace it. The console fetches a picture once and serves its own copy,
// so a browser never loads it from somewhere else.
//
// A picture is checked by its type only: the first bytes must be those of
// a PNG, JPEG, WebP or GIF file, the declared type must agree, and the
// file may have 512 KB. It is not decoded, resized or written anew; the
// stored bytes are the bytes that came.
//
// Thumbnail makes a small copy of a picture for the Companion,
// which shows the helper the server vouches for.
package avatars

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/logging"
)

// directoryTTL is how long the list of who has a picture is kept. Every
// write through this service drops it; the time covers writes by another
// process.
const directoryTTL = 30 * time.Second

// Where a stored picture came from: Avatar.Source.
const (
	SourceOIDC    = "oidc"
	SourceProfile = "profile"
	SourceUpload  = "upload"
)

// syncTimeout is the time a sync started with StartOIDCSync may take,
// the fetch and the database together.
const syncTimeout = 30 * time.Second

// Logger takes the warnings of the service. *kit.Logger is one.
type Logger interface {
	Warn(args ...any)
}

// Options are the settings of a Service. The old console had no setting
// for pictures: the limits are fixed.
type Options struct {
	// DB is the console's database.
	DB *store.DB
	// Fetch is the network access of picture fetches and, for tests, other
	// limits. The zero value is what the console uses.
	Fetch FetchOptions
	// Now is the clock of the directory cache. Nil means time.Now.
	Now func() time.Time
	// Logger takes warnings about pictures that could not be stored. Nil
	// logs through the logging package.
	Logger Logger
}

// Service stores and reads profile pictures. It is safe for concurrent
// use.
type Service struct {
	db    *store.DB
	fetch FetchOptions
	now   func() time.Time
	log   Logger

	mu        sync.Mutex
	directory []DirectoryEntry
	cached    bool
	loadedAt  time.Time
	changes   int64 // counts what forget dropped
	pending   map[int64]*pendingSync
	running   sync.WaitGroup
}

type pendingSync struct {
	done   chan struct{}
	result Result
}

// New returns a Service.
func New(opts Options) *Service {
	s := &Service{db: opts.DB, fetch: opts.Fetch, now: opts.Now, log: opts.Logger, pending: map[int64]*pendingSync{}}
	if s.now == nil {
		s.now = time.Now
	}
	if s.log == nil {
		s.log = packageLogger{}
	}
	return s
}

type packageLogger struct{}

func (packageLogger) Warn(args ...any) {
	logging.Logf("Avatar", "WARN: %s", strings.TrimSuffix(fmt.Sprintln(args...), "\n"))
}

// Result says what a sync did. Action is "skipped", "cleared", "stored"
// or "failed"; Code is set for "failed" and names the reason (an Error
// code, the database's code, or "error").
type Result struct {
	Action string
	Code   string
}

func (s *Service) forget() {
	s.mu.Lock()
	s.changes++
	s.cached = false
	s.directory = nil
	s.mu.Unlock()
}

// ResetCache drops the cached list of who has a picture.
func (s *Service) ResetCache() { s.forget() }

// storePicture fetches or decodes a picture, stores it for the user and
// reports whether it did (setUserAvatar).
// A picture of the profile, whose address every account sets, never comes
// from a private network; one from single sign-on may come from the LAN,
// where identity providers often run.
func (s *Service) storePicture(ctx context.Context, userID int64, picture, source string) (bool, error) {
	opts := s.fetch
	opts.RefusePrivate = source == "profile"
	img, err := LoadPicture(ctx, picture, opts)
	if err != nil {
		return false, err
	}
	stored, err := setUserAvatar(ctx, s.db, userID, img, source)
	if err != nil {
		return false, err
	}
	s.forget()
	return stored, nil
}

func failed(err error) Result {
	code := errorCode(err)
	if code == "error" {
		if dbCode := databaseErrorCode(err); dbCode != "" {
			code = dbCode
		}
	}
	return Result{Action: "failed", Code: code}
}

// Claims is the answer of the single sign-on exchange as far as pictures
// go. *goapi.Object is one.
type Claims interface {
	Has(key string) bool
	Get(key string) any
}

// SyncOIDCPicture applies the "picture" field of the single sign-on
// exchange:
//
//   - no field (an older server): nothing changes, "skipped"
//   - an empty field, or one that is no text: the picture that came from
//     single sign-on is removed, "cleared"
//   - an address or a data URL: fetched or decoded and stored, "stored";
//     when that fails the old picture stays and the result is "failed"
//   - either of the last two while the user has a picture they uploaded,
//     also when they do so during the fetch: nothing changes, "skipped"
//
// A failure is logged and never returned as an error: a picture must not
// stop a sign-in.
func (s *Service) SyncOIDCPicture(ctx context.Context, userID int64, exchange Claims) Result {
	if userID == 0 || exchange == nil || !exchange.Has("picture") {
		return Result{Action: "skipped"}
	}
	picture, _ := exchange.Get("picture").(string)
	picture = jsTrim(picture)
	current, err := getUserAvatar(ctx, s.db, userID)
	if err == nil && current != nil && current.Source == SourceUpload {
		return Result{Action: "skipped"}
	}
	if err == nil {
		if picture == "" {
			if _, err = deleteUserAvatar(ctx, s.db, userID, SourceOIDC); err == nil {
				s.forget()
				return Result{Action: "cleared"}
			}
		} else {
			var stored bool
			if stored, err = s.storePicture(ctx, userID, picture, SourceOIDC); stored {
				return Result{Action: "stored"}
			} else if err == nil {
				return Result{Action: "skipped"}
			}
		}
	}
	result := failed(err)
	where := "inline picture"
	if !hasPrefixFold(picture, "data:") {
		where = addressForLog(picture)
	}
	s.log.Warn(fmt.Sprintf("OIDC picture for user %d not stored (%s): %s; %s", userID, result.Code, err.Error(), where))
	return result
}

// StartOIDCSync runs SyncOIDCPicture beside the sign-in that asked for
// it and returns at once. WaitForSync waits for the last sync started for
// a user.
func (s *Service) StartOIDCSync(userID int64, exchange Claims) {
	run := &pendingSync{done: make(chan struct{})}
	s.mu.Lock()
	s.pending[userID] = run
	s.mu.Unlock()
	s.running.Add(1)
	go func() {
		defer s.running.Done()
		ctx, cancel := context.WithTimeout(context.Background(), syncTimeout)
		defer cancel()
		run.result = s.SyncOIDCPicture(ctx, userID, exchange)
		s.mu.Lock()
		if s.pending[userID] == run {
			delete(s.pending, userID)
		}
		s.mu.Unlock()
		close(run.done)
	}()
}

// WaitForSync waits for the sync StartOIDCSync last started for the user
// and returns its result. ok is false when none is running or ctx ends
// first.
func (s *Service) WaitForSync(ctx context.Context, userID int64) (result Result, ok bool) {
	s.mu.Lock()
	run := s.pending[userID]
	s.mu.Unlock()
	if run == nil {
		return Result{}, false
	}
	select {
	case <-run.done:
		return run.result, true
	case <-ctx.Done():
		return Result{}, false
	}
}

// Wait returns when every sync started with StartOIDCSync has ended. The
// console calls it when it stops.
func (s *Service) Wait() { s.running.Wait() }

// SyncProfileAvatarURL applies the avatar address a user saved in their
// profile. An http or https address is fetched and stored ("stored"). An
// empty value removes a picture that came from the profile ("cleared",
// or "skipped" when there was none); a picture from single sign-on stays.
// Anything else is "failed" with the code "invalid_url". Every fetch that
// fails is "failed" with the code "fetch_failed", whatever went wrong, so
// the answer tells nothing about the host the address names; the log
// keeps the reason.
func (s *Service) SyncProfileAvatarURL(ctx context.Context, userID int64, avatarURL string) Result {
	value := jsTrim(avatarURL)
	var err error
	switch {
	case value == "":
		var removed int64
		if removed, err = deleteUserAvatar(ctx, s.db, userID, "profile"); err == nil {
			s.forget()
			if removed > 0 {
				return Result{Action: "cleared"}
			}
			return Result{Action: "skipped"}
		}
	case !hasPrefixFold(value, "http://") && !hasPrefixFold(value, "https://"):
		return Result{Action: "failed", Code: "invalid_url"}
	default:
		if _, err = s.storePicture(ctx, userID, value, "profile"); err == nil {
			return Result{Action: "stored"}
		}
	}
	result := failed(err)
	s.log.Warn(fmt.Sprintf("Profile picture for user %d not stored (%s): %s", userID, result.Code, err.Error()))
	var refusal *Error
	if errors.As(err, &refusal) {
		result.Code = "fetch_failed"
		if _, err := checkURL(value, true); errorCode(err) == "invalid_url" {
			result.Code = "invalid_url"
		}
	}
	return result
}

// SetUploadedPicture stores a picture a user uploaded, in place of any
// picture they had. The bytes are checked like every other picture: PNG,
// JPEG, WebP or GIF by their first bytes, the declared type (when there
// is one) the same, at most MaxAvatarBytes. A refusal is an *Error.
func (s *Service) SetUploadedPicture(ctx context.Context, userID int64, declared string, data []byte) (Picture, error) {
	if userID <= 0 {
		return Picture{}, refuse("invalid_user", "No user")
	}
	if len(data) == 0 {
		return Picture{}, refuse("empty", "Empty picture")
	}
	if len(data) > MaxAvatarBytes {
		return Picture{}, refuse("too_large", "Picture is too large")
	}
	sniffed := SniffImageType(data)
	if sniffed == "" {
		return Picture{}, refuse("not_an_image", "The data is not a PNG, JPEG, WebP or GIF image")
	}
	if declared = normalizeMime(declared); declared != "" && declared != "application/octet-stream" && declared != sniffed {
		return Picture{}, refuse("type_mismatch", "Declared "+declared+" but the data is "+sniffed)
	}
	p := Picture{Image: Image{MimeType: sniffed, Data: data}, Version: ImageVersion(data)}
	if _, err := setUserAvatar(ctx, s.db, userID, p, SourceUpload); err != nil {
		return Picture{}, err
	}
	s.forget()
	return p, nil
}

// RemovePicture removes a user's picture, wherever it came from, and
// reports whether there was one. A picture from single sign-on comes back
// at the next sign-in when the provider still sends one.
func (s *Service) RemovePicture(ctx context.Context, userID int64) (bool, error) {
	n, err := deleteUserAvatar(ctx, s.db, userID, "")
	if err != nil {
		return false, err
	}
	s.forget()
	return n > 0, nil
}

// GetAvatar returns the stored picture of a user, or nil when there is
// none.
func (s *Service) GetAvatar(ctx context.Context, userID int64) (*Avatar, error) {
	return getUserAvatar(ctx, s.db, userID)
}

// Versions tells the version of each user's picture by user id.
type Versions map[int64]string

// Fields returns what a user payload says about the picture: has_avatar
// and avatar_version, which is null without a picture.
func (v Versions) Fields(userID int64) (hasAvatar bool, version store.NullString) {
	if text := v[userID]; text != "" {
		return true, store.NullString{String: text, Valid: true}
	}
	return false, store.NullString{}
}

// loadDirectory returns the list of who has a picture, read from the
// database when the kept one is older than 30 seconds or was dropped. A
// list read while a picture changed is not kept: it may lack the change.
func (s *Service) loadDirectory(ctx context.Context) ([]DirectoryEntry, error) {
	s.mu.Lock()
	if s.cached && s.now().Sub(s.loadedAt) <= directoryTTL {
		entries := s.directory
		s.mu.Unlock()
		return entries, nil
	}
	changes := s.changes
	s.mu.Unlock()
	entries, err := listUserAvatarVersions(ctx, s.db)
	if err != nil {
		return nil, err
	}
	loadedAt := s.now()
	s.mu.Lock()
	if s.changes == changes {
		s.directory, s.cached, s.loadedAt = entries, true, loadedAt
	}
	s.mu.Unlock()
	return entries, nil
}

// GetVersionMap returns the picture version of every user who has one.
func (s *Service) GetVersionMap(ctx context.Context) (Versions, error) {
	entries, err := s.loadDirectory(ctx)
	if err != nil {
		return nil, err
	}
	versions := make(Versions, len(entries))
	for _, e := range entries {
		versions[e.ID] = e.AvatarVersion
	}
	return versions, nil
}

// GetAvatarVersion returns the version of a user's picture. The result is
// null when the user has none, when the id is not a positive number and
// when the list cannot be read.
func (s *Service) GetAvatarVersion(ctx context.Context, userID int64) store.NullString {
	if userID <= 0 {
		return store.NullString{}
	}
	versions, err := s.GetVersionMap(ctx)
	if err != nil {
		return store.NullString{}
	}
	_, version := versions.Fields(userID)
	return version
}

// ListDirectory returns every user with a picture: id, name and version,
// by user id. The slice is shared: do not change it.
func (s *Service) ListDirectory(ctx context.Context) ([]DirectoryEntry, error) {
	return s.loadDirectory(ctx)
}
