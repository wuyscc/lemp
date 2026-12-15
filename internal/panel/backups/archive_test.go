package backups

import "testing"

func TestRunHistoryMatchesRestoreAdmission(t *testing.T) {
	e := newBkTestEnv(t)
	target, err := e.bk.CreateTarget(s3Input(nil))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, remote, remoteError, restore string
		local, targeted                    bool
		wantError                          string
	}{
		{name: "local copy", local: true},
		{name: "verified remote only", targeted: true, remote: "ok"},
		{name: "remote target missing", remote: "ok", wantError: "no_archive"},
		{name: "both copies missing", wantError: "no_archive"},
		{name: "upload running", local: true, targeted: true, remote: "running", wantError: "busy"},
		{name: "restore running", local: true, restore: "running", wantError: "busy"},
		{name: "interrupted upload with local copy", local: true, targeted: true, remote: "failed", remoteError: "interrupted"},
		{name: "interrupted upload without local copy", targeted: true, remote: "failed", remoteError: "interrupted", wantError: "no_archive"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var targetID *int64
			if tc.targeted {
				targetID = &target.ID
			}
			res, err := e.db.Exec(`INSERT INTO backup_runs (domain, source, status, started_at, archive_id, local_present, target_id, remote_status, remote_error, restore_status)
				VALUES ('example.com', 'manual', 'ok', 1, 'example.com_20260310T120000Z_00000001', ?, ?, ?, ?, ?)`,
				tc.local, targetID, tc.remote, tc.remoteError, tc.restore)
			if err != nil {
				t.Fatal(err)
			}
			id, err := res.LastInsertId()
			if err != nil {
				t.Fatal(err)
			}
			runs, _, err := e.bk.ListRuns(ListQuery{PerPage: 1})
			if err != nil || len(runs) != 1 || runs[0].ID != id || runs[0].CanRestore != (tc.wantError == "") {
				t.Fatalf("unexpected run history for %d: %+v (%v)", id, runs, err)
			}

			restored, err := e.bk.RestoreRun(id, RestoreInput{Files: true})
			e.bk.Wait()
			switch tc.wantError {
			case "":
				if err != nil || restored.RestoreStatus != "running" || restored.CanRestore {
					t.Fatalf("unexpected restore admission: %+v (%v)", restored, err)
				}
			case "busy":
				requireErrKind(t, err, KindConflict, tc.wantError)
			default:
				requireErrKind(t, err, KindValidation, tc.wantError)
			}
		})
	}
}
