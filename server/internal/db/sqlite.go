package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"

	"github.com/starfreck/omnihome-server/internal/model"
)

type DB struct {
	*sql.DB
}

// Open initializes the SQLite database with WAL mode and runs schema migrations.
func Open(dbPath string) (*DB, error) {
	if dbPath == "" {
		dataDir := os.Getenv("DATA_DIR")
		if dataDir == "" {
			dataDir = ".omnihome-data"
		}
		_ = os.MkdirAll(dataDir, 0755)
		dbPath = filepath.Join(dataDir, "omnihome.db")
	} else {
		_ = os.MkdirAll(filepath.Dir(dbPath), 0755)
	}

	sqlDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("failed to open sqlite db at %s: %w", dbPath, err)
	}

	// High-performance concurrency settings for SQLite
	sqlDB.SetMaxOpenConns(25)
	sqlDB.SetMaxIdleConns(10)
	sqlDB.SetConnMaxLifetime(1 * time.Hour)

	db := &DB{sqlDB}
	if err := db.initPragmas(); err != nil {
		return nil, fmt.Errorf("failed to configure sqlite pragmas: %w", err)
	}
	if err := db.migrate(); err != nil {
		return nil, fmt.Errorf("failed to run sqlite migrations: %w", err)
	}

	log.Printf("[SQLite] Database online at %s (WAL mode active)", dbPath)
	return db, nil
}

func (db *DB) initPragmas() error {
	pragmas := []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA synchronous=NORMAL;",
		"PRAGMA busy_timeout=5000;",
		"PRAGMA foreign_keys=ON;",
		"PRAGMA temp_store=MEMORY;",
		"PRAGMA cache_size=-64000;", // 64MB cache
	}
	for _, p := range pragmas {
		if _, err := db.Exec(p); err != nil {
			return err
		}
	}
	return nil
}

func (db *DB) migrate() error {
	schema := `
	CREATE TABLE IF NOT EXISTS users (
		id TEXT PRIMARY KEY,
		email TEXT UNIQUE NOT NULL,
		password_hash TEXT NOT NULL,
		name TEXT NOT NULL,
		created_at DATETIME NOT NULL
	);

	CREATE TABLE IF NOT EXISTS devices (
		id TEXT NOT NULL,
		user_id TEXT NOT NULL,
		name TEXT NOT NULL,
		type TEXT NOT NULL,
		room TEXT NOT NULL,
		state BOOLEAN NOT NULL DEFAULT 0,
		value INTEGER NOT NULL DEFAULT 0,
		gpio_pin INTEGER NOT NULL DEFAULT 0,
		power_watts REAL NOT NULL DEFAULT 0,
		icon TEXT NOT NULL DEFAULT '',
		updated_at DATETIME NOT NULL,
		PRIMARY KEY(id, user_id)
	);

	CREATE TABLE IF NOT EXISTS scenes (
		id TEXT NOT NULL,
		user_id TEXT NOT NULL,
		name TEXT NOT NULL,
		icon TEXT NOT NULL,
		description TEXT NOT NULL DEFAULT '',
		actions_json TEXT NOT NULL,
		PRIMARY KEY(id, user_id)
	);

	CREATE TABLE IF NOT EXISTS settings (
		user_id TEXT PRIMARY KEY,
		data_json TEXT NOT NULL,
		updated_at DATETIME NOT NULL
	);

	CREATE TABLE IF NOT EXISTS cameras (
		id TEXT NOT NULL,
		user_id TEXT NOT NULL,
		name TEXT NOT NULL,
		room TEXT NOT NULL,
		source TEXT NOT NULL,
		enabled BOOLEAN NOT NULL DEFAULT 1,
		face_detection BOOLEAN NOT NULL DEFAULT 1,
		recording BOOLEAN NOT NULL DEFAULT 0,
		created_at DATETIME NOT NULL,
		PRIMARY KEY(id, user_id)
	);

	CREATE TABLE IF NOT EXISTS activities (
		id TEXT PRIMARY KEY,
		user_id TEXT NOT NULL,
		category TEXT NOT NULL,
		message TEXT NOT NULL,
		source TEXT NOT NULL,
		timestamp DATETIME NOT NULL
	);

	CREATE TABLE IF NOT EXISTS snapshots (
		id TEXT PRIMARY KEY,
		user_id TEXT NOT NULL,
		source TEXT NOT NULL,
		data_url TEXT NOT NULL,
		storage_path TEXT NOT NULL DEFAULT '',
		storage_url TEXT NOT NULL DEFAULT '',
		recognized_name TEXT NOT NULL DEFAULT '',
		timestamp DATETIME NOT NULL
	);

	CREATE TABLE IF NOT EXISTS recordings (
		id TEXT PRIMARY KEY,
		user_id TEXT NOT NULL,
		camera_id TEXT NOT NULL,
		file_path TEXT NOT NULL,
		file_url TEXT NOT NULL,
		duration_seconds REAL NOT NULL DEFAULT 0,
		trigger_reason TEXT NOT NULL,
		recognized_name TEXT NOT NULL DEFAULT '',
		file_size INTEGER NOT NULL DEFAULT 0,
		timestamp DATETIME NOT NULL
	);

	CREATE TABLE IF NOT EXISTS face_profiles (
		id TEXT NOT NULL,
		user_id TEXT NOT NULL,
		name TEXT NOT NULL,
		role TEXT NOT NULL,
		action_device_id TEXT NOT NULL DEFAULT '',
		action_type TEXT NOT NULL DEFAULT '',
		action_label TEXT NOT NULL DEFAULT '',
		cooldown_sec INTEGER NOT NULL DEFAULT 30,
		confidence REAL NOT NULL DEFAULT 0,
		photo_url TEXT NOT NULL DEFAULT '',
		last_seen DATETIME NOT NULL,
		PRIMARY KEY(id, user_id)
	);

	CREATE TABLE IF NOT EXISTS edge_hubs (
		id TEXT NOT NULL,
		user_id TEXT NOT NULL,
		name TEXT NOT NULL,
		location TEXT NOT NULL DEFAULT '',
		online BOOLEAN NOT NULL DEFAULT 0,
		is_mock BOOLEAN NOT NULL DEFAULT 0,
		pins_json TEXT NOT NULL DEFAULT '[]',
		hostname TEXT NOT NULL DEFAULT '',
		last_seen DATETIME NOT NULL,
		created_at DATETIME NOT NULL,
		PRIMARY KEY(id, user_id)
	);

	CREATE INDEX IF NOT EXISTS idx_activities_user_ts ON activities(user_id, timestamp DESC);
	CREATE INDEX IF NOT EXISTS idx_recordings_user_ts ON recordings(user_id, timestamp DESC);
	CREATE INDEX IF NOT EXISTS idx_snapshots_user_ts ON snapshots(user_id, timestamp DESC);
	`
	if _, err := db.Exec(schema); err != nil {
		return err
	}

	// Schema migrations for existing SQLite databases
	_, _ = db.Exec("ALTER TABLE devices ADD COLUMN hub_id TEXT NOT NULL DEFAULT '';")
	_, _ = db.Exec("ALTER TABLE cameras ADD COLUMN hub_id TEXT NOT NULL DEFAULT '';")
	_, _ = db.Exec("ALTER TABLE edge_hubs ADD COLUMN fingerprint TEXT NOT NULL DEFAULT '';")
	return nil
}

// -------------------------------------------------------------------------
// USERS CRUD
// -------------------------------------------------------------------------

func (db *DB) SaveUser(ctx context.Context, u *model.User) error {
	query := `INSERT INTO users (id, email, password_hash, name, created_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			email=excluded.email,
			password_hash=excluded.password_hash,
			name=excluded.name`
	_, err := db.ExecContext(ctx, query, u.ID, u.Email, u.PasswordHash, u.Name, u.CreatedAt)
	return err
}

func (db *DB) GetUserByEmail(ctx context.Context, email string) (*model.User, error) {
	query := `SELECT id, email, password_hash, name, created_at FROM users WHERE LOWER(email) = LOWER(?) LIMIT 1`
	var u model.User
	err := db.QueryRowContext(ctx, query, email).Scan(&u.ID, &u.Email, &u.PasswordHash, &u.Name, &u.CreatedAt)
	if err != nil {
		return nil, err
	}
	return &u, nil
}

func (db *DB) GetAllUsers(ctx context.Context) ([]*model.User, error) {
	rows, err := db.QueryContext(ctx, `SELECT id, email, password_hash, name, created_at FROM users`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var users []*model.User
	for rows.Next() {
		var u model.User
		if err := rows.Scan(&u.ID, &u.Email, &u.PasswordHash, &u.Name, &u.CreatedAt); err == nil {
			users = append(users, &u)
		}
	}
	return users, nil
}

// -------------------------------------------------------------------------
// EDGE HUBS CRUD
// -------------------------------------------------------------------------

func (db *DB) SaveEdgeHub(ctx context.Context, h *model.HubNode) error {
	if h.CreatedAt.IsZero() {
		h.CreatedAt = time.Now()
	}
	if h.LastSeen.IsZero() {
		h.LastSeen = time.Now()
	}
	pinsJSON, _ := json.Marshal(h.Pins)
	query := `INSERT INTO edge_hubs (id, user_id, name, location, fingerprint, online, is_mock, pins_json, hostname, last_seen, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id, user_id) DO UPDATE SET
			name=excluded.name,
			location=excluded.location,
			fingerprint=excluded.fingerprint,
			online=excluded.online,
			is_mock=excluded.is_mock,
			pins_json=excluded.pins_json,
			hostname=excluded.hostname,
			last_seen=excluded.last_seen`
	_, err := db.ExecContext(ctx, query, h.ID, h.UserID, h.Name, h.Location, h.Fingerprint, h.Online, h.IsMock, string(pinsJSON), h.Hostname, h.LastSeen, h.CreatedAt)
	return err
}

func (db *DB) GetEdgeHubs(ctx context.Context, userID string) ([]*model.HubNode, error) {
	rows, err := db.QueryContext(ctx, `SELECT id, user_id, name, location, fingerprint, online, is_mock, pins_json, hostname, last_seen, created_at FROM edge_hubs WHERE user_id = ? ORDER BY created_at ASC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var hubs []*model.HubNode
	for rows.Next() {
		var h model.HubNode
		var pinsStr string
		if err := rows.Scan(&h.ID, &h.UserID, &h.Name, &h.Location, &h.Fingerprint, &h.Online, &h.IsMock, &pinsStr, &h.Hostname, &h.LastSeen, &h.CreatedAt); err == nil {
			_ = json.Unmarshal([]byte(pinsStr), &h.Pins)
			hubs = append(hubs, &h)
		}
	}
	return hubs, nil
}

func (db *DB) GetEdgeHub(ctx context.Context, userID, hubID string) (*model.HubNode, error) {
	query := `SELECT id, user_id, name, location, fingerprint, online, is_mock, pins_json, hostname, last_seen, created_at FROM edge_hubs WHERE id = ? AND user_id = ? LIMIT 1`
	var h model.HubNode
	var pinsStr string
	err := db.QueryRowContext(ctx, query, hubID, userID).Scan(&h.ID, &h.UserID, &h.Name, &h.Location, &h.Fingerprint, &h.Online, &h.IsMock, &pinsStr, &h.Hostname, &h.LastSeen, &h.CreatedAt)
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(pinsStr), &h.Pins)
	return &h, nil
}

func (db *DB) GetEdgeHubByFingerprint(ctx context.Context, userID, fingerprint string) (*model.HubNode, error) {
	if fingerprint == "" {
		return nil, sql.ErrNoRows
	}
	query := `SELECT id, user_id, name, location, fingerprint, online, is_mock, pins_json, hostname, last_seen, created_at FROM edge_hubs WHERE fingerprint = ? AND user_id = ? LIMIT 1`
	var h model.HubNode
	var pinsStr string
	err := db.QueryRowContext(ctx, query, fingerprint, userID).Scan(&h.ID, &h.UserID, &h.Name, &h.Location, &h.Fingerprint, &h.Online, &h.IsMock, &pinsStr, &h.Hostname, &h.LastSeen, &h.CreatedAt)
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(pinsStr), &h.Pins)
	return &h, nil
}

func (db *DB) DeleteEdgeHub(ctx context.Context, userID, hubID string) error {
	_, err := db.ExecContext(ctx, `DELETE FROM edge_hubs WHERE id = ? AND user_id = ?`, hubID, userID)
	return err
}

func (db *DB) UpdateEdgeHubStatus(ctx context.Context, userID, hubID string, online, isMock bool, pins []int) error {
	pinsJSON, _ := json.Marshal(pins)
	query := `UPDATE edge_hubs SET online = ?, is_mock = ?, pins_json = ?, last_seen = ? WHERE id = ? AND user_id = ?`
	_, err := db.ExecContext(ctx, query, online, isMock, string(pinsJSON), time.Now(), hubID, userID)
	return err
}

// -------------------------------------------------------------------------
// CAMERAS CRUD
// -------------------------------------------------------------------------

func (db *DB) SaveCamera(ctx context.Context, c *model.Camera) error {
	if c.CreatedAt.IsZero() {
		c.CreatedAt = time.Now()
	}
	query := `INSERT INTO cameras (id, user_id, hub_id, name, room, source, enabled, face_detection, recording, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id, user_id) DO UPDATE SET
			hub_id=excluded.hub_id,
			name=excluded.name,
			room=excluded.room,
			source=excluded.source,
			enabled=excluded.enabled,
			face_detection=excluded.face_detection,
			recording=excluded.recording`
	_, err := db.ExecContext(ctx, query, c.ID, c.UserID, c.HubID, c.Name, c.Room, c.Source, c.Enabled, c.FaceDetection, c.Recording, c.CreatedAt)
	return err
}

func (db *DB) GetCameras(ctx context.Context, userID string) ([]model.Camera, error) {
	rows, err := db.QueryContext(ctx, `SELECT id, user_id, hub_id, name, room, source, enabled, face_detection, recording, created_at FROM cameras WHERE user_id = ? ORDER BY created_at ASC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var cams []model.Camera
	for rows.Next() {
		var c model.Camera
		if err := rows.Scan(&c.ID, &c.UserID, &c.HubID, &c.Name, &c.Room, &c.Source, &c.Enabled, &c.FaceDetection, &c.Recording, &c.CreatedAt); err == nil {
			cams = append(cams, c)
		}
	}
	return cams, nil
}

func (db *DB) DeleteCamera(ctx context.Context, userID, camID string) error {
	_, err := db.ExecContext(ctx, `DELETE FROM cameras WHERE id = ? AND user_id = ?`, camID, userID)
	return err
}

// -------------------------------------------------------------------------
// DEVICES CRUD
// -------------------------------------------------------------------------

func (db *DB) SaveDevice(ctx context.Context, d *model.Device) error {
	query := `INSERT INTO devices (id, user_id, hub_id, name, type, room, state, value, gpio_pin, power_watts, icon, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id, user_id) DO UPDATE SET
			hub_id=excluded.hub_id,
			name=excluded.name,
			type=excluded.type,
			room=excluded.room,
			state=excluded.state,
			value=excluded.value,
			gpio_pin=excluded.gpio_pin,
			power_watts=excluded.power_watts,
			icon=excluded.icon,
			updated_at=excluded.updated_at`
	_, err := db.ExecContext(ctx, query, d.ID, d.UserID, d.HubID, d.Name, string(d.Type), d.Room, d.State, d.Value, d.GPIOPin, d.PowerWatts, d.Icon, d.LastUpdated)
	return err
}

func (db *DB) GetDevices(ctx context.Context, userID string) ([]*model.Device, error) {
	rows, err := db.QueryContext(ctx, `SELECT id, user_id, hub_id, name, type, room, state, value, gpio_pin, power_watts, icon, updated_at FROM devices WHERE user_id = ?`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var devs []*model.Device
	for rows.Next() {
		var d model.Device
		var typeStr string
		if err := rows.Scan(&d.ID, &d.UserID, &d.HubID, &d.Name, &typeStr, &d.Room, &d.State, &d.Value, &d.GPIOPin, &d.PowerWatts, &d.Icon, &d.LastUpdated); err == nil {
			d.Type = model.DeviceType(typeStr)
			devs = append(devs, &d)
		}
	}
	return devs, nil
}

func (db *DB) DeleteDevice(ctx context.Context, userID, devID string) error {
	_, err := db.ExecContext(ctx, `DELETE FROM devices WHERE id = ? AND user_id = ?`, devID, userID)
	return err
}

// -------------------------------------------------------------------------
// SCENES CRUD
// -------------------------------------------------------------------------

func (db *DB) SaveScene(ctx context.Context, s *model.Scene) error {
	actionsJSON, _ := json.Marshal(s.Actions)
	query := `INSERT INTO scenes (id, user_id, name, icon, description, actions_json)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(id, user_id) DO UPDATE SET
			name=excluded.name,
			icon=excluded.icon,
			description=excluded.description,
			actions_json=excluded.actions_json`
	_, err := db.ExecContext(ctx, query, s.ID, s.UserID, s.Name, s.Icon, s.Description, string(actionsJSON))
	return err
}

func (db *DB) GetScenes(ctx context.Context, userID string) ([]model.Scene, error) {
	rows, err := db.QueryContext(ctx, `SELECT id, user_id, name, icon, description, actions_json FROM scenes WHERE user_id = ?`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var scenes []model.Scene
	for rows.Next() {
		var s model.Scene
		var actsStr string
		if err := rows.Scan(&s.ID, &s.UserID, &s.Name, &s.Icon, &s.Description, &actsStr); err == nil {
			_ = json.Unmarshal([]byte(actsStr), &s.Actions)
			scenes = append(scenes, s)
		}
	}
	return scenes, nil
}

func (db *DB) DeleteScene(ctx context.Context, userID, sceneID string) error {
	_, err := db.ExecContext(ctx, `DELETE FROM scenes WHERE id = ? AND user_id = ?`, sceneID, userID)
	return err
}

// -------------------------------------------------------------------------
// SETTINGS
// -------------------------------------------------------------------------

func (db *DB) SaveSettings(ctx context.Context, userID string, s model.Settings) error {
	dataJSON, _ := json.Marshal(s)
	query := `INSERT INTO settings (user_id, data_json, updated_at)
		VALUES (?, ?, ?)
		ON CONFLICT(user_id) DO UPDATE SET
			data_json=excluded.data_json,
			updated_at=excluded.updated_at`
	_, err := db.ExecContext(ctx, query, userID, string(dataJSON), time.Now())
	return err
}

func (db *DB) GetSettings(ctx context.Context, userID string) (*model.Settings, error) {
	var dataJSON string
	err := db.QueryRowContext(ctx, `SELECT data_json FROM settings WHERE user_id = ?`, userID).Scan(&dataJSON)
	if err != nil {
		return nil, err
	}
	var s model.Settings
	if err := json.Unmarshal([]byte(dataJSON), &s); err != nil {
		return nil, err
	}
	return &s, nil
}

// -------------------------------------------------------------------------
// ACTIVITIES
// -------------------------------------------------------------------------

func (db *DB) InsertActivity(ctx context.Context, item model.ActivityItem) error {
	query := `INSERT INTO activities (id, user_id, category, message, source, timestamp)
		VALUES (?, ?, ?, ?, ?)`
	_, err := db.ExecContext(ctx, query, item.ID, item.UserID, item.Category, item.Message, item.Source, item.Timestamp)
	return err
}

func (db *DB) GetActivities(ctx context.Context, userID string, limit int) ([]model.ActivityItem, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := db.QueryContext(ctx, `SELECT id, user_id, category, message, source, timestamp FROM activities WHERE user_id = ? ORDER BY timestamp DESC LIMIT ?`, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var acts []model.ActivityItem
	for rows.Next() {
		var a model.ActivityItem
		if err := rows.Scan(&a.ID, &a.UserID, &a.Category, &a.Message, &a.Source, &a.Timestamp); err == nil {
			acts = append(acts, a)
		}
	}
	// Reverse to chronological order
	for i, j := 0, len(acts)-1; i < j; i, j = i+1, j-1 {
		acts[i], acts[j] = acts[j], acts[i]
	}
	return acts, nil
}

// -------------------------------------------------------------------------
// SNAPSHOTS
// -------------------------------------------------------------------------

func (db *DB) InsertSnapshot(ctx context.Context, s model.CameraSnapshot) error {
	query := `INSERT INTO snapshots (id, user_id, source, data_url, storage_path, storage_url, recognized_name, timestamp)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`
	_, err := db.ExecContext(ctx, query, s.ID, s.UserID, s.Source, s.DataURL, s.StoragePath, s.StorageURL, s.RecognizedName, s.Timestamp)
	return err
}

func (db *DB) GetSnapshots(ctx context.Context, userID string, limit int) ([]model.CameraSnapshot, error) {
	if limit <= 0 {
		limit = 30
	}
	rows, err := db.QueryContext(ctx, `SELECT id, user_id, source, data_url, storage_path, storage_url, recognized_name, timestamp FROM snapshots WHERE user_id = ? ORDER BY timestamp DESC LIMIT ?`, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var snaps []model.CameraSnapshot
	for rows.Next() {
		var s model.CameraSnapshot
		if err := rows.Scan(&s.ID, &s.UserID, &s.Source, &s.DataURL, &s.StoragePath, &s.StorageURL, &s.RecognizedName, &s.Timestamp); err == nil {
			snaps = append(snaps, s)
		}
	}
	return snaps, nil
}

// -------------------------------------------------------------------------
// RECORDINGS
// -------------------------------------------------------------------------

func (db *DB) InsertRecording(ctx context.Context, r model.VideoRecording) error {
	query := `INSERT INTO recordings (id, user_id, camera_id, file_path, file_url, duration_seconds, trigger_reason, recognized_name, file_size, timestamp)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	_, err := db.ExecContext(ctx, query, r.ID, r.UserID, r.CameraID, r.FilePath, r.FileURL, r.DurationSeconds, r.TriggerReason, r.RecognizedName, r.FileSize, r.Timestamp)
	return err
}

func (db *DB) GetRecordings(ctx context.Context, userID string, limit int) ([]model.VideoRecording, error) {
	if limit <= 0 {
		limit = 60
	}
	rows, err := db.QueryContext(ctx, `SELECT id, user_id, camera_id, file_path, file_url, duration_seconds, trigger_reason, recognized_name, file_size, timestamp FROM recordings WHERE user_id = ? ORDER BY timestamp DESC LIMIT ?`, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var recs []model.VideoRecording
	for rows.Next() {
		var r model.VideoRecording
		if err := rows.Scan(&r.ID, &r.UserID, &r.CameraID, &r.FilePath, &r.FileURL, &r.DurationSeconds, &r.TriggerReason, &r.RecognizedName, &r.FileSize, &r.Timestamp); err == nil {
			recs = append(recs, r)
		}
	}
	return recs, nil
}

func (db *DB) DeleteRecording(ctx context.Context, userID, recID string) error {
	_, err := db.ExecContext(ctx, `DELETE FROM recordings WHERE id = ? AND user_id = ?`, recID, userID)
	return err
}

// -------------------------------------------------------------------------
// FACE PROFILES
// -------------------------------------------------------------------------

func (db *DB) SaveFaceProfile(ctx context.Context, p model.FaceProfile) error {
	query := `INSERT INTO face_profiles (id, user_id, name, role, action_device_id, action_type, action_label, cooldown_sec, confidence, photo_url, last_seen)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id, user_id) DO UPDATE SET
			name=excluded.name,
			role=excluded.role,
			action_device_id=excluded.action_device_id,
			action_type=excluded.action_type,
			action_label=excluded.action_label,
			cooldown_sec=excluded.cooldown_sec,
			confidence=excluded.confidence,
			photo_url=excluded.photo_url,
			last_seen=excluded.last_seen`
	_, err := db.ExecContext(ctx, query, p.ID, p.UserID, p.Name, p.Role, p.ActionDeviceID, p.ActionType, p.ActionLabel, p.CooldownSec, p.Confidence, p.PhotoURL, p.LastSeen)
	return err
}

func (db *DB) GetFaceProfiles(ctx context.Context, userID string) ([]model.FaceProfile, error) {
	rows, err := db.QueryContext(ctx, `SELECT id, user_id, name, role, action_device_id, action_type, action_label, cooldown_sec, confidence, photo_url, last_seen FROM face_profiles WHERE user_id = ?`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var profiles []model.FaceProfile
	for rows.Next() {
		var p model.FaceProfile
		if err := rows.Scan(&p.ID, &p.UserID, &p.Name, &p.Role, &p.ActionDeviceID, &p.ActionType, &p.ActionLabel, &p.CooldownSec, &p.Confidence, &p.PhotoURL, &p.LastSeen); err == nil {
			profiles = append(profiles, p)
		}
	}
	return profiles, nil
}

func (db *DB) DeleteFaceProfile(ctx context.Context, userID, profileID string) error {
	_, err := db.ExecContext(ctx, `DELETE FROM face_profiles WHERE id = ? AND user_id = ?`, profileID, userID)
	return err
}
