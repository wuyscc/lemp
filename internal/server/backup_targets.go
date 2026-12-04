package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"

	"meow/internal/api"
	"meow/internal/helper"
)

// BackupTarget is a remote destination for archives. Config carries only
// non-secret settings; credentials are write-only (SecretSet says whether
// they are stored) and are sealed like job passphrases (see Backups).
type BackupTarget struct {
	ID        int64             `json:"id"`
	Name      string            `json:"name"`
	Type      string            `json:"type"`
	Config    helper.TargetSpec `json:"config"`
	SecretSet bool              `json:"secret_set"`
	Jobs      int               `json:"jobs"`          // jobs pushing to it
	Copies    int               `json:"remote_copies"` // runs whose archive lives there
	CreatedAt time.Time         `json:"created_at"`
	UpdatedAt time.Time         `json:"updated_at"`

	secret []byte
}

// targetSecrets is what gets sealed. Empty fields on update keep the stored value.
type targetSecrets struct {
	SecretKey  string `json:"secret_key,omitempty"`
	Password   string `json:"password,omitempty"`
	PrivateKey string `json:"private_key,omitempty"`
}

type targetReq struct {
	Name    string            `json:"name" validate:"required,max=64"`
	Type    string            `json:"type" validate:"required,oneof=s3 sftp"`
	Config  helper.TargetSpec `json:"config"`
	Secrets targetSecrets     `json:"secrets"`
}

type targetTestReq struct {
	ID      *int64            `json:"id" validate:"omitempty,min=1"` // an existing target supplies the secrets left empty
	Type    string            `json:"type" validate:"required,oneof=s3 sftp"`
	Config  helper.TargetSpec `json:"config"`
	Secrets targetSecrets     `json:"secrets"`
}

var (
	targetSort = []string{"name", "type", "created_at"}
)

const targetCols = `id, name, type, config, secret, created_at, updated_at,
	(SELECT COUNT(*) FROM backup_jobs j WHERE j.target_id = backup_targets.id),
	(SELECT COUNT(*) FROM backup_runs r WHERE r.target_id = backup_targets.id AND r.remote_status = 'ok')`

func scanTarget(r scanner) (*BackupTarget, error) {
	var t BackupTarget
	var cfg string
	var created, updated int64
	if err := r.Scan(&t.ID, &t.Name, &t.Type, &cfg, &t.secret, &created, &updated, &t.Jobs, &t.Copies); err != nil {
		return nil, err
	}
	json.Unmarshal([]byte(cfg), &t.Config)
	t.Config.Type = t.Type
	t.SecretSet = len(t.secret) > 0
	t.CreatedAt, t.UpdatedAt = time.Unix(created, 0).UTC(), time.Unix(updated, 0).UTC()
	return &t, nil
}

func (b *Backups) target(id int64) (*BackupTarget, error) {
	t, err := scanTarget(b.db.QueryRow(`SELECT `+targetCols+` FROM backup_targets WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, api.Err(fiber.StatusNotFound, "not_found", "backup target not found")
	}
	return t, err
}

func (b *Backups) openSecrets(t *BackupTarget) (targetSecrets, error) {
	var s targetSecrets
	if len(t.secret) == 0 {
		return s, nil
	}
	raw, err := b.open(t.secret)
	if err != nil {
		return s, err
	}
	err = json.Unmarshal([]byte(raw), &s)
	return s, err
}

func (s targetSecrets) apply(spec helper.TargetSpec) helper.TargetSpec {
	spec.SecretKey, spec.Password, spec.PrivateKey = s.SecretKey, s.Password, s.PrivateKey
	return spec
}

// targetSpec is the full spec (with credentials) the helper needs.
func (b *Backups) targetSpec(id int64) (helper.TargetSpec, error) {
	t, err := b.target(id)
	if err != nil {
		return helper.TargetSpec{}, err
	}
	s, err := b.openSecrets(t)
	if err != nil {
		return helper.TargetSpec{}, err
	}
	return s.apply(t.Config), nil
}

// merge builds the spec to store or test from a request and the stored
// target (nil on create). Credentials left empty are kept from the stored one
// of the same type; supplying a new password drops a stored key and vice versa.
func merge(typ string, cfg helper.TargetSpec, in targetSecrets, prev *BackupTarget, prevSecrets targetSecrets) (helper.TargetSpec, targetSecrets, error) {
	cfg.Type = typ
	cfg.SecretKey, cfg.Password, cfg.PrivateKey = "", "", ""
	if in.Password != "" && in.PrivateKey != "" {
		return cfg, in, queryErr("secrets.password", "set either a password or a private key, not both")
	}
	out := in
	if prev != nil && prev.Type == typ {
		if out.SecretKey == "" {
			out.SecretKey = prevSecrets.SecretKey
		}
		if in.PrivateKey == "" && in.Password == "" {
			out.Password, out.PrivateKey = prevSecrets.Password, prevSecrets.PrivateKey
		}
	}
	if typ == helper.TargetS3 {
		out.Password, out.PrivateKey = "", ""
	} else {
		out.SecretKey = ""
	}
	return out.apply(cfg), out, nil
}

// specErr turns a helper spec check failure into a 422 on the request field.
func specErr(field, msg string) error {
	switch field {
	case "secret_key", "password", "private_key":
		field = "secrets." + field
	case "type":
	default:
		field = "config." + field
	}
	return queryErr(field, msg)
}

func (b *Backups) loadForMerge(id *int64) (*BackupTarget, targetSecrets, error) {
	if id == nil {
		return nil, targetSecrets{}, nil
	}
	prev, err := b.target(*id)
	if err != nil {
		return nil, targetSecrets{}, err
	}
	s, err := b.openSecrets(prev)
	return prev, s, err
}

func (b *Backups) listTargets(c fiber.Ctx) error {
	q, err := api.ParseList(c, targetSort, nil, "name")
	if err != nil {
		return err
	}
	where, args := "1=1", []any{}
	if q.Q != "" {
		where, args = `name LIKE ? ESCAPE '\'`, append(args, likeEscape(q.Q))
	}
	var total int
	if err := b.db.QueryRow(`SELECT COUNT(*) FROM backup_targets WHERE `+where, args...).Scan(&total); err != nil {
		return err
	}
	order := q.Sort.Field // allowlisted by ParseList
	if q.Sort.Desc {
		order += " DESC"
	}
	rows, err := b.db.Query(`SELECT `+targetCols+` FROM backup_targets WHERE `+where+` ORDER BY `+order+`, id LIMIT ? OFFSET ?`,
		append(args, q.PerPage, q.Offset())...)
	if err != nil {
		return err
	}
	defer rows.Close()
	out := []*BackupTarget{}
	for rows.Next() {
		t, err := scanTarget(rows)
		if err != nil {
			return err
		}
		out = append(out, t)
	}
	return api.List(c, out, q, total)
}

// store validates in (merged with prev) and returns what to persist.
func (b *Backups) store(in targetReq, prev *BackupTarget, prevSecrets targetSecrets) (cfg string, secret []byte, err error) {
	spec, sec, err := merge(in.Type, in.Config, in.Secrets, prev, prevSecrets)
	if err != nil {
		return "", nil, err
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		return "", nil, queryErr("name", "is required")
	}
	if f, m := spec.Check(true); f != "" {
		return "", nil, specErr(f, m)
	}
	var id int64 = -1
	if prev != nil {
		id = prev.ID
	}
	var one int
	if b.db.QueryRow(`SELECT 1 FROM backup_targets WHERE name = ? AND id != ?`, in.Name, id).Scan(&one) == nil {
		return "", nil, queryErr("name", "is already used by another target")
	}
	raw, _ := json.Marshal(sec)
	if secret, err = b.seal(string(raw)); err != nil {
		if errors.Is(err, errNoKey) {
			return "", nil, api.Err(fiber.StatusServiceUnavailable, "no_key", "storing credentials is not available: no key file is configured")
		}
		log.Printf("backups: seal: %v", err)
		return "", nil, err
	}
	pub := spec
	pub.SecretKey, pub.Password, pub.PrivateKey = "", "", ""
	cb, _ := json.Marshal(pub)
	return string(cb), secret, nil
}

func (b *Backups) createTarget(c fiber.Ctx) error {
	in, err := api.Bind[targetReq](c)
	if err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	cfg, secret, err := b.store(in, nil, targetSecrets{})
	if err != nil {
		return err
	}
	t := b.now().Unix()
	res, err := b.db.Exec(`INSERT INTO backup_targets (name, type, config, secret, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`,
		strings.TrimSpace(in.Name), in.Type, cfg, secret, t, t)
	if err != nil {
		return err
	}
	id, _ := res.LastInsertId()
	out, err := b.target(id)
	if err != nil {
		return err
	}
	return c.Status(fiber.StatusCreated).JSON(api.Envelope{Data: out})
}

func (b *Backups) updateTarget(c fiber.Ctx) error {
	id, err := idParam(c, "backup target")
	if err != nil {
		return err
	}
	in, err := api.Bind[targetReq](c)
	if err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	prev, prevSecrets, err := b.loadForMerge(&id)
	if err != nil {
		return err
	}
	if in.Type != prev.Type && (prev.Jobs > 0 || prev.Copies > 0) {
		return queryErr("type", "cannot be changed while jobs or remote copies use this target")
	}
	cfg, secret, err := b.store(in, prev, prevSecrets)
	if err != nil {
		return err
	}
	if _, err := b.db.Exec(`UPDATE backup_targets SET name = ?, type = ?, config = ?, secret = ?, updated_at = ? WHERE id = ?`,
		strings.TrimSpace(in.Name), in.Type, cfg, secret, b.now().Unix(), id); err != nil {
		return err
	}
	out, err := b.target(id)
	if err != nil {
		return err
	}
	return api.OK(c, out)
}

func (b *Backups) deleteTarget(c fiber.Ctx) error {
	id, err := idParam(c, "backup target")
	if err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	t, err := b.target(id)
	if err != nil {
		return err
	}
	if t.Jobs > 0 || t.Copies > 0 {
		return api.Err(fiber.StatusConflict, "in_use", "this target is used by backup jobs or holds remote copies; remove those first")
	}
	if _, err := b.db.Exec(`DELETE FROM backup_targets WHERE id = ?`, id); err != nil {
		return err
	}
	return api.OK(c, fiber.Map{})
}

// TargetTest is the result of a connection test; Error is a fixed token.
type TargetTest struct {
	OK          bool   `json:"ok"`
	Error       string `json:"error"`
	Fingerprint string `json:"fingerprint"` // sftp: the host key the server presented
	Pinned      bool   `json:"pinned"`      // sftp: the presented key matched the pinned one
}

// testTarget connects with the given settings (unsaved or saved) and, for an
// sftp target without a pinned host key, only reports the server's
// fingerprint for the admin to confirm; it does not send credentials then.
func (b *Backups) testTarget(c fiber.Ctx) error {
	in, err := api.Bind[targetTestReq](c)
	if err != nil {
		return err
	}
	prev, prevSecrets, err := b.loadForMerge(in.ID)
	if err != nil {
		return err
	}
	spec, _, err := merge(in.Type, in.Config, in.Secrets, prev, prevSecrets)
	if err != nil {
		return err
	}
	if f, m := spec.Check(false); f != "" {
		return specErr(f, m)
	}
	ctx, cancel := context.WithTimeout(context.Background(), helperTimeout)
	defer cancel()
	var res helper.TargetTestResult
	if err := b.h.Call(ctx, helper.ActionBackupTargetTest, helper.TargetTestArgs{Target: spec}, &res); err != nil {
		log.Printf("backups: target test: %v", err)
		return api.OK(c, TargetTest{Error: errToken(err)})
	}
	return api.OK(c, TargetTest{OK: res.Writable, Fingerprint: res.Fingerprint, Pinned: res.Pinned})
}
