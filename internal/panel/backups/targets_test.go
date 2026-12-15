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
		{name: "remote upload queued", status: "ok", remoteStatus: remoteUploadQueued},
		{name: "upload in progress", status: "ok", remoteStatus: "running"},
		{name: "upload interrupted", status: "ok", remoteStatus: "failed", remoteError: errTokenInterrupted},
		{name: "upload reply lost", status: "ok", remoteStatus: "failed", remoteError: uploadUnconfirmedError},
		{name: "upload verification failed", status: "ok", remoteStatus: "failed", remoteError: rpc.CodeUploadUnverified},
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
			_, err = e.bk.UpdateTarget(target.ID, s3Input(func(in *TargetInput) {
				in.Config.Prefix = "other"
			}))
			requireErrKind(t, err, KindConflict, "in_use")
			requireErrKind(t, e.bk.DeleteTarget(target.ID), KindConflict, "in_use")
		})
	}
}

func TestTargetEditsPreserveRemoteOnlyRestoreAndCleanup(t *testing.T) {
	ctx := t.Context()
	e := newBkTestEnv(t)
	target, err := e.bk.CreateTarget(s3Input(nil))
	if err != nil {
		t.Fatal(err)
	}
	job := e.createJob(t, func(in *JobInput) {
		in.TargetID, in.KeepLocal = &target.ID, new(false)
		in.Encrypted, in.Passphrase = true, tgPass
	})
	saved := s3Input(func(in *TargetInput) { in.Config.Bucket = "original" })
	if _, err := e.bk.UpdateTarget(target.ID, saved); err != nil {
		t.Fatalf("retargeting a job before it has started a run: %v", err)
	}
	run := e.runJob(t, job.ID)
	if run.RemoteStatus != "ok" || run.LocalPresent {
		t.Fatalf("expected a verified remote-only run: %+v", run)
	}
	if err := e.bk.DeleteJob(job.ID); err != nil {
		t.Fatal(err)
	}
	moved := saved
	moved.Config.Bucket = "different"
	_, err = e.bk.UpdateTarget(target.ID, moved)
	requireErrKind(t, err, KindConflict, "in_use")

	saved.Name = "renamed offsite"
	saved.Config.Endpoint = "S3.example.com:443"
	saved.Config.AccessKey, saved.Secrets.SecretKey = "rotated-key", "rotated-secret"
	if _, err := e.bk.UpdateTarget(target.ID, saved); err != nil {
		t.Fatalf("rotating credentials while remote copies exist: %v", err)
	}
	if _, err := e.bk.RestoreRun(run.ID, RestoreInput{Files: true, Passphrase: tgPass}); err != nil {
		t.Fatal(err)
	}
	e.bk.Wait()
	if len(e.h.pulled) != 1 || e.h.pulled[0].Target.Bucket != "original" ||
		e.h.pulled[0].Target.SecretKey != "rotated-secret" || e.h.pulled[0].Target.AccessKey != "rotated-key" {
		t.Fatalf("restore used the wrong location or credentials: %+v", e.h.pulled)
	}
	e.h.fail[rpc.ActionBackupRemoteDelete] = &rpc.Error{Code: rpc.CodeUnreachable}
	requireErrKind(t, e.bk.DeleteRun(ctx, run.ID), KindBadGateway, "helper_failed")
	target, err = e.bk.target(target.ID)
	if err != nil || target.Copies != 0 {
		t.Fatalf("pending cleanup should not advertise a verified copy: %+v (%v)", target, err)
	}
	_, err = e.bk.UpdateTarget(target.ID, moved)
	requireErrKind(t, err, KindConflict, "in_use")
	delete(e.h.fail, rpc.ActionBackupRemoteDelete)
	if err := e.bk.DeleteRun(ctx, run.ID); err != nil {
		t.Fatal(err)
	}
	if len(e.h.rdel) != 1 || e.h.rdel[0].Target.Bucket != "original" {
		t.Fatalf("cleanup used the wrong location: %+v", e.h.rdel)
	}
	if _, err := e.bk.UpdateTarget(target.ID, moved); err != nil {
		t.Fatalf("retargeting after cleanup: %v", err)
	}
}

func TestSFTPTargetProtectsAccountAndPathWhileAllowingCredentialRotation(t *testing.T) {
	e := newBkTestEnv(t)
	input := sftpInput(nil)
	target, err := e.bk.CreateTarget(input)
	if err != nil {
		t.Fatal(err)
	}
	job := e.createJob(t, func(in *JobInput) {
		in.TargetID, in.Encrypted, in.Passphrase = &target.ID, true, tgPass
	})
	e.runJob(t, job.ID)
	for name, change := range map[string]func(*rpc.TargetSpec){
		"host":    func(spec *rpc.TargetSpec) { spec.Host = "other.example.com" },
		"port":    func(spec *rpc.TargetSpec) { spec.Port = 2222 },
		"account": func(spec *rpc.TargetSpec) { spec.User = "backup" },
		"path":    func(spec *rpc.TargetSpec) { spec.Dir = "/srv/other" },
	} {
		t.Run(name, func(t *testing.T) {
			changed := input
			change(&changed.Config)
			_, err := e.bk.UpdateTarget(target.ID, changed)
			requireErrKind(t, err, KindConflict, "in_use")
		})
	}
	input.Config.Port = 22
	input.Secrets.Password = "new-password"
	if _, err := e.bk.UpdateTarget(target.ID, input); err != nil {
		t.Fatalf("rotating the password and using the default port: %v", err)
	}
}

func TestCopyErrorLabelsReturnsFreshCopy(t *testing.T) {
	labels := CopyErrorLabels()
	for _, token := range []string{
		errTokenInterrupted,
		errTokenNoKey,
		errTokenHelperUnavailable,
		uploadNotStartedError,
		uploadUnconfirmedError,
	} {
		if labels[token] == "" {
			t.Fatalf("missing label for %q", token)
		}
	}
	labels[errTokenInterrupted] = "mutated"
	if CopyErrorLabels()[errTokenInterrupted] == "mutated" {
		t.Fatal("CopyErrorLabels returned a shared map")
	}
}
