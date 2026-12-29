// Package recordings keeps the recordings of remote sessions on the
// server: the browser viewer uploads its recording in pieces while the
// session runs, the NeoDesk app on a computer uploads the recording it
// makes of a session (the RustDesk record upload, POST /api/record), and
// the console lists, plays, downloads and deletes them.
//
// A recording is a row in recording_recordings and its pieces: the bytes
// of the file in order, each piece one object on the storage (a folder
// beside the database, or an S3-compatible bucket). Each piece is sealed
// on its own with the recordings key (AES-256-GCM), so a seek reads only
// the pieces it needs and an upload that broke off goes on from the last
// piece the server has. A piece can be replaced at the start of the file
// (the "head"): the app rewrites the file's header when the recording
// ends, and the server writes the length of a browser recording into its
// header so a player can seek in it.
//
// Rules decide whether sessions are recorded: off, on request or always,
// for the server, an organization, a device group and a device
// (rules.go). The retention is per organization; a size cap stops new
// recordings before the storage fills, with a warning before that.
package recordings

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/neodeskapp/neodesk/neodesk-server/humanize"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/diskfree"
)

// MaxPiece is the largest piece an upload sends at once.
const MaxPiece = 16_000_000

// maxStoredPiece is the largest object a piece becomes on the storage.
const maxStoredPiece = MaxPiece + 1024

// MaxHead is the largest head that replaces the start of a recording: the
// apps send the first 1024 bytes of their file.
const MaxHead = 1024

// headWait is how long after its last piece a recording the server ended
// itself still goes on, or takes the head the app closes its file with
// (takesMore).
const headWait = 24 * time.Hour

// The states of a recording.
const (
	StateRecording   = "recording"
	StateFinished    = "finished"
	StateInterrupted = "interrupted"
	// StateUnrecorded: the session ran without a recording because the
	// computer doesn't allow recording ("Allow recording session" off),
	// which wins over the rules. The row keeps that on record.
	StateUnrecorded = "unrecorded"
	// stateDeleting: the recording is deleted for everyone, and its pieces
	// are still on the storage. No list or read answers it, no hold can be
	// set on it, and the sweep goes on until the pieces are gone. last_ms
	// is when their removal was last tried.
	stateDeleting = "deleting"
)

// notDeletingSQL selects the recordings that aren't deleted.
const notDeletingSQL = `state <> '` + stateDeleting + `'`

// The kinds of session a recording records.
const (
	KindScreen   = "screen"   // the browser viewer on a NeoDesk computer
	KindRDP      = "rdp"      // the browser viewer on an RDP target
	KindVNC      = "vnc"      // the browser viewer on a VNC target
	KindMesh     = "mesh"     // the browser viewer on a MeshAgent
	KindTerminal = "terminal" // a terminal session, recorded as text with timing
	KindClient   = "client"   // the NeoDesk app on the computer recorded it
)

// ValidKind says the browser may start a recording of this kind.
func ValidKind(kind string) bool {
	switch kind {
	case KindScreen, KindRDP, KindVNC, KindMesh, KindTerminal:
		return true
	}
	return false
}

// Recording is one recording.
type Recording struct {
	ID         string `json:"id"`
	OrgID      string `json:"org_id"`
	DeviceID   string `json:"device_id"`
	DeviceName string `json:"device_name"`
	// SessionID is the connection session (peer_connection_sessions) the
	// recording belongs to, nil when the server knows none.
	SessionID  *int64           `json:"session_id"`
	Kind       string           `json:"kind"`
	Source     string           `json:"source"`
	Format     string           `json:"format"`
	Mime       string           `json:"mime"`
	UserID     *int64           `json:"user_id"`
	Username   string           `json:"username"`
	Mode       string           `json:"mode"`
	State      string           `json:"state"`
	StartedMS  httpx.MilliTime  `json:"started_at"`
	EndedMS    *httpx.MilliTime `json:"ended_at"`
	LastMS     httpx.MilliTime  `json:"last_data_at"`
	DurationMS int64            `json:"duration_ms"`
	// Size is the bytes of the file a player gets.
	Size int64 `json:"size_bytes"`
	// Stored is the bytes on the storage, sealing included.
	Stored    int64  `json:"stored_bytes"`
	Encrypted bool   `json:"encrypted"`
	Storage   string `json:"storage"`
	EndReason string `json:"end_reason"`
	// GuestLink is the guest access link whose session this is, "" for an
	// account's (the account is the link's maker)
	GuestLink string `json:"guest_link"`
	// Held: the recording is under a legal hold and is not deleted, by
	// the retention or by anyone, until the hold is lifted. HoldMS is when
	// the hold was set, HoldReason why, HoldBy and HoldByID the account
	// that set it.
	Held       bool             `json:"held"`
	HoldMS     *httpx.MilliTime `json:"held_at"`
	HoldReason string           `json:"hold_reason"`
	HoldBy     string           `json:"hold_by"`
	HoldByID   *int64           `json:"hold_by_id"`

	// what the service needs and the API doesn't answer
	plain        int64
	headLen      int64
	headReplaces int64
	Location     string `json:"-"`
	KeyID        string `json:"-"`
	ClientFile   string `json:"-"`
	tokenHash    string
}

// Refusal is why the service refuses a request: a code for the API, the
// HTTP status and the English text.
type Refusal struct {
	Code    string
	Status  int
	English string
}

func (r *Refusal) Error() string { return r.English }

// The refusals.
var (
	ErrOff = &Refusal{"recording_off", http.StatusConflict,
		"Recording is off for this computer."}
	ErrStorageFull = &Refusal{"recording_storage_full", http.StatusInsufficientStorage,
		"The recording storage is full. Delete recordings or raise the size cap in Settings, Device defaults, Recording."}
	ErrStorageUnreachable = &Refusal{"recording_storage_unreachable", http.StatusServiceUnavailable,
		"The server can't write to the recording storage. Check the storage in Settings, Device defaults, Recording."}
	ErrNotFound = &Refusal{"recording_not_found", http.StatusNotFound,
		"This recording doesn't exist or was deleted."}
	ErrEnded = &Refusal{"recording_ended", http.StatusConflict,
		"This recording has ended and takes no more pieces."}
	ErrPieceOrder = &Refusal{"recording_piece_order", http.StatusConflict,
		"This piece doesn't follow the last piece the server has. Send the pieces from the size the server answers."}
	ErrNotSealed = &Refusal{"recording_not_sealed", http.StatusConflict,
		"This computer seals its recordings, so the server takes none of it that isn't sealed."}
	ErrPieceSize = &Refusal{"recording_piece_too_large", http.StatusRequestEntityTooLarge,
		"A piece can have at most " + humanize.System(time.UTC).Bytes(MaxPiece) + "."}
	ErrNotYours = &Refusal{"recording_not_yours", http.StatusForbidden,
		"Only the session that started this recording can add to it."}
	ErrHeld = &Refusal{"recording_held", http.StatusConflict,
		"This recording is under a legal hold and can't be deleted. Lift the hold first."}
	ErrNotHeld = &Refusal{"recording_not_held", http.StatusConflict,
		"This recording has no legal hold."}
	ErrHoldReason = &Refusal{"recording_hold_reason", http.StatusBadRequest,
		"Say why the recording is held, in at most 500 characters."}
	ErrUnreadable = &Refusal{"recording_unreadable", http.StatusConflict,
		"This recording can't be opened on this server: its pieces are missing or were encrypted with another recordings key. Put back recordings.key and the recordings folder of the server that made it."}
	ErrKeyMissing = &Refusal{"recording_key_missing", http.StatusServiceUnavailable,
		"The recordings key can't be read, so recordings can't be encrypted. Check the file recordings.key beside the database."}
)

// IsRefusal returns the refusal inside err, nil for another error.
func IsRefusal(err error) *Refusal {
	var r *Refusal
	if errors.As(err, &r) {
		return r
	}
	return nil
}

// Options make a Service.
type Options struct {
	// KeyPath is the recordings key file; "" leaves recordings unsealed.
	KeyPath string
	// DefaultFolder is the folder beside the database.
	DefaultFolder string
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// HTTPClient talks to S3; nil is a client with a two minute timeout.
	HTTPClient *http.Client
	// S3 makes the S3 storage of a configuration (tests); nil is NewS3.
	S3 func(S3Config) Storage
	// Warn logs a problem.
	Warn func(args ...any)
}

// Service keeps the recordings.
type Service struct {
	db            *store.DB
	key           *Key
	keyErr        error
	keyPath       string
	defaultFolder string
	now           func() time.Time
	httpClient    *http.Client
	s3Factory     func(S3Config) Storage
	warn          func(args ...any)
	// disk is the room left on a folder's disk and its size (diskfree.Bytes)
	disk func(dir string) (free, size int64, err error)

	mu      sync.Mutex
	rooms   map[string]diskRoom // by folder (room)
	over    overList            // the last answer of overShare
	probeOK time.Time           // when the storage last took a probe
	locks   map[string]*sync.Mutex

	// afterHoldCheck, when a test sets it, runs in Delete and EraseAccount
	// between the hold check and the change
	afterHoldCheck func()
}

// New returns the service. A key file that can't be read or made leaves
// the service without a key: new recordings are refused while encryption
// is on (ErrKeyMissing), and sealed ones can't be played.
func New(db *store.DB, o Options) *Service {
	s := &Service{
		db:            db,
		keyPath:       o.KeyPath,
		defaultFolder: o.DefaultFolder,
		now:           o.Now,
		httpClient:    o.HTTPClient,
		s3Factory:     o.S3,
		warn:          o.Warn,
		disk:          diskfree.Bytes,
		rooms:         map[string]diskRoom{},
		locks:         map[string]*sync.Mutex{},
	}
	if s.now == nil {
		s.now = time.Now
	}
	if s.warn == nil {
		s.warn = func(...any) {}
	}
	if o.KeyPath != "" {
		s.key, s.keyErr = LoadOrCreateKey(o.KeyPath)
		if s.keyErr != nil {
			s.warn("Recordings key:", s.keyErr.Error())
		}
	}
	return s
}

// lock is the lock of one recording, so the pieces of one upload are
// taken one after another.
func (s *Service) lock(id string) func() {
	s.mu.Lock()
	l, ok := s.locks[id]
	if !ok {
		l = &sync.Mutex{}
		s.locks[id] = l
	}
	s.mu.Unlock()
	l.Lock()
	return l.Unlock
}

func (s *Service) forgetProbe() {
	s.mu.Lock()
	s.probeOK = time.Time{}
	s.mu.Unlock()
}

// checkStorage probes the storage, at most once a minute while it works.
func (s *Service) checkStorage(ctx context.Context, st Storage) error {
	s.mu.Lock()
	fresh := !s.probeOK.IsZero() && s.now().Sub(s.probeOK) < time.Minute
	s.mu.Unlock()
	if fresh {
		return nil
	}
	if err := st.Check(ctx); err != nil {
		return err
	}
	s.mu.Lock()
	s.probeOK = s.now()
	s.mu.Unlock()
	return nil
}

// Start is what a new recording records.
type Start struct {
	DeviceID   string
	DeviceName string
	OrgID      string
	SessionID  *int64
	Kind       string
	Source     string // "browser" or "client"
	Format     string // "webm", "mp4" or "cast"
	Mime       string
	UserID     *int64
	Username   string
	Mode       string
	ClientFile string
	// GuestLink and UploadTokenHash: a guest link's session uploads with
	// its own token, kept as its SHA-256 (A297)
	GuestLink       string
	UploadTokenHash string
}

// ready checks that a recording can start now: the key when encryption
// is on, the size cap, and a write to the storage (probed at most once a
// minute while it works).
func (s *Service) ready(ctx context.Context) (Storage, string, Settings, error) {
	st, location, set, err := s.current(ctx)
	if err != nil {
		s.warn("Recording storage:", err.Error())
		return nil, "", set, ErrStorageUnreachable
	}
	if set.Encrypt && s.key == nil {
		return nil, "", set, ErrKeyMissing
	}
	if set.CapBytes > 0 {
		used, err := s.usedBytes(ctx)
		if err != nil {
			return nil, "", set, err
		}
		if used >= set.CapBytes {
			return nil, "", set, ErrStorageFull
		}
	}
	if err := s.checkStorage(ctx, st); err != nil {
		s.warn("Recording storage check failed:", err.Error())
		return nil, "", set, ErrStorageUnreachable
	}
	if s.diskFull(st) {
		return nil, "", set, ErrStorageFull
	}
	return st, location, set, nil
}

// Recordings leave room on the disk of their folder, which often holds the
// server's database too: MinFree, or a twentieth of a smaller disk.
const MinFree = 500 << 20

// diskRoom is the room a disk has for recordings, below 0 when it is full.
// known is false for a disk that doesn't say. It is asked again after
// diskRoomFor, not for every piece: a network folder answers slowly.
type diskRoom struct {
	at    time.Time
	bytes int64
	known bool
}

const diskRoomFor = 5 * time.Second

// room is the room for recordings on the disk of a folder. A bucket has none
// that is known, nor a disk of size 0: some mounts answer that.
func (s *Service) room(st Storage) (int64, bool) {
	folder, ok := st.(*Folder)
	if !ok {
		return 0, false
	}
	now := s.now()
	s.mu.Lock()
	r, asked := s.rooms[folder.Root]
	s.mu.Unlock()
	if !asked || now.Sub(r.at) >= diskRoomFor {
		free, size, err := s.disk(folder.Root)
		r = diskRoom{now, free - min(MinFree, size/20), err == nil && size > 0}
		s.mu.Lock()
		s.rooms[folder.Root] = r
		s.mu.Unlock()
	}
	return r.bytes, r.known
}

// diskFull reports whether the disk of a folder has no room for recordings.
func (s *Service) diskFull(st Storage) bool {
	left, known := s.room(st)
	return known && left < 0
}

// Ready says whether the computer could upload a recording now; the refusal
// when not. The NeoDesk app asks it before a session that must be recorded.
func (s *Service) Ready(ctx context.Context, deviceID string) error {
	st, location, set, err := s.ready(ctx)
	if err != nil {
		return err
	}
	return s.checkShare(ctx, st, location, set, deviceID)
}

// Begin makes a recording: it checks the size cap and that the storage
// takes a write, and answers the new recording. A computer's upload also
// needs room in its share of the storage (checkShare), unless it goes on with
// one that runs (uploading).
func (s *Service) Begin(ctx context.Context, in Start) (*Recording, error) {
	st, location, set, err := s.ready(ctx)
	if err != nil {
		return nil, err
	}
	if in.Source == "client" {
		goesOn, err := s.uploading(ctx, in.DeviceID)
		if err == nil && !goesOn {
			err = s.checkShare(ctx, st, location, set, in.DeviceID)
		}
		if err != nil {
			return nil, err
		}
	}
	now := s.now().UnixMilli()
	r := &Recording{
		ID:         randomHex(16),
		OrgID:      in.OrgID,
		DeviceID:   in.DeviceID,
		DeviceName: in.DeviceName,
		SessionID:  in.SessionID,
		Kind:       in.Kind,
		Source:     in.Source,
		Format:     in.Format,
		Mime:       in.Mime,
		UserID:     in.UserID,
		Username:   in.Username,
		Mode:       in.Mode,
		State:      StateRecording,
		StartedMS:  httpx.MilliTime(now),
		LastMS:     httpx.MilliTime(now),
		Storage:    st.Kind(),
		Location:   location,
		ClientFile: in.ClientFile,
		GuestLink:  in.GuestLink,
		tokenHash:  in.UploadTokenHash,
	}
	if set.Encrypt {
		r.KeyID = s.key.ID
		r.Encrypted = true
	}
	_, err = s.db.Exec(ctx, `INSERT INTO recording_recordings (id, org_id, device_id, device_name, session_id, kind, source,
		format, mime, user_id, username, mode, state, started_ms, last_ms, storage, location, key_id, client_file,
		guest_link, upload_token_hash)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.OrgID, r.DeviceID, r.DeviceName, nullable(r.SessionID), r.Kind, r.Source, r.Format, r.Mime,
		nullable(r.UserID), r.Username, r.Mode, r.State, r.StartedMS, r.LastMS, r.Storage, r.Location, r.KeyID, r.ClientFile,
		r.GuestLink, r.tokenHash)
	if err != nil {
		return nil, fmt.Errorf("recordings: begin: %w", err)
	}
	return r, nil
}

func nullable(v *int64) any {
	if v == nil {
		return nil
	}
	return *v
}

func pieceName(id string, pos int64) string { return fmt.Sprintf("%s/p/%015d", id, pos) }
func headName(id string) string             { return id + "/head" }

func (s *Service) seal(r *Recording, name string, plain []byte) ([]byte, error) {
	if r.KeyID == "" {
		return plain, nil
	}
	if s.key == nil {
		return nil, ErrKeyMissing
	}
	return s.key.Seal(r.ID, name, plain)
}

func (s *Service) open(r *Recording, name string, stored []byte) ([]byte, error) {
	if r.KeyID == "" {
		return stored, nil
	}
	if s.key == nil {
		return nil, ErrKeyMissing
	}
	if r.KeyID != s.key.ID {
		return nil, ErrWrongKey
	}
	return s.key.Open(r.ID, name, stored)
}

// takesMore reports whether the server ended a computer's recording itself, for
// lack of pieces (Sweep), so that the computer can still go on with it or close
// it: within headWait of its last piece, without its head and without a legal
// hold. One that ended in any other way stays as it is.
func (s *Service) takesMore(r *Recording) bool {
	return r.State == StateInterrupted && r.Source == "client" && r.headLen == 0 && !r.Held &&
		s.now().Sub(time.UnixMilli(int64(r.LastMS))) <= headWait
}

// goOnSQL makes a recording one that runs, also again, with its length up to
// now twice as arguments. The length of an earlier end counts no more: the
// next one counts from the start again (Finish).
const goOnSQL = `duration_ms = CASE WHEN state = '` + StateRecording + `' AND duration_ms > ? THEN duration_ms ELSE ? END,
	state = '` + StateRecording + `', ended_ms = NULL, end_reason = ''`

// mayGoOnSQL leaves out a recording that got a legal hold after its end.
const mayGoOnSQL = `(state = '` + StateRecording + `' OR ` + notHeldSQL + `)`

// signOfLife lets the recording of a computer go on that has nothing new to
// send, as while the picture stands still: it counts as a piece for the sweep.
// It does so as long as the session can still run, so an app that forgot to
// close a recording doesn't hold it open: a session of the computer is open,
// or the recording's own ended only because the server lost sight of the
// computer.
func (s *Service) signOfLife(ctx context.Context, r *Recording) (*Recording, error) {
	res, err := s.db.Exec(ctx, `UPDATE recording_recordings SET last_ms = ?, `+goOnSQL+` WHERE id = ? AND state = ? AND source = 'client' AND `+mayGoOnSQL+` AND EXISTS (
		SELECT 1 FROM peer_connection_sessions c WHERE c.host_id = recording_recordings.device_id
			AND (c.ended_at IS NULL OR c.id = recording_recordings.session_id AND c.end_reason = ?))`,
		s.now().UnixMilli(), 0, 0, r.ID, r.State, db.SessionEndHostOffline)
	if err != nil && !missingTable(err) {
		return nil, fmt.Errorf("recordings: sign of life: %w", err)
	}
	var n int64
	if err == nil {
		n, _ = res.RowsAffected()
	}
	if n == 0 && r.State != StateRecording {
		return nil, ErrEnded
	}
	return s.Get(ctx, r.ID)
}

// AddPiece stores the piece of a recording that starts at pos, the size
// the server has. mediaMS is the recording's length up to the piece's
// end, 0 when the sender doesn't know it. A piece sent again (same place,
// same length) is taken as stored. Any other place is refused with
// ErrPieceOrder; Size of the recording says where to go on. No data at that
// place is a sign of life (signOfLife). A piece at the end of a recording that
// takesMore lets it go on.
func (s *Service) AddPiece(ctx context.Context, r *Recording, pos int64, data []byte, mediaMS int64) (*Recording, error) {
	if len(data) > MaxPiece {
		return nil, ErrPieceSize
	}
	unlock := s.lock(r.ID)
	defer unlock()
	cur, err := s.Get(ctx, r.ID)
	if err != nil {
		return nil, err
	}
	if stored, err := s.hasPiece(ctx, r.ID, pos, len(data)); err != nil {
		return nil, err
	} else if stored {
		return cur, nil
	}
	if cur.State != StateRecording && !s.takesMore(cur) {
		return nil, ErrEnded
	}
	if pos != cur.plain {
		return nil, ErrPieceOrder
	}
	if len(data) == 0 {
		return s.signOfLife(ctx, cur)
	}
	set, err := s.Settings(ctx)
	if err != nil {
		return nil, err
	}
	if set.CapBytes > 0 {
		used, err := s.usedBytes(ctx)
		if err != nil {
			return nil, err
		}
		if used+int64(len(data)) > set.CapBytes {
			return nil, ErrStorageFull
		}
	}
	st, err := s.storageOf(ctx, cur)
	if err != nil {
		return nil, ErrStorageUnreachable
	}
	if s.diskFull(st) {
		return nil, ErrStorageFull
	}
	name := pieceName(r.ID, pos)
	sealed, err := s.seal(cur, name, data)
	if err != nil {
		return nil, err
	}
	if err := st.Put(ctx, name, sealed); err != nil {
		s.warn("Recording piece not stored:", err.Error())
		s.forgetProbe()
		return nil, ErrStorageUnreachable
	}
	now := s.now().UnixMilli()
	err = s.db.InTx(ctx, func(tx *store.Tx) error {
		res, err := tx.Exec(ctx, `UPDATE recording_recordings SET size = size + ?, stored = stored + ?, last_ms = ?, `+goOnSQL+`
			WHERE id = ? AND size = ? AND state = ? AND `+mayGoOnSQL,
			len(data), len(sealed), now, mediaMS, mediaMS, r.ID, pos, cur.State)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrPieceOrder
		}
		_, err = tx.Exec(ctx, `INSERT INTO recording_pieces (recording_id, pos, length, stored, media_ms) VALUES (?, ?, ?, ?, ?)`,
			r.ID, pos, len(data), len(sealed), mediaMS)
		return err
	})
	if errors.Is(err, ErrPieceOrder) {
		// Another server on this database may have stored the same piece since
		if stored, err := s.hasPiece(ctx, r.ID, pos, len(data)); err != nil {
			return nil, err
		} else if stored {
			return s.Get(ctx, r.ID)
		}
		return nil, ErrPieceOrder
	}
	if err != nil {
		return nil, fmt.Errorf("recordings: add piece: %w", err)
	}
	return s.Get(ctx, r.ID)
}

// hasPiece reports whether the recording has a piece of this length at pos.
func (s *Service) hasPiece(ctx context.Context, id string, pos int64, length int) (bool, error) {
	var have int64
	err := s.db.QueryRow(ctx, `SELECT length FROM recording_pieces WHERE recording_id = ? AND pos = ?`, id, pos).Scan(&have)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("recordings: read a piece: %w", err)
	}
	return have == int64(length), nil
}

// SetHead replaces the first `replaces` bytes of the recording with
// data. The NeoDesk app rewrites the header of its file this way when the
// recording ends (the RustDesk "tail"); data and replaces have the same
// length there. A recording that has ended refuses it with ErrEnded, and
// takes only the head it already has, sent again after a lost answer. One
// the server ended itself for lack of pieces takes the head the app closes its
// file with once (takesMore).
func (s *Service) SetHead(ctx context.Context, r *Recording, data []byte, replaces int64) error {
	if len(data) > MaxHead || replaces < 0 {
		return ErrPieceSize
	}
	unlock := s.lock(r.ID)
	defer unlock()
	cur, err := s.Get(ctx, r.ID)
	if err != nil {
		return err
	}
	if cur.State != StateRecording && !s.takesMore(cur) {
		if same, err := s.hasHead(ctx, cur, data, replaces); err != nil || same {
			return err
		}
		return ErrEnded
	}
	if replaces > cur.plain {
		return ErrPieceOrder
	}
	return s.setHead(ctx, cur, data, replaces)
}

// hasHead reports whether data is the head the recording has, as it was
// sent or with the length Finish wrote into it.
func (s *Service) hasHead(ctx context.Context, cur *Recording, data []byte, replaces int64) (bool, error) {
	if cur.headLen == 0 || cur.headReplaces != replaces {
		return false, nil
	}
	st, err := s.storageOf(ctx, cur)
	if err != nil {
		return false, ErrStorageUnreachable
	}
	name := headName(cur.ID)
	stored, err := st.Get(ctx, name)
	if err != nil {
		return false, ErrStorageUnreachable
	}
	head, err := s.open(cur, name, stored)
	if err != nil {
		return false, err
	}
	if bytes.Equal(head, data) {
		return true, nil
	}
	stretched, ok := webmStretchedDuration(data, float64(cur.DurationMS))
	return ok && bytes.Equal(head, stretched), nil
}

func (s *Service) setHead(ctx context.Context, cur *Recording, data []byte, replaces int64) error {
	st, err := s.storageOf(ctx, cur)
	if err != nil {
		return ErrStorageUnreachable
	}
	name := headName(cur.ID)
	sealed, err := s.seal(cur, name, data)
	if err != nil {
		return err
	}
	if err := st.Put(ctx, name, sealed); err != nil {
		s.warn("Recording head not stored:", err.Error())
		return ErrStorageUnreachable
	}
	_, err = s.db.Exec(ctx, `UPDATE recording_recordings SET head_len = ?, head_replaces = ?, last_ms = ? WHERE id = ? AND `+notDeletingSQL,
		len(data), replaces, s.now().UnixMilli(), cur.ID)
	return err
}

// LinkSession links a recording that has no connection session yet to
// session; a recording that has one keeps it.
func (s *Service) LinkSession(ctx context.Context, r *Recording, session int64) error {
	if _, err := s.db.Exec(ctx, `UPDATE recording_recordings SET session_id = ? WHERE id = ? AND session_id IS NULL`, session, r.ID); err != nil {
		return fmt.Errorf("recordings: link session: %w", err)
	}
	return nil
}

// Finish ends a recording. durationMS is its length when the sender knows
// it (0 otherwise). A browser recording in WebM gets its length written
// into its header, so a player can seek in it.
func (s *Service) Finish(ctx context.Context, r *Recording, state, reason string, durationMS int64) (*Recording, error) {
	unlock := s.lock(r.ID)
	defer unlock()
	cur, err := s.Get(ctx, r.ID)
	if err != nil {
		return nil, err
	}
	if cur.State != StateRecording {
		return cur, nil
	}
	if durationMS < cur.DurationMS {
		durationMS = cur.DurationMS
	}
	if durationMS <= 0 {
		durationMS = int64(cur.LastMS - cur.StartedMS)
	}
	// Nothing was recorded because the computer doesn't allow it
	if state == StateFinished && reason == ReasonDeviceRefused && cur.plain == 0 {
		state = StateUnrecorded
	}
	if cur.Format == "webm" && cur.Source == "browser" && cur.headLen == 0 && cur.plain > 0 {
		s.writeWebMDuration(ctx, cur, durationMS)
	}
	if cur.Format == "webm" && cur.Source == "client" && cur.headLen > 0 {
		s.stretchWebMDuration(ctx, cur, durationMS)
	}
	ended := s.now().UnixMilli()
	_, err = s.db.Exec(ctx, `UPDATE recording_recordings SET state = ?, ended_ms = ?, duration_ms = ?, end_reason = ? WHERE id = ? AND state = ?`,
		state, ended, durationMS, truncate(reason, 200), r.ID, StateRecording)
	if err != nil {
		return nil, fmt.Errorf("recordings: finish: %w", err)
	}
	return s.Get(ctx, r.ID)
}

// writeWebMDuration adds the length to the header of a WebM file that
// has none (MediaRecorder writes none). Without it a browser can't seek.
// A file the patch doesn't understand stays as it is.
func (s *Service) writeWebMDuration(ctx context.Context, r *Recording, durationMS int64) {
	st, err := s.storageOf(ctx, r)
	if err != nil {
		return
	}
	name := pieceName(r.ID, 0)
	stored, err := st.Get(ctx, name)
	if err != nil {
		return
	}
	first, err := s.open(r, name, stored)
	if err != nil {
		return
	}
	head, replaces, ok := webmWithDuration(first, float64(durationMS))
	if !ok {
		return
	}
	if err := s.setHead(ctx, r, head, replaces); err != nil {
		s.warn("Recording length not written:", err.Error())
	}
}

// stretchWebMDuration sets the length in the header the NeoDesk app sent
// at the end to the recording's, where the app's is shorter
// (webmStretchedDuration). A header the patch doesn't understand stays as
// it is.
func (s *Service) stretchWebMDuration(ctx context.Context, r *Recording, durationMS int64) {
	st, err := s.storageOf(ctx, r)
	if err != nil {
		return
	}
	name := headName(r.ID)
	stored, err := st.Get(ctx, name)
	if err != nil {
		return
	}
	head, err := s.open(r, name, stored)
	if err != nil {
		return
	}
	patched, ok := webmStretchedDuration(head, float64(durationMS))
	if !ok {
		return
	}
	if err := s.setHead(ctx, r, patched, r.headReplaces); err != nil {
		s.warn("Recording length not written:", err.Error())
	}
}

// ReasonDeviceRefused ends a recording because the computer doesn't allow
// recording ("Allow recording session" off): it wins over every rule.
const ReasonDeviceRefused = "device_refused"

// Unrecorded keeps on record that a session ran without a recording
// because the computer doesn't allow recording: a row in the state
// StateUnrecorded, with no pieces and no storage check.
func (s *Service) Unrecorded(ctx context.Context, in Start) (*Recording, error) {
	now := s.now().UnixMilli()
	r := &Recording{
		ID:         randomHex(16),
		OrgID:      in.OrgID,
		DeviceID:   in.DeviceID,
		DeviceName: in.DeviceName,
		SessionID:  in.SessionID,
		Kind:       in.Kind,
		Source:     in.Source,
		Format:     in.Format,
		UserID:     in.UserID,
		Username:   in.Username,
		Mode:       in.Mode,
		State:      StateUnrecorded,
		StartedMS:  httpx.MilliTime(now),
		LastMS:     httpx.MilliTime(now),
		Storage:    "none",
		EndReason:  ReasonDeviceRefused,
		GuestLink:  in.GuestLink,
	}
	_, err := s.db.Exec(ctx, `INSERT INTO recording_recordings (id, org_id, device_id, device_name, session_id, kind, source,
		format, user_id, username, mode, state, started_ms, ended_ms, last_ms, storage, end_reason, guest_link)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.OrgID, r.DeviceID, r.DeviceName, nullable(r.SessionID), r.Kind, r.Source, r.Format,
		nullable(r.UserID), r.Username, r.Mode, r.State, now, now, now, r.Storage, r.EndReason, r.GuestLink)
	if err != nil {
		return nil, fmt.Errorf("recordings: unrecorded: %w", err)
	}
	return s.Get(ctx, r.ID)
}

// NewUploadToken makes the upload credential of a guest link's recording:
// the token for the browser and its hash for Start.UploadTokenHash.
func NewUploadToken() (token, hash string) {
	token = randomHex(32)
	return token, hashToken(token)
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// TokenMatches says the token is the upload credential of the recording:
// only a guest recording has one, and it takes pieces and the end of that
// recording only, while it records.
func TokenMatches(r *Recording, token string) bool {
	if r == nil || r.tokenHash == "" || token == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(hashToken(token)), []byte(r.tokenHash)) == 1
}

// TakesFrom says whether the browser viewer that sends token, "" without one,
// or is signed in as userID may add to the recording. A guest link's recording
// takes pieces with its upload token only, any other from its own account.
func (r *Recording) TakesFrom(token string, userID int64) bool {
	if token != "" || r.tokenHash != "" {
		return TokenMatches(r, token)
	}
	return r.Source == "browser" && r.UserID != nil && *r.UserID == userID
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

const recordingColumns = `id, org_id, device_id, device_name, session_id, kind, source, format, mime, user_id, username,
	mode, state, started_ms, ended_ms, last_ms, duration_ms, size, stored, head_len, head_replaces, storage, location,
	key_id, client_file, end_reason, guest_link, upload_token_hash, hold_ms, hold_reason, hold_by, hold_by_id`

func scanRecording(scan func(dest ...any) error) (*Recording, error) {
	r := &Recording{}
	var session, user, ended, holdMS, holdBy sql.NullInt64
	if err := scan(&r.ID, &r.OrgID, &r.DeviceID, &r.DeviceName, &session, &r.Kind, &r.Source, &r.Format, &r.Mime,
		&user, &r.Username, &r.Mode, &r.State, &r.StartedMS, &ended, &r.LastMS, &r.DurationMS, &r.plain, &r.Stored,
		&r.headLen, &r.headReplaces, &r.Storage, &r.Location, &r.KeyID, &r.ClientFile, &r.EndReason,
		&r.GuestLink, &r.tokenHash, &holdMS, &r.HoldReason, &r.HoldBy, &holdBy); err != nil {
		return nil, err
	}
	if session.Valid {
		v := session.Int64
		r.SessionID = &v
	}
	if user.Valid {
		v := user.Int64
		r.UserID = &v
	}
	if ended.Valid {
		v := ended.Int64
		r.EndedMS = (*httpx.MilliTime)(&v)
	}
	if holdMS.Valid && holdMS.Int64 > 0 {
		v := holdMS.Int64
		r.HoldMS, r.Held = (*httpx.MilliTime)(&v), true
	}
	if holdBy.Valid {
		v := holdBy.Int64
		r.HoldByID = &v
	}
	r.Encrypted = r.KeyID != ""
	r.Size = r.plain
	if r.headLen > 0 {
		r.Size = r.headLen + r.plain - r.headReplaces
	}
	return r, nil
}

// Get reads one recording; ErrNotFound when there is none.
func (s *Service) Get(ctx context.Context, id string) (*Recording, error) {
	if !validID(id) {
		return nil, ErrNotFound
	}
	r, err := scanRecording(s.db.QueryRow(ctx, `SELECT `+recordingColumns+` FROM recording_recordings WHERE id = ? AND `+notDeletingSQL, id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("recordings: get: %w", err)
	}
	return r, nil
}

// ByClientFile is the newest recording the app uploaded under a file name,
// for its device, also one that has ended; ErrNotFound when there is none.
func (s *Service) ByClientFile(ctx context.Context, deviceID, file string) (*Recording, error) {
	r, err := scanRecording(s.db.QueryRow(ctx, `SELECT `+recordingColumns+` FROM recording_recordings
		WHERE device_id = ? AND client_file = ? AND source = 'client' AND `+notDeletingSQL+` ORDER BY started_ms DESC LIMIT 1`, deviceID, file).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("recordings: by file: %w", err)
	}
	return r, nil
}

// Filter narrows the list.
type Filter struct {
	// DeviceIDs limits the list to these devices; nil is every device,
	// an empty list none.
	DeviceIDs []string
	// Device matches the device's ID or name (part of it, any case).
	Device string
	// Person matches the account's name (part of it, any case).
	Person string
	// SessionID limits the list to one connection session.
	SessionID *int64
	// Held true lists only recordings under a legal hold, false only
	// those without one; nil lists both.
	Held *bool
	// FromMS and ToMS limit the start time; 0 is open.
	FromMS, ToMS  int64
	Limit, Offset int
}

// List answers the recordings the filter matches, the newest first, and
// how many match in all.
func (s *Service) List(ctx context.Context, f Filter) ([]*Recording, int, error) {
	where := []string{notDeletingSQL}
	var args []any
	if f.DeviceIDs != nil {
		if len(f.DeviceIDs) == 0 {
			return []*Recording{}, 0, nil
		}
		where = append(where, `device_id IN (`+strings.TrimSuffix(strings.Repeat("?, ", len(f.DeviceIDs)), ", ")+`)`)
		for _, id := range f.DeviceIDs {
			args = append(args, id)
		}
	}
	if f.Device != "" {
		where = append(where, `(LOWER(device_id) LIKE ? OR LOWER(device_name) LIKE ?)`)
		like := "%" + escapeLike(strings.ToLower(f.Device)) + "%"
		args = append(args, like, like)
	}
	if f.Person != "" {
		where = append(where, `LOWER(username) LIKE ?`)
		args = append(args, "%"+escapeLike(strings.ToLower(f.Person))+"%")
	}
	if f.SessionID != nil {
		where = append(where, `session_id = ?`)
		args = append(args, *f.SessionID)
	}
	if f.Held != nil {
		if *f.Held {
			where = append(where, heldSQL)
		} else {
			where = append(where, notHeldSQL)
		}
	}
	if f.FromMS > 0 {
		where = append(where, `started_ms >= ?`)
		args = append(args, f.FromMS)
	}
	if f.ToMS > 0 {
		where = append(where, `started_ms <= ?`)
		args = append(args, f.ToMS)
	}
	clause := ` WHERE ` + strings.Join(where, " AND ")
	if f.Device != "" || f.Person != "" {
		clause = strings.ReplaceAll(clause, "LIKE ?", `LIKE ? ESCAPE '\'`)
	}
	var total int
	if err := s.db.QueryRow(ctx, `SELECT COUNT(*) FROM recording_recordings`+clause, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("recordings: count: %w", err)
	}
	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}
	rows, err := s.db.Query(ctx, `SELECT `+recordingColumns+` FROM recording_recordings`+clause+
		` ORDER BY started_ms DESC, id LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	if err != nil {
		return nil, 0, fmt.Errorf("recordings: list: %w", err)
	}
	defer rows.Close()
	out := []*Recording{}
	for rows.Next() {
		r, err := scanRecording(rows.Scan)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, r)
	}
	return out, total, rows.Err()
}

func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

// Delete removes a recording and its pieces. The recording is marked as
// deleted first and is gone for everyone from then on; pieces the storage
// can't remove now are logged and removed by a later sweep. A recording
// under a legal hold is refused with ErrHeld, whatever r says: the mark
// takes only a recording without a hold, also when another console on the
// same database sets one at that moment.
func (s *Service) Delete(ctx context.Context, r *Recording) error {
	unlock := s.lock(r.ID)
	defer unlock()
	return s.deleteLocked(ctx, r)
}

// DeleteEmpty is Delete for a recording that holds nothing. It answers false
// for one with something in it, which stays.
func (s *Service) DeleteEmpty(ctx context.Context, r *Recording) (bool, error) {
	unlock := s.lock(r.ID)
	defer unlock()
	cur, err := s.Get(ctx, r.ID)
	if err != nil {
		return false, err
	}
	if cur.Size > 0 {
		return false, nil
	}
	return true, s.deleteLocked(ctx, cur)
}

// deleteLocked is Delete for a caller that holds the recording's lock.
func (s *Service) deleteLocked(ctx context.Context, r *Recording) error {
	cur, err := s.Get(ctx, r.ID)
	if err != nil {
		return err
	}
	if cur.Held {
		return ErrHeld
	}
	if s.afterHoldCheck != nil {
		s.afterHoldCheck()
	}
	marked, err := s.markDeleting(ctx, s.db, cur.ID)
	if err != nil {
		return err
	}
	if !marked {
		if _, err := s.Get(ctx, cur.ID); err != nil {
			return err
		}
		return ErrHeld
	}
	s.removeDeleted(ctx, cur)
	return nil
}

// markDeleting marks a recording without a hold as deleted. It answers
// false for one that is held or already gone.
func (s *Service) markDeleting(ctx context.Context, q store.Querier, id string) (bool, error) {
	res, err := q.Exec(ctx, `UPDATE recording_recordings SET state = ?, last_ms = ? WHERE id = ? AND `+notDeletingSQL+` AND `+notHeldSQL,
		stateDeleting, s.now().UnixMilli(), id)
	if err != nil {
		return false, fmt.Errorf("recordings: delete: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("recordings: delete: %w", err)
	}
	return n > 0, nil
}

// removeDeleted removes the pieces of a recording marked as deleted, then
// its rows. While the storage keeps the pieces the rows stay, so a later
// sweep finds them. It answers whether everything is gone.
func (s *Service) removeDeleted(ctx context.Context, r *Recording) bool {
	if err := s.removePieces(ctx, r); err != nil {
		s.warn("Files of the deleted recording "+r.ID+" not removed, trying again later:", err.Error())
		return false
	}
	return true
}

func (s *Service) removePieces(ctx context.Context, r *Recording) error {
	st, err := s.storageOf(ctx, r)
	if err != nil {
		return err
	}
	if err := st.DeleteAll(ctx, r.ID); err != nil {
		return err
	}
	return s.db.InTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM recording_pieces WHERE recording_id = ?`, r.ID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM recording_recordings WHERE id = ? AND state = ?`, r.ID, stateDeleting)
		return err
	})
}

func (s *Service) usedBytes(ctx context.Context) (int64, error) {
	var n int64
	if err := s.db.QueryRow(ctx, `SELECT COALESCE(SUM(stored), 0) FROM recording_recordings WHERE `+notDeletingSQL).Scan(&n); err != nil {
		return 0, fmt.Errorf("recordings: usage: %w", err)
	}
	return n, nil
}

// Usage is what the recordings take on the storage, against the cap.
type Usage struct {
	Bytes       int64  `json:"bytes"`
	Count       int64  `json:"count"`
	Recording   int64  `json:"recording"`
	CapBytes    int64  `json:"cap_bytes"`
	WarnPercent int    `json:"warn_percent"`
	Percent     int    `json:"percent"`
	Warning     bool   `json:"warning"`
	Full        bool   `json:"full"`
	Storage     string `json:"storage"`
	Encrypt     bool   `json:"encrypt"`
	KeyReadable bool   `json:"key_readable"`
	// StorageOK is whether the storage took a probe now; StorageError the
	// reason when it didn't. Only Usage with probe set fills them.
	StorageOK    *bool  `json:"storage_ok,omitempty"`
	StorageError string `json:"storage_error,omitempty"`
	// FullFor are the computers that can't begin another upload while others
	// still can (checkShare)
	FullFor []Computer `json:"full_for,omitempty"`
}

// Usage answers the usage; with probe it also tries the storage.
func (s *Service) Usage(ctx context.Context, probe bool) (Usage, error) {
	set, err := s.Settings(ctx)
	if err != nil {
		return Usage{}, err
	}
	u := Usage{CapBytes: set.CapBytes, WarnPercent: set.WarnPercent, Storage: set.Storage, Encrypt: set.Encrypt, KeyReadable: s.key != nil}
	if err := s.db.QueryRow(ctx, `SELECT COALESCE(SUM(stored), 0), COUNT(*) FROM recording_recordings WHERE `+notDeletingSQL).Scan(&u.Bytes, &u.Count); err != nil {
		return u, fmt.Errorf("recordings: usage: %w", err)
	}
	if err := s.db.QueryRow(ctx, `SELECT COUNT(*) FROM recording_recordings WHERE state = ?`, StateRecording).Scan(&u.Recording); err != nil {
		return u, fmt.Errorf("recordings: usage: %w", err)
	}
	if u.CapBytes > 0 {
		u.Percent = int(u.Bytes * 100 / u.CapBytes)
		u.Full = u.Bytes >= u.CapBytes
		u.Warning = !u.Full && u.Percent >= u.WarnPercent
	}
	st, location, _, stErr := s.current(ctx)
	if u.FullFor, err = s.overShare(ctx, st, location, set); err != nil {
		return u, err
	}
	if probe {
		ok := true
		if stErr == nil {
			stErr = st.Check(ctx)
		}
		if stErr != nil {
			ok = false
			u.StorageError = stErr.Error()
		}
		u.StorageOK = &ok
	}
	return u, nil
}

// Check tries the storage new recordings go to.
func (s *Service) Check(ctx context.Context) error {
	st, _, _, err := s.current(ctx)
	if err != nil {
		return err
	}
	err = st.Check(ctx)
	if err == nil {
		s.mu.Lock()
		s.probeOK = s.now()
		s.mu.Unlock()
	}
	return err
}

// KeyReadable says the recordings key is there.
func (s *Service) KeyReadable() bool { return s.key != nil }
