package backups

import (
	"testing"

	"meow/internal/panel/helper/rpc"
)

func TestBackupTargetProtectsUnconfirmedRemoteCopies(t *testing.T) {
	for _, tc := range []struct {
		name, status, remoteStatus, remoteError string
	}{
		{name: "local backup pending", status: "running"},
		{name: "remote setup pending", status: "ok"},
		{name: "upload in progress", status: "ok", remoteStatus: "running"},
		{name: "upload interrupted", status: "ok", remoteStatus: "failed", remoteError: "interrupted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newBkTestEnv(t)
			target, err := e.bk.CreateTarget(s3Input(nil))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := e.db.Exec(`INSERT INTO backup_runs (domain, source, status, started_at, target_id, remote_status, remote_error)
				VALUES ('example.com', 'manual', ?, 1, ?, ?, ?)`, tc.status, target.ID, tc.remoteStatus, tc.remoteError); err != nil {
				t.Fatal(err)
			}
			target, err = e.bk.target(target.ID)
			if err != nil || target.Copies != 0 || target.Jobs != 0 {
				t.Fatalf("expected zero confirmed copies and no jobs: %+v (%v)", target, err)
			}
			_, err = e.bk.UpdateTarget(target.ID, TargetInput{
				Name: "offsite", Type: rpc.TargetSFTP,
				Config:  rpc.TargetSpec{Host: "nas.example.com", User: "bk", Dir: "/x", HostKey: tgPrint},
				Secrets: rpc.TargetSecrets{Password: "p"},
			})
			requireErrKind(t, err, KindValidation, "validation_failed")
			requireErrKind(t, e.bk.DeleteTarget(target.ID), KindConflict, "in_use")
		})
	}
}
