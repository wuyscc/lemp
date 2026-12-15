package backups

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
	uploading := r.RemoteStatus == "running"
	uploadInterrupted := r.RemoteError == "interrupted"
	state := archiveState{
		successful:  hasID && r.Status == "ok",
		local:       hasID && r.LocalPresent,
		busy:        r.Status == "running" || uploading || r.RestoreStatus == "running",
		interrupted: uploadInterrupted || r.RestoreError == "interrupted",
		cleaning:    r.CleanupPending,
	}
	if hasID && r.TargetID != nil {
		switch {
		case r.RemoteStatus == "ok":
			state.remote = remoteVerified
		case uploading || uploadInterrupted:
			state.remote = remoteUnconfirmed
		}
	}
	return state
}

func (a archiveState) recoverable() bool {
	return a.successful && !a.cleaning && (a.local || a.remote == remoteVerified)
}

func (a archiveState) canRestore() bool {
	return a.recoverable() && !a.busy
}
