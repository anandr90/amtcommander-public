package fleet

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"time"

	_ "modernc.org/sqlite"
)

const schema = `
CREATE TABLE IF NOT EXISTS credentials (
	id TEXT PRIMARY KEY,
	revision INTEGER NOT NULL,
	key_id TEXT NOT NULL,
	nonce BLOB NOT NULL,
	ciphertext BLOB NOT NULL
);
CREATE TABLE IF NOT EXISTS profiles (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL COLLATE NOCASE UNIQUE,
	revision INTEGER NOT NULL,
	paused INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS machines (
	id TEXT PRIMARY KEY,
	address TEXT NOT NULL UNIQUE,
	profile_id TEXT REFERENCES profiles(id),
	hardware_id TEXT UNIQUE,
	due_at INTEGER,
	manual INTEGER NOT NULL,
	state BLOB NOT NULL
);
CREATE INDEX IF NOT EXISTS machines_due ON machines(due_at);
CREATE INDEX IF NOT EXISTS machines_profile ON machines(profile_id);
` + operationsSchema + `
CREATE TABLE IF NOT EXISTS audit (
	id INTEGER PRIMARY KEY,
	at INTEGER NOT NULL,
	actor TEXT NOT NULL,
	target TEXT NOT NULL,
	action TEXT NOT NULL,
	outcome TEXT NOT NULL
);
`

const operationsSchema = `CREATE TABLE IF NOT EXISTS operations (
	id TEXT PRIMARY KEY,
	actor TEXT NOT NULL,
	idempotency_key TEXT NOT NULL,
	machine_id TEXT NOT NULL,
	revision INTEGER NOT NULL,
	action TEXT NOT NULL,
	status TEXT NOT NULL,
	target_address TEXT NOT NULL DEFAULT '',
	expected_address TEXT NOT NULL DEFAULT '',
	initial_power TEXT NOT NULL,
	observed_power TEXT NOT NULL DEFAULT '',
	observed_at INTEGER,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	UNIQUE(actor, idempotency_key)
);
CREATE INDEX IF NOT EXISTS operations_machine ON operations(machine_id, revision);
`

type querier interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func openDB(path string) (*sql.DB, error) {
	if path == "" {
		return nil, errors.New("fleet database path is required")
	}
	dsn := "file::memory:"
	if path != ":memory:" {
		path, err := filepath.Abs(path)
		if err != nil {
			return nil, err
		}
		file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			return nil, err
		}
		if err = file.Close(); err != nil {
			return nil, err
		}
		dsn = (&url.URL{Scheme: "file", Path: path}).String()
	}
	db, err := sql.Open("sqlite", dsn+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=synchronous(FULL)")
	if err != nil {
		return nil, err
	}
	// A single connection also makes a temporary in-memory database reusable.
	db.SetMaxOpenConns(1)
	_, err = db.Exec(schema)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	// Older stores tied historical receipts to the current enrollment. Keep their
	// original machine ID and idempotency keys when a machine leaves the fleet.
	var legacy int
	if err = db.QueryRow(`SELECT count(*) FROM pragma_foreign_key_list('operations') WHERE "table"='machines'`).Scan(&legacy); err == nil && legacy != 0 {
		err = migrateOperationHistory(db)
	}
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

func migrateOperationHistory(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	const columns = "rowid,id,actor,idempotency_key,machine_id,revision,action,status,target_address,expected_address,initial_power,observed_power,observed_at,created_at,updated_at"
	_, err = tx.Exec(`ALTER TABLE operations RENAME TO old_operations;
        DROP INDEX operations_machine;` + operationsSchema +
		"INSERT INTO operations (" + columns + ") SELECT " + columns + " FROM old_operations; DROP TABLE old_operations;")
	if err != nil {
		return err
	}
	return tx.Commit()
}

type login struct {
	Username string
	Password string
}

type keyring struct {
	active string
	keys   map[string]cipher.AEAD
}

func makeKeyring(options Options) (keyring, error) {
	keyring := keyring{active: options.KeyID, keys: make(map[string]cipher.AEAD)}
	keys := make(map[string][]byte, len(options.Keys)+1)
	for id, key := range options.Keys {
		keys[id] = key
	}
	if len(options.Key) != 0 {
		if keyring.active == "" {
			sum := sha256.Sum256(options.Key)
			keyring.active = hex.EncodeToString(sum[:8])
		}
		keys[keyring.active] = options.Key
	}
	for id, key := range keys {
		if id == "" || len(key) != 32 {
			return keyring, errors.New("fleet keyring requires named 32-byte keys")
		}
		block, err := aes.NewCipher(key)
		if err != nil {
			return keyring, err
		}
		aead, err := cipher.NewGCM(block)
		if err != nil {
			return keyring, err
		}
		keyring.keys[id] = aead
	}
	if keyring.keys[keyring.active] == nil {
		return keyring, errors.New("active fleet encryption key is required")
	}
	return keyring, nil
}

func credentialAAD(id string, revision int64, keyID string) []byte {
	return []byte(id + "\x00" + strconv.FormatInt(revision, 10) + "\x00" + keyID)
}

func (k keyring) put(ctx context.Context, db querier, id string, revision int64, credentials login) error {
	plaintext, err := json.Marshal(credentials)
	if err != nil {
		return err
	}
	defer clear(plaintext)
	aead := k.keys[k.active]
	nonce := make([]byte, aead.NonceSize())
	if _, err = rand.Read(nonce); err != nil {
		return err
	}
	encrypted := aead.Seal(nil, nonce, plaintext, credentialAAD(id, revision, k.active))
	_, err = db.ExecContext(ctx, `
		INSERT INTO credentials(id, revision, key_id, nonce, ciphertext) VALUES(?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET revision=excluded.revision, key_id=excluded.key_id,
		nonce=excluded.nonce, ciphertext=excluded.ciphertext`, id, revision, k.active, nonce, encrypted)
	return err
}

func (k keyring) get(ctx context.Context, db querier, id string, revision int64) (login, error) {
	var credentials login
	var keyID string
	var nonce, encrypted []byte
	err := db.QueryRowContext(ctx, "SELECT key_id, nonce, ciphertext FROM credentials WHERE id=? AND revision=?", id, revision).Scan(&keyID, &nonce, &encrypted)
	if err != nil {
		return credentials, err
	}
	aead := k.keys[keyID]
	if aead == nil || len(nonce) != aead.NonceSize() {
		return credentials, errors.New("could not open encrypted fleet credential")
	}
	plaintext, err := aead.Open(nil, nonce, encrypted, credentialAAD(id, revision, keyID))
	if err != nil {
		return credentials, errors.New("could not open encrypted fleet credential")
	}
	defer clear(plaintext)
	err = json.Unmarshal(plaintext, &credentials)
	return credentials, err
}

func (k keyring) rewrap(ctx context.Context, db querier) error {
	type credentialRef struct {
		id       string
		revision int64
	}
	rows, err := db.QueryContext(ctx, "SELECT id, revision, key_id FROM credentials WHERE key_id<>?", k.active)
	if err != nil {
		return err
	}
	var old []credentialRef
	for rows.Next() {
		var ref credentialRef
		var keyID string
		if err = rows.Scan(&ref.id, &ref.revision, &keyID); err != nil {
			_ = rows.Close()
			return err
		}
		if k.keys[keyID] == nil {
			_ = rows.Close()
			return errors.New("fleet database requires a key missing from the keyring")
		}
		old = append(old, ref)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, ref := range old {
		credentials, err := k.get(ctx, db, ref.id, ref.revision)
		if err != nil {
			return err
		}
		if err := k.put(ctx, db, ref.id, ref.revision, credentials); err != nil {
			return err
		}
	}
	return nil
}

func loadMachine(ctx context.Context, db querier, id string) (machineRecord, error) {
	var m machineRecord
	var data []byte
	if err := db.QueryRowContext(ctx, "SELECT state FROM machines WHERE id=?", id).Scan(&data); err != nil {
		return m, err
	}
	err := json.Unmarshal(data, &m)
	return m, err
}

func loadMachines(ctx context.Context, db querier, query string, args ...any) ([]machineRecord, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	machines := make([]machineRecord, 0)
	for rows.Next() {
		var data []byte
		var m machineRecord
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(data, &m); err != nil {
			return nil, err
		}
		machines = append(machines, m)
	}
	return machines, rows.Err()
}

func saveMachine(ctx context.Context, db querier, m machineRecord) error {
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	var due any
	if m.NextRetryAt != nil {
		due = m.NextRetryAt.UnixMilli()
	}
	_, err = db.ExecContext(ctx, `
		INSERT INTO machines(id, address, profile_id, hardware_id, due_at, manual, state)
		VALUES(?, ?, NULLIF(?, ''), NULLIF(?, ''), ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET address=excluded.address, profile_id=excluded.profile_id, hardware_id=excluded.hardware_id,
		due_at=excluded.due_at, manual=excluded.manual, state=excluded.state`, m.ID, m.Address, m.ProfileID, m.HardwareID, due, m.AttemptSource == "manual", data)
	return err
}

func audit(ctx context.Context, db querier, time time.Time, actor, target, action, outcome string) error {
	_, err := db.ExecContext(ctx, "INSERT INTO audit(at, actor, target, action, outcome) VALUES(?, ?, ?, ?, ?)",
		time.UnixMilli(), actor, target, action, outcome)
	return err
}

func sameIdentity(ctx context.Context, db querier, m machineRecord, address, hardwareID string) error {
	var other string
	err := db.QueryRowContext(ctx, `
		SELECT id FROM machines WHERE id<>? AND (address=? OR (?<>'' AND hardware_id=?)) LIMIT 1`,
		m.ID, address, hardwareID, hardwareID).Scan(&other)
	switch {
	case err == nil:
		return conflict("that AMT endpoint or device is already enrolled")
	case !errors.Is(err, sql.ErrNoRows):
		return err
	case m.HardwareID != "" && hardwareID != "" && m.HardwareID != hardwareID:
		return conflict("the reported AMT hardware identity changed")
	default:
		return nil
	}
}

func lookupProfile(ctx context.Context, db querier, id string) (profileRecord, error) {
	var p profileRecord
	err := db.QueryRowContext(ctx, `
		SELECT id, name, revision, paused, (SELECT COUNT(*) FROM machines WHERE profile_id=profiles.id)
		FROM profiles WHERE id=?`, id).Scan(&p.ID, &p.Name, &p.revision, &p.paused, &p.MachineCount)
	return p, err
}

func randomID() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", fmt.Errorf("generate fleet identifier: %w", err)
	}
	return hex.EncodeToString(value[:]), nil
}
