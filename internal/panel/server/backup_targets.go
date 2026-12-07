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

	"meow/internal/panel/api"
	"meow/internal/panel/helper"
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

type targetReq struct {
	Name    string               `json:"name" validate:"required,max=64"`
	Type    string               `json:"type" validate:"required,oneof=s3 sftp"`
	Config  helper.TargetSpec    `json:"config"`
	Secrets helper.TargetSecrets `json:"secrets"`
}

type targetTestReq struct {
	ID      *int64               `json:"id" validate:"omitempty,min=1"` // an existing target supplies the secrets left empty
	Type    string               `json:"type" validate:"required,oneof=s3 sftp"`
	Config  helper.TargetSpec    `json:"config"`
	Secrets helper.TargetSecrets `json:"secrets"`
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

func (b *Backups) openSecrets(t *BackupTarget) (helper.TargetSecrets, error) {
	var s helper.TargetSecrets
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
	return t.Config.WithSecrets(s), nil
}

func asFieldErr(err error) error {
	var fe *helper.TargetFieldError
	if errors.As(err, &fe) {
		return queryErr(fe.Field, fe.Message)
	}
	return err
}

func (b *Backups) loadForMerge(id *int64) (*BackupTarget, helper.TargetSecrets, error) {
	if id == nil {
		return nil, helper.TargetSecrets{}, nil
	}
	prev, err := b.target(*id)
	if err != nil {
		return nil, helper.TargetSecrets{}, err
	}
	s, err := b.openSecrets(prev)
	return prev, s, err
}

// ListTargets returns a paginated, filtered list of backup targets and the total count.
func (b *Backups) ListTargets(q api.ListQuery) ([]*BackupTarget, int, error) {
	where, args := "1=1", []any{}
	if q.Q != "" {
		where, args = `name LIKE ? ESCAPE '\'`, append(args, likeEscape(q.Q))
	}
	var total int
	if err := b.db.QueryRow(`SELECT COUNT(*) FROM backup_targets WHERE `+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	order := q.Sort.Field // allowlisted by ParseList
	if q.Sort.Desc {
		order += " DESC"
	}
	rows, err := b.db.Query(`SELECT `+targetCols+` FROM backup_targets WHERE `+where+` ORDER BY `+order+`, id LIMIT ? OFFSET ?`,
		append(args, q.PerPage, q.Offset())...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []*BackupTarget{}
	for rows.Next() {
		t, err := scanTarget(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, t)
	}
	return out, total, nil
}

// store validates in (merged with prev) and returns what to persist.
func (b *Backups) store(in targetReq, prev *BackupTarget, prevSecrets helper.TargetSecrets) (cfg string, secret []byte, err error) {
	prevType := ""
	if prev != nil {
		prevType = prev.Type
	}
	spec, sec, err := helper.MergeTarget(in.Type, in.Config, in.Secrets, prevType, prevSecrets)
	if err != nil {
		return "", nil, asFieldErr(err)
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		return "", nil, queryErr("name", "is required")
	}
	if f, m := spec.CheckInput(true); f != "" {
		return "", nil, queryErr(f, m)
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
	cb, _ := json.Marshal(spec.WithoutSecrets())
	return string(cb), secret, nil
}

// CreateTarget validates and stores a new remote backup target.
func (b *Backups) CreateTarget(in targetReq) (*BackupTarget, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	cfg, secret, err := b.store(in, nil, helper.TargetSecrets{})
	if err != nil {
		return nil, err
	}
	t := b.now().Unix()
	res, err := b.db.Exec(`INSERT INTO backup_targets (name, type, config, secret, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`,
		strings.TrimSpace(in.Name), in.Type, cfg, secret, t, t)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return b.target(id)
}

// UpdateTarget validates and updates an existing remote backup target.
func (b *Backups) UpdateTarget(id int64, in targetReq) (*BackupTarget, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	prev, prevSecrets, err := b.loadForMerge(&id)
	if err != nil {
		return nil, err
	}
	if in.Type != prev.Type && (prev.Jobs > 0 || prev.Copies > 0) {
		return nil, queryErr("type", "cannot be changed while jobs or remote copies use this target")
	}
	cfg, secret, err := b.store(in, prev, prevSecrets)
	if err != nil {
		return nil, err
	}
	if _, err := b.db.Exec(`UPDATE backup_targets SET name = ?, type = ?, config = ?, secret = ?, updated_at = ? WHERE id = ?`,
		strings.TrimSpace(in.Name), in.Type, cfg, secret, b.now().Unix(), id); err != nil {
		return nil, err
	}
	return b.target(id)
}

// DeleteTarget deletes a backup target if no jobs or remote copies reference it.
func (b *Backups) DeleteTarget(id int64) error {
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
	return nil
}

// TargetTest is the result of a connection test; Error is a fixed token.
type TargetTest struct {
	OK          bool   `json:"ok"`
	Error       string `json:"error"`
	Fingerprint string `json:"fingerprint"` // sftp: the host key the server presented
	Pinned      bool   `json:"pinned"`      // sftp: the presented key matched the pinned one
}

// TestTarget connects with the given settings (unsaved or saved) and, for an
// sftp target without a pinned host key, only reports the server's
// fingerprint for the admin to confirm; it does not send credentials then.
func (b *Backups) TestTarget(ctx context.Context, in targetTestReq) (TargetTest, error) {
	prev, prevSecrets, err := b.loadForMerge(in.ID)
	if err != nil {
		return TargetTest{}, err
	}
	prevType := ""
	if prev != nil {
		prevType = prev.Type
	}
	spec, _, err := helper.MergeTarget(in.Type, in.Config, in.Secrets, prevType, prevSecrets)
	if err != nil {
		return TargetTest{}, asFieldErr(err)
	}
	if f, m := spec.CheckInput(false); f != "" {
		return TargetTest{}, queryErr(f, m)
	}
	cctx, cancel := context.WithTimeout(ctx, helperTimeout)
	defer cancel()
	var res helper.TargetTestResult
	if err := b.h.Call(cctx, helper.ActionBackupTargetTest, helper.TargetTestArgs{Target: spec}, &res); err != nil {
		log.Printf("backups: target test: %v", err)
		return TargetTest{Error: errToken(err)}, nil
	}
	return TargetTest{OK: res.Writable, Fingerprint: res.Fingerprint, Pinned: res.Pinned}, nil
}

// ---- HTTP handlers ----

func (h *backupHandler) listTargets(c fiber.Ctx) error {
	q, err := api.ParseList(c, targetSort, nil, "name")
	if err != nil {
		return err
	}
	out, total, err := h.bk.ListTargets(q)
	if err != nil {
		return err
	}
	return api.List(c, out, q, total)
}

func (h *backupHandler) createTarget(c fiber.Ctx) error {
	in, err := api.Bind[targetReq](c)
	if err != nil {
		return err
	}
	out, err := h.bk.CreateTarget(in)
	if err != nil {
		return err
	}
	return c.Status(fiber.StatusCreated).JSON(api.Envelope{Data: out})
}

func (h *backupHandler) updateTarget(c fiber.Ctx) error {
	id, err := idParam(c, "backup target")
	if err != nil {
		return err
	}
	in, err := api.Bind[targetReq](c)
	if err != nil {
		return err
	}
	out, err := h.bk.UpdateTarget(id, in)
	if err != nil {
		return err
	}
	return api.OK(c, out)
}

func (h *backupHandler) deleteTarget(c fiber.Ctx) error {
	id, err := idParam(c, "backup target")
	if err != nil {
		return err
	}
	if err := h.bk.DeleteTarget(id); err != nil {
		return err
	}
	return api.OK(c, fiber.Map{})
}

func (h *backupHandler) testTarget(c fiber.Ctx) error {
	in, err := api.Bind[targetTestReq](c)
	if err != nil {
		return err
	}
	res, err := h.bk.TestTarget(context.Background(), in)
	if err != nil {
		return err
	}
	return api.OK(c, res)
}
