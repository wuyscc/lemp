package backups

import (
	"context"
	"errors"
	"log"

	"meow/internal/panel/helper/rpc"
)

const (
	remoteUploadQueued     = "queued" // internal, before dispatch to the helper
	uploadNotStartedError  = "upload_not_started"
	uploadUnconfirmedError = "upload_unconfirmed"
)

// recordLocalArchive commits the local success and remote upload intent together.
func (b *Backups) recordLocalArchive(id int64, info rpc.BackupInfo, finishedAt int64) error {
	return writeOne(b.db, `UPDATE backup_runs
		SET status = 'ok', archive_id = ?, size = ?, sha256 = ?, finished_at = ?,
		    remote_status = CASE WHEN target_id IS NULL THEN '' ELSE ? END
		WHERE id = ? AND status = 'running'`, info.ID, info.Size, info.SHA256, finishedAt, remoteUploadQueued, id)
}

func (b *Backups) recoverUploads() error {
	// Legacy rows with local success, a target and no remote status stopped
	// before the old uploader marked the dispatch.
	_, err := b.db.Exec(`UPDATE backup_runs SET remote_status = 'failed',
		remote_error = CASE WHEN remote_status = 'running' THEN 'interrupted' ELSE ? END
		WHERE remote_status IN ('running', ?)
		   OR (remote_status = '' AND target_id IS NOT NULL AND status = 'ok')`,
		uploadNotStartedError, remoteUploadQueued)
	return err
}

// push uploads the archive of a successful run. The local copy can be
// removed only after the helper verifies the upload and we record its success.
func (b *Backups) push(ctx context.Context, j *BackupJob, r *BackupRun, info rpc.BackupInfo) error {
	spec, err := b.targetSpec(*r.TargetID)
	if err != nil {
		return b.recordUploadFailure(r, errToken(err), err)
	}
	if err := ctx.Err(); err != nil {
		return b.recordUploadFailure(r, uploadNotStartedError, err)
	}
	if err := writeOne(b.db, `UPDATE backup_runs SET remote_status = 'running', remote_error = ''
		WHERE id = ? AND remote_status = ?`, r.ID, remoteUploadQueued); err != nil {
		return err
	}
	cctx, cancel := context.WithTimeout(ctx, backupHelperTimeout)
	res, err := b.h.BackupPush(cctx, rpc.BackupPushArgs{ID: info.ID, Target: spec})
	cancel()
	if err != nil {
		token := errToken(err)
		var helperErr *rpc.Error
		if !errors.As(err, &helperErr) || helperErr.Code == rpc.CodeTimeout {
			// The helper may have written the object before its reply was
			// lost. Keep the local archive and reserve the remote destination.
			token = uploadUnconfirmedError
		}
		return b.recordUploadFailure(r, token, err)
	}
	if res.SHA256 != info.SHA256 || res.Size != info.Size {
		return b.recordUploadFailure(r, rpc.CodeUploadUnverified, errors.New("remote backup verification mismatch"))
	}
	if err := writeOne(b.db, `UPDATE backup_runs SET remote_status = 'ok' WHERE id = ?`, r.ID); err != nil {
		return err
	}
	if !j.KeepLocal {
		if err := b.deleteArchive(ctx, info.ID); err != nil {
			log.Printf("backups: %s: remove local copy: %v", r.Domain, err)
			return nil
		}
		return writeOne(b.db, `UPDATE backup_runs SET local_present = 0 WHERE id = ?`, r.ID)
	}
	return nil
}

func (b *Backups) recordUploadFailure(run *BackupRun, token string, err error) error {
	log.Printf("backups: %s: push failed: %v", run.Domain, err)
	return writeOne(b.db, `UPDATE backup_runs SET remote_status = 'failed', remote_error = ? WHERE id = ?`, token, run.ID)
}
