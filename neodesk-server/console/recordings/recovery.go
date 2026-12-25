package recordings

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// CopyForRecovery copies every head and piece referenced by the database
// snapshot, including recordings in folders and buckets previously in use.
// It verifies the stored bytes with the same key and length checks as playback.
func CopyForRecovery(ctx context.Context, db store.Querier, keyPath string, dst *Folder) (bool, error) {
	var exists bool
	err := db.QueryRow(ctx, db.Pick(
		`SELECT EXISTS (SELECT 1 FROM sqlite_schema WHERE name = 'recording_recordings')`,
		`SELECT to_regclass('recording_recordings') IS NOT NULL`,
	)).Scan(&exists)
	if err != nil || !exists {
		return false, err
	}
	key, err := readKey(keyPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	svc := &Service{key: key}
	var s3Config S3Config
	var s3Loaded bool
	// PostgreSQL needs the S3 settings read before opening the object query.
	config, err := recoveryS3Settings(ctx, db)
	if err != nil {
		return false, err
	}
	var secret string
	if sealed := config[keyS3Secret]; sealed != "" {
		if key == nil {
			return false, ErrKeyMissing
		}
		secret, err = key.OpenText(keyS3Secret, sealed)
		if err != nil {
			return false, fmt.Errorf("recordings: open the S3 secret: %w", err)
		}
	}
	rows, err := db.Query(ctx, `SELECT r.id, r.storage, r.location, r.key_id, r.head_len, p.pos, p.length
		FROM recording_recordings r LEFT JOIN recording_pieces p ON p.recording_id = r.id
		WHERE r.`+notDeletingSQL+`
		ORDER BY r.id, p.pos`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	var lastID string
	var src Storage
	for rows.Next() {
		var r Recording
		var pos, length sql.NullInt64
		if err := rows.Scan(&r.ID, &r.Storage, &r.Location, &r.KeyID, &r.headLen, &pos, &length); err != nil {
			return false, err
		}
		if r.headLen == 0 && !pos.Valid {
			continue
		}
		if !validID(r.ID) {
			return false, errors.New("recordings: bad recording ID in snapshot")
		}
		if lastID != r.ID {
			switch r.Storage {
			case "folder":
				src = &Folder{Root: r.Location}
			case "s3":
				if !s3Loaded {
					if err := json.Unmarshal([]byte(config[keyS3]), &s3Config); err != nil {
						return false, fmt.Errorf("recordings: read S3 configuration: %w", err)
					}
					s3Config.SecretKey = secret
					s3Loaded = true
				}
				cfg := s3Config
				if r.Location != "" {
					cfg.Bucket, cfg.Prefix, _ = strings.Cut(r.Location, "/")
				}
				if missing := cfg.Check(); missing != "" {
					return false, fmt.Errorf("recordings: invalid S3 setting %s", missing)
				}
				src = NewS3(cfg, nil)
			default:
				return false, fmt.Errorf("recordings: unknown storage for %s", r.ID)
			}
			if r.headLen > 0 {
				if err := svc.copyForRecovery(ctx, &r, src, dst, headName(r.ID), r.headLen); err != nil {
					return false, err
				}
			}
			lastID = r.ID
		}
		if pos.Valid {
			if err := svc.copyForRecovery(ctx, &r, src, dst, pieceName(r.ID, pos.Int64), length.Int64); err != nil {
				return false, err
			}
		}
	}
	return true, rows.Err()
}

func recoveryS3Settings(ctx context.Context, db store.Querier) (map[string]string, error) {
	rows, err := db.Query(ctx, `SELECT key, COALESCE(value, '') FROM server_config WHERE key IN (?, ?)`, keyS3, keyS3Secret)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	settings := make(map[string]string)
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return nil, err
		}
		settings[key] = value
	}
	return settings, rows.Err()
}

func (s *Service) copyForRecovery(ctx context.Context, r *Recording, src Storage, dst *Folder, name string, length int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	raw, err := src.Get(ctx, name)
	if err == nil {
		var plain []byte
		plain, err = s.open(r, name, raw)
		if err == nil && int64(len(plain)) != length {
			err = fmt.Errorf("expected %d bytes, got %d", length, len(plain))
		}
	}
	if err == nil {
		err = dst.Put(ctx, name, raw)
	}
	if err != nil {
		return fmt.Errorf("recordings: copy %s: %w", name, err)
	}
	return nil
}

// RecoveryLocationSQL moves the database's references to the recovered
// folder. location is a bind placeholder for the database client in use.
func RecoveryLocationSQL(location string) []string {
	return []string{
		`UPDATE recording_recordings SET storage = 'folder', location = ` + location,
		`UPDATE server_config SET value = 'folder' WHERE key = 'recording_storage'`,
		`DELETE FROM server_config WHERE key = 'recording_folder'`,
	}
}
