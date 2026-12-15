package backups

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"time"

	"meow/internal/panel/helper/rpc"
	"meow/internal/panel/sealedcfg"
)

// BackupTarget is a remote destination for archives. Config carries only
// non-secret settings; credentials are write-only (SecretSet says whether
// they are stored) and are sealed like job passphrases (see Backups).
type BackupTarget struct {
	ID        int64          `json:"id"`
	Name      string         `json:"name"`
	Type      string         `json:"type"`
	Config    rpc.TargetSpec `json:"config"`
	SecretSet bool           `json:"secret_set"`
	Jobs      int            `json:"jobs"`          // jobs pushing to it
	Copies    int            `json:"remote_copies"` // runs whose archive lives there
	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`

	secret []byte
}

type TargetInput struct {
	Name    string            `json:"name" validate:"required,max=64"`
	Type    string            `json:"type" validate:"required,oneof=s3 sftp"`
	Config  rpc.TargetSpec    `json:"config"`
	Secrets rpc.TargetSecrets `json:"secrets"`
}

type TargetTestInput struct {
	ID      *int64            `json:"id" validate:"omitempty,min=1"` // an existing target supplies the secrets left empty
	Type    string            `json:"type" validate:"required,oneof=s3 sftp"`
	Config  rpc.TargetSpec    `json:"config"`
	Secrets rpc.TargetSecrets `json:"secrets"`
}

var (
	TargetSort     = []string{"name", "type", "created_at"}
	targetSortCols = map[string]string{
		"name":       "name",
		"type":       "type",
		"created_at": "created_at",
	}
)

const targetCols = `id, name, type, config, secret, created_at, updated_at,
	(SELECT COUNT(*) FROM backup_jobs j WHERE j.target_id = backup_targets.id),
	(SELECT COUNT(*) FROM backup_runs r WHERE r.target_id = backup_targets.id AND r.remote_status = 'ok' AND r.cleanup_pending = 0)`

// A run reserves its destination from admission through any remote cleanup.
// Keep this check in the mutation so an upload cannot race a target edit.
const targetHasNoRemoteRuns = `NOT EXISTS (SELECT 1 FROM backup_runs r WHERE r.target_id = backup_targets.id AND (
	r.remote_status IN ('ok', 'running', '` + remoteUploadQueued + `')
	OR r.remote_error IN ('interrupted', '` + uploadUnconfirmedError + `', '` + rpc.CodeUploadUnverified + `')
	OR (r.remote_status = '' AND r.status IN ('running', 'ok'))
))`

const targetUnused = `NOT EXISTS (SELECT 1 FROM backup_jobs j WHERE j.target_id = backup_targets.id) AND ` + targetHasNoRemoteRuns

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
		return nil, newError(KindNotFound, "not_found", "backup target not found")
	}
	return t, err
}

func (b *Backups) openSecrets(t *BackupTarget) (rpc.TargetSecrets, error) {
	var s rpc.TargetSecrets
	err := sealedcfg.OpenSecrets(b.sealer, "backup-target", t.secret, &s)
	return s, err
}

// targetSpec is the full spec (with credentials) the helper needs.
func (b *Backups) targetSpec(id int64) (rpc.TargetSpec, error) {
	t, err := b.target(id)
	if err != nil {
		return rpc.TargetSpec{}, err
	}
	s, err := b.openSecrets(t)
	if err != nil {
		return rpc.TargetSpec{}, err
	}
	return t.Config.WithSecrets(s), nil
}

func asFieldErr(err error) error {
	var fe *rpc.TargetFieldError
	if errors.As(err, &fe) {
		return fieldErr(fe.Field, fe.Message)
	}
	return err
}

func (b *Backups) loadForMerge(id *int64) (*BackupTarget, rpc.TargetSecrets, error) {
	if id == nil {
		return nil, rpc.TargetSecrets{}, nil
	}
	prev, err := b.target(*id)
	if err != nil {
		return nil, rpc.TargetSecrets{}, err
	}
	s, err := b.openSecrets(prev)
	return prev, s, err
}

// ListTargets returns a paginated, filtered list of backup targets and the total count.
func (b *Backups) ListTargets(q ListQuery) ([]*BackupTarget, int, error) {
	where, args := "1=1", []any{}
	if q.Q != "" {
		where, args = `name LIKE ? ESCAPE '\'`, append(args, likeEscape(q.Q))
	}
	var total int
	if err := b.db.QueryRow(`SELECT COUNT(*) FROM backup_targets WHERE `+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	order, err := resolveSort(q.SortField, "name", targetSortCols, q.SortDesc)
	if err != nil {
		return nil, 0, err
	}
	perPage := q.PerPage
	if perPage <= 0 {
		perPage = 20
	}
	rows, err := b.db.Query(`SELECT `+targetCols+` FROM backup_targets WHERE `+where+` ORDER BY `+order+`, id LIMIT ? OFFSET ?`,
		append(args, perPage, q.Offset)...)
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
func (b *Backups) store(in TargetInput, prev *BackupTarget, prevSecrets rpc.TargetSecrets) (cfg string, secret []byte, err error) {
	prevType := ""
	if prev != nil {
		prevType = prev.Type
	}
	spec, sec, err := rpc.MergeTarget(in.Type, in.Config, in.Secrets, prevType, prevSecrets)
	if err != nil {
		return "", nil, asFieldErr(err)
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		return "", nil, fieldErr("name", "is required")
	}
	if f, m := spec.CheckInput(true); f != "" {
		return "", nil, fieldErr(f, m)
	}
	var id int64 = -1
	if prev != nil {
		id = prev.ID
	}
	var one int
	if b.db.QueryRow(`SELECT 1 FROM backup_targets WHERE name = ? AND id != ?`, in.Name, id).Scan(&one) == nil {
		return "", nil, fieldErr("name", "is already used by another target")
	}
	if secret, err = sealedcfg.SealSecrets(b.sealer, "backup-target", sec, ""); err != nil {
		if !sealedcfg.IsKind(err, KindUnavailable) {
			log.Printf("backups: seal: %v", err)
		}
		return "", nil, err
	}
	cb, _ := json.Marshal(spec.WithoutSecrets())
	return string(cb), secret, nil
}

// CreateTarget validates and stores a new remote backup target.
func (b *Backups) CreateTarget(in TargetInput) (*BackupTarget, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	cfg, secret, err := b.store(in, nil, rpc.TargetSecrets{})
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

// sameDestination compares the location used by archived runs. Credentials
// and the SSH trust pin can rotate without changing that location.
func sameDestination(typ string, prev, next rpc.TargetSpec) bool {
	if typ == rpc.TargetS3 {
		return prev.Insecure == next.Insecure && s3Endpoint(prev) == s3Endpoint(next) &&
			prev.Bucket == next.Bucket && prev.Prefix == next.Prefix &&
			prev.Region == next.Region && prev.PathStyle == next.PathStyle
	}
	// A zero port uses SSH's default. The account can select a different
	// login directory or chroot even when the configured path is absolute.
	return strings.EqualFold(prev.Host, next.Host) && sftpPort(prev.Port) == sftpPort(next.Port) &&
		prev.User == next.User && prev.Dir == next.Dir
}

func s3Endpoint(spec rpc.TargetSpec) string {
	defaultPort := ":443"
	if spec.Insecure {
		defaultPort = ":80"
	}
	return strings.ToLower(strings.TrimSuffix(spec.Endpoint, defaultPort))
}

func sftpPort(port int) int {
	if port == 0 {
		return 22
	}
	return port
}

// UpdateTarget validates and updates an existing remote backup target.
func (b *Backups) UpdateTarget(id int64, in TargetInput) (*BackupTarget, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	prev, prevSecrets, err := b.loadForMerge(&id)
	if err != nil {
		return nil, err
	}
	if in.Type != prev.Type && (prev.Jobs > 0 || prev.Copies > 0) {
		return nil, fieldErr("type", "cannot be changed while jobs or remote copies use this target")
	}
	cfg, secret, err := b.store(in, prev, prevSecrets)
	if err != nil {
		return nil, err
	}
	condition := ""
	updateError := newError(KindNotFound, "not_found", "backup target not found")
	if in.Type != prev.Type {
		condition = " AND " + targetUnused
		updateError = fieldErr("type", "cannot be changed while jobs or remote copies use this target")
	} else if !sameDestination(in.Type, prev.Config, in.Config) {
		condition = " AND " + targetHasNoRemoteRuns
		updateError = newError(KindConflict, "in_use", "backup runs use this destination. Create a new target to change where backups are stored")
	}
	res, err := b.db.Exec(`UPDATE backup_targets SET name = ?, type = ?, config = ?, secret = ?, updated_at = ?
		WHERE id = ?`+condition, strings.TrimSpace(in.Name), in.Type, cfg, secret, b.now().Unix(), id)
	if err != nil {
		return nil, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, updateError
	}
	return b.target(id)
}

// DeleteTarget deletes a backup target if no jobs or remote copies reference it.
func (b *Backups) DeleteTarget(id int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, err := b.target(id); err != nil {
		return err
	}
	res, err := b.db.Exec(`DELETE FROM backup_targets WHERE id = ? AND `+targetUnused, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return newError(KindConflict, "in_use", "this target is used by backup jobs or holds remote copies; remove those first")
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
func (b *Backups) TestTarget(ctx context.Context, in TargetTestInput) (TargetTest, error) {
	prev, prevSecrets, err := b.loadForMerge(in.ID)
	if err != nil {
		return TargetTest{}, err
	}
	prevType := ""
	if prev != nil {
		prevType = prev.Type
	}
	spec, _, err := rpc.MergeTarget(in.Type, in.Config, in.Secrets, prevType, prevSecrets)
	if err != nil {
		return TargetTest{}, asFieldErr(err)
	}
	if f, m := spec.CheckInput(false); f != "" {
		return TargetTest{}, fieldErr(f, m)
	}
	cctx, cancel := context.WithTimeout(ctx, helperTimeout)
	defer cancel()
	res, err := b.h.BackupTargetTest(cctx, rpc.TargetTestArgs{Target: spec})
	if err != nil {
		log.Printf("backups: target test: %v", err)
		return TargetTest{Error: errToken(err)}, nil
	}
	return TargetTest{OK: res.Writable, Fingerprint: res.Fingerprint, Pinned: res.Pinned}, nil
}
