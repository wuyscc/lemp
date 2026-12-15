package backups

import (
	"maps"

	"meow/internal/panel/helper/rpc"
)

// Run status and panel backup error tokens shared across archive state checks,
// upload recovery, SQL target reservation predicates, and GET /system/rules.
const (
	runStatusOK      = "ok"
	runStatusRunning = "running"
	runStatusFailed  = "failed"

	remoteUploadQueued = "queued" // internal, before dispatch to the helper

	errTokenInterrupted       = "interrupted"
	errTokenNoKey             = "no_key"
	errTokenHelperUnavailable = "helper_unavailable"
	uploadNotStartedError     = "upload_not_started"
	uploadUnconfirmedError    = "upload_unconfirmed"
)

var panelErrorLabels = map[string]string{
	errTokenInterrupted:       "Interrupted by a panel restart",
	errTokenNoKey:             "Encryption key unavailable",
	errTokenHelperUnavailable: "The privileged helper is unavailable",
	uploadNotStartedError:     "The remote upload did not start",
	uploadUnconfirmedError:    "The remote upload could not be confirmed",
}

// CopyErrorLabels returns a fresh copy of the panel-generated backup error
// labels keyed by fixed error token.
func CopyErrorLabels() map[string]string {
	return maps.Clone(panelErrorLabels)
}

// targetHasNoRemoteRuns reserves a target's destination from admission through
// any remote cleanup. Keep this check in the mutation so an upload cannot race
// a target edit.
const targetHasNoRemoteRuns = `NOT EXISTS (SELECT 1 FROM backup_runs r WHERE r.target_id = backup_targets.id AND (
	r.remote_status IN ('` + runStatusOK + `', '` + runStatusRunning + `', '` + remoteUploadQueued + `')
	OR r.remote_error IN ('` + errTokenInterrupted + `', '` + uploadUnconfirmedError + `', '` + rpc.CodeUploadUnverified + `')
	OR (r.remote_status = '' AND r.status IN ('` + runStatusRunning + `', '` + runStatusOK + `'))
))`

const targetUnused = `NOT EXISTS (SELECT 1 FROM backup_jobs j WHERE j.target_id = backup_targets.id) AND ` + targetHasNoRemoteRuns

type remoteCopy uint8

const (
	remoteAbsent remoteCopy = iota
	remoteUnconfirmed
	remoteVerified
)

// archiveState describes the copies recorded for a run. The helper owns the
// files and checks their existence when it acts on them.
type archiveState struct {
	successful  bool
	local       bool
	remote      remoteCopy
	busy        bool
	interrupted bool
	cleaning    bool
}

func (r *BackupRun) archive() archiveState {
	hasID := r.ArchiveID != ""
	uploading := r.RemoteStatus == runStatusRunning
	uploadUnconfirmed := isUnconfirmedUploadError(r.RemoteError)
	state := archiveState{
		successful:  hasID && r.Status == runStatusOK,
		local:       hasID && r.LocalPresent,
		busy:        r.Status == runStatusRunning || uploading || r.RestoreStatus == runStatusRunning,
		interrupted: uploadUnconfirmed || r.RestoreError == errTokenInterrupted,
		cleaning:    r.CleanupPending,
	}
	if hasID && r.TargetID != nil {
		switch {
		case r.RemoteStatus == runStatusOK:
			state.remote = remoteVerified
		case (uploading && !r.uploadQueued) || uploadUnconfirmed:
			state.remote = remoteUnconfirmed
		}
	}
	return state
}

func isUnconfirmedUploadError(token string) bool {
	return token == errTokenInterrupted || token == uploadUnconfirmedError || token == rpc.CodeUploadUnverified
}

func (a archiveState) recoverable() bool {
	return a.successful && !a.cleaning && (a.local || a.remote == remoteVerified)
}

func (a archiveState) canRestore() bool {
	return a.recoverable() && !a.busy
}
