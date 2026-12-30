package recordings

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// The settings' keys in server_config.
const (
	keyStorage     = "recording_storage"      // "folder" (default) or "s3"
	keyFolder      = "recording_folder"       // the folder; "" is the default beside the database
	keyS3          = "recording_s3"           // S3Config as JSON, without the secret
	keyS3Secret    = "recording_s3_secret"    // the S3 secret key, sealed with the recordings key
	keyEncrypt     = "recording_encrypt"      // "false" stores pieces as they are; anything else encrypts
	keyCapBytes    = "recording_cap_bytes"    // the size cap in bytes, 0 for none
	keyWarnPercent = "recording_warn_percent" // the warning before the cap, in percent of it
)

// DefaultWarnPercent is when the warning before the size cap shows.
const DefaultWarnPercent = 90

// Settings are the storage settings of the recordings.
type Settings struct {
	// Storage is "folder" or "s3".
	Storage string `json:"storage"`
	// Folder is the folder that is set, "" for the default.
	Folder string `json:"folder"`
	// DefaultFolder is the folder beside the database.
	DefaultFolder string `json:"default_folder"`
	// S3 is the bucket; its secret is never answered.
	S3 S3Config `json:"s3"`
	// S3SecretSet says a secret key is saved.
	S3SecretSet bool `json:"s3_secret_set"`
	// Encrypt seals each piece with the recordings key.
	Encrypt bool `json:"encrypt"`
	// CapBytes is the size cap, 0 for none.
	CapBytes int64 `json:"cap_bytes"`
	// WarnPercent is when the warning before the cap shows.
	WarnPercent int `json:"warn_percent"`
	// KeyFile is where the recordings key is.
	KeyFile string `json:"key_file"`
	// KeyID names the key (its hash's start), so an admin can tell two
	// servers' keys apart.
	KeyID string `json:"key_id"`
}

// SettingsChange is a change of the settings; a nil field stays as it is.
type SettingsChange struct {
	Storage     *string   `json:"storage"`
	Folder      *string   `json:"folder"`
	S3          *S3Config `json:"s3"`
	S3Secret    *string   `json:"s3_secret"`
	Encrypt     *bool     `json:"encrypt"`
	CapBytes    *int64    `json:"cap_bytes"`
	WarnPercent *int      `json:"warn_percent"`
}

func (s *Service) setting(ctx context.Context, key string) (string, bool, error) {
	var value sql.NullString
	err := s.db.QueryRow(ctx, `SELECT value FROM server_config WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		if missingTable(err) {
			return "", false, nil
		}
		return "", false, err
	}
	return value.String, true, nil
}

func missingTable(err error) bool {
	text := strings.ToLower(err.Error())
	return strings.Contains(text, "no such table") || strings.Contains(text, "does not exist")
}

func (s *Service) saveSetting(ctx context.Context, key, value string) error {
	create := s.db.Pick(`CREATE TABLE IF NOT EXISTS server_config (key TEXT PRIMARY KEY, value TEXT DEFAULT '')`,
		`CREATE TABLE IF NOT EXISTS server_config (key TEXT PRIMARY KEY, value TEXT NOT NULL DEFAULT '')`)
	if _, err := s.db.Exec(ctx, create); err != nil {
		return err
	}
	_, err := s.db.Exec(ctx, `INSERT INTO server_config (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

// Settings reads the storage settings.
func (s *Service) Settings(ctx context.Context) (Settings, error) {
	out := Settings{Storage: "folder", DefaultFolder: s.defaultFolder, Encrypt: true, WarnPercent: DefaultWarnPercent, KeyFile: s.keyPath}
	if s.key != nil {
		out.KeyID = s.key.ID
	}
	// A setting that can't be read is not the default: the first error stands
	var failed error
	read := func(key string) string {
		v, _, err := s.setting(ctx, key)
		if err != nil && failed == nil {
			failed = fmt.Errorf("recordings: read %s: %w", key, err)
		}
		return v
	}
	if v := read(keyStorage); v == "s3" {
		out.Storage = "s3"
	}
	out.Folder = read(keyFolder)
	if raw := read(keyS3); raw != "" {
		_ = json.Unmarshal([]byte(raw), &out.S3)
	}
	out.S3SecretSet = read(keyS3Secret) != ""
	if strings.EqualFold(strings.TrimSpace(read(keyEncrypt)), "false") {
		out.Encrypt = false
	}
	if n, err := strconv.ParseInt(read(keyCapBytes), 10, 64); err == nil && n > 0 {
		out.CapBytes = n
	}
	if n, err := strconv.Atoi(read(keyWarnPercent)); err == nil && n >= 1 && n <= 99 {
		out.WarnPercent = n
	}
	return out, failed
}

// SettingsProblem is a change that can't be saved: the setting and why.
type SettingsProblem struct {
	Field  string `json:"field"`
	Reason string `json:"reason"`
}

func (p *SettingsProblem) Error() string { return p.Field + ": " + p.Reason }

// SaveSettings checks and saves a change. Recordings that exist stay
// where they are: each knows its storage and folder or bucket.
func (s *Service) SaveSettings(ctx context.Context, c SettingsChange) error {
	if c.Storage != nil && *c.Storage != "folder" && *c.Storage != "s3" {
		return &SettingsProblem{"storage", "must be folder or s3"}
	}
	if c.Folder != nil && *c.Folder != "" && !absolutePath(*c.Folder) {
		return &SettingsProblem{"folder", "must be an absolute path"}
	}
	if c.CapBytes != nil && *c.CapBytes < 0 {
		return &SettingsProblem{"cap_bytes", "must be 0 or more"}
	}
	if c.WarnPercent != nil && (*c.WarnPercent < 1 || *c.WarnPercent > 99) {
		return &SettingsProblem{"warn_percent", "must be from 1 to 99"}
	}
	if c.S3SecretSet() && s.key == nil {
		return &SettingsProblem{"s3_secret", "the recordings key can't be read, so the secret can't be saved"}
	}
	// The bucket is checked when the change picks S3, and when it changes
	// the bucket or its secret while S3 is the storage in use
	if c.Storage != nil || c.S3 != nil || c.S3SecretSet() {
		cur, err := s.Settings(ctx)
		if err != nil {
			return err
		}
		storage := cur.Storage
		if c.Storage != nil {
			storage = *c.Storage
		}
		if storage == "s3" {
			cfg := cur.S3
			if c.S3 != nil {
				cfg = *c.S3
			}
			cfg.SecretKey = ""
			if c.S3SecretSet() && *c.S3Secret != "" || !c.S3SecretSet() && cur.S3SecretSet {
				cfg.SecretKey = "set"
			}
			if missing := cfg.Check(); missing != "" {
				return &SettingsProblem{"s3." + missing, "is missing or wrong"}
			}
		}
	}
	steps := []struct {
		on    bool
		key   string
		value func() (string, error)
	}{
		{c.Storage != nil, keyStorage, func() (string, error) { return *c.Storage, nil }},
		{c.Folder != nil, keyFolder, func() (string, error) { return strings.TrimSpace(*c.Folder), nil }},
		{c.S3 != nil, keyS3, func() (string, error) {
			cfg := *c.S3
			cfg.SecretKey = ""
			raw, err := json.Marshal(cfg)
			return string(raw), err
		}},
		{c.S3SecretSet(), keyS3Secret, func() (string, error) {
			if *c.S3Secret == "" {
				return "", nil
			}
			return s.key.SealText(keyS3Secret, *c.S3Secret)
		}},
		{c.Encrypt != nil, keyEncrypt, func() (string, error) { return strconv.FormatBool(*c.Encrypt), nil }},
		{c.CapBytes != nil, keyCapBytes, func() (string, error) { return strconv.FormatInt(*c.CapBytes, 10), nil }},
		{c.WarnPercent != nil, keyWarnPercent, func() (string, error) { return strconv.Itoa(*c.WarnPercent), nil }},
	}
	for _, step := range steps {
		if !step.on {
			continue
		}
		value, err := step.value()
		if err != nil {
			return fmt.Errorf("recordings: save %s: %w", step.key, err)
		}
		if err := s.saveSetting(ctx, step.key, value); err != nil {
			return fmt.Errorf("recordings: save %s: %w", step.key, err)
		}
	}
	s.forgetProbe()
	return nil
}

// S3SecretSet says the change sets or clears the secret key.
func (c SettingsChange) S3SecretSet() bool { return c.S3Secret != nil }

func absolutePath(p string) bool {
	return strings.HasPrefix(p, "/") || len(p) > 2 && p[1] == ':' && (p[2] == '\\' || p[2] == '/') || strings.HasPrefix(p, `\\`)
}

// s3Secret is the saved secret key, opened with the recordings key.
func (s *Service) s3Secret(ctx context.Context) (string, error) {
	sealed, _, err := s.setting(ctx, keyS3Secret)
	if err != nil || sealed == "" {
		return "", err
	}
	if s.key == nil {
		return "", errors.New("the recordings key can't be read")
	}
	return s.key.OpenText(keyS3Secret, sealed)
}

// folderOf is the folder recordings go to with these settings.
func (s *Service) folderOf(set Settings) string {
	if set.Folder != "" {
		return set.Folder
	}
	return s.defaultFolder
}

// current is the storage new recordings go to, and its location: the
// folder, or "bucket/prefix".
func (s *Service) current(ctx context.Context) (Storage, string, Settings, error) {
	set, err := s.Settings(ctx)
	if err != nil {
		return nil, "", set, err
	}
	if set.Storage == "s3" {
		st, err := s.s3For(ctx, set, "")
		if err != nil {
			return nil, "", set, err
		}
		return st, set.S3.Bucket + "/" + strings.Trim(set.S3.Prefix, "/"), set, nil
	}
	folder := s.folderOf(set)
	return &Folder{Root: folder}, folder, set, nil
}

// s3For is the S3 storage with the saved credentials, for the bucket and
// prefix of location ("bucket/prefix"), or the saved ones for "".
func (s *Service) s3For(ctx context.Context, set Settings, location string) (Storage, error) {
	cfg := set.S3
	secret, err := s.s3Secret(ctx)
	if err != nil {
		return nil, err
	}
	cfg.SecretKey = secret
	if location != "" {
		bucket, prefix, _ := strings.Cut(location, "/")
		cfg.Bucket, cfg.Prefix = bucket, prefix
	}
	if s.s3Factory != nil {
		return s.s3Factory(cfg), nil
	}
	return NewS3(cfg, s.httpClient), nil
}

// storageOf is the storage a recording's pieces are on.
func (s *Service) storageOf(ctx context.Context, r *Recording) (Storage, error) {
	if r.Storage == "s3" {
		set, err := s.Settings(ctx)
		if err != nil {
			return nil, err
		}
		return s.s3For(ctx, set, r.Location)
	}
	return &Folder{Root: r.Location}, nil
}
