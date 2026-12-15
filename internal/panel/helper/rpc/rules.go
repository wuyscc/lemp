package rpc

import (
	"maps"
	"slices"

	"meow/internal/core/stack/site"
)

// Bounds represents an inclusive integer range.
type Bounds struct {
	Min int `json:"min"`
	Max int `json:"max"`
}

// Contains reports whether n is within [Min, Max] inclusive.
func (b Bounds) Contains(n int) bool { return n >= b.Min && n <= b.Max }

// SiteRules exports the site validation rules shared with the panel and UI.
type SiteRules struct {
	MaxDomainLen    int    `json:"max_domain_len"`
	DomainPattern   string `json:"domain_pattern"`
	RootPattern     string `json:"root_pattern"`
	URLPathPattern  string `json:"url_path_pattern"`
	URLPattern      string `json:"url_pattern"`
	AuthUserPattern string `json:"auth_user_pattern"`
	MaxRedirects    int    `json:"max_redirects"`
}

// PHPRules exports the PHP pool and ini bounds shared with the panel and UI.
type PHPRules struct {
	PMs       []string            `json:"pms"`
	Children  Bounds              `json:"children"`
	IniLimits map[string]IniLimit `json:"ini_limits"`
}

// TargetPatterns exports the regex sources for remote backup target fields.
type TargetPatterns struct {
	Endpoint string `json:"endpoint"`
	Host     string `json:"host"`
	Bucket   string `json:"bucket"`
	Region   string `json:"region"`
	Prefix   string `json:"prefix"`
	User     string `json:"user"`
	Finger   string `json:"finger"`
	DirSeg   string `json:"dir_seg"`
}

// BackupRules exports backup passphrase bounds, target patterns, and helper error labels.
type BackupRules struct {
	Passphrase    Bounds            `json:"passphrase"`
	MaxCredLen    int               `json:"max_cred_len"`
	MaxPrivateKey int               `json:"max_private_key"`
	PEMKeyStart   string            `json:"pem_key_start"`
	Target        TargetPatterns    `json:"target"`
	ErrorLabels   map[string]string `json:"error_labels"`
}

// CronRules exports cron schedule and script validation rules.
type CronRules struct {
	MaxEntries    int       `json:"max_entries"`
	Specials      []string  `json:"specials"`
	Ranges        [5][2]int `json:"ranges"`
	FieldPattern  string    `json:"field_pattern"`
	ScriptPattern string    `json:"script_pattern"`
}

// Rules is the helper validation rule set exported to the panel and web UI.
type Rules struct {
	Site   SiteRules   `json:"site"`
	PHP    PHPRules    `json:"php"`
	Backup BackupRules `json:"backup"`
	Cron   CronRules   `json:"cron"`
}

// BackupErrorLabels maps helper backup/target error tokens to user-facing messages.
var BackupErrorLabels = map[string]string{
	CodeNoSpace:          "Not enough free disk space",
	CodeDBFailed:         "The database dump or restore failed",
	CodeBusy:             "Another backup operation was running",
	CodeTimeout:          "Timed out",
	CodeIO:               "Disk error",
	CodeNotFound:         "Site or archive not found",
	CodeBadPassphrase:    "Wrong or missing passphrase",
	CodeBadArchive:       "The archive is damaged or unsafe",
	CodeInvalidArgs:      "The helper rejected the request",
	CodeAuthFailed:       "The remote rejected the credentials",
	CodeUnreachable:      "The remote could not be reached",
	CodeHostKeyBad:       "The server's host key does not match the pinned fingerprint",
	CodeHostKeyMissing:   "No host key is pinned for this target",
	CodeNoPermission:     "The credentials may not write to the remote location",
	CodeTLS:              "TLS certificate problem (use a trusted certificate)",
	CodeNoBucket:         "The bucket does not exist",
	CodeRemoteFailed:     "The remote storage reported an error",
	CodeChecksum:         "The remote copy did not match the archive",
	CodeUploadUnverified: "The remote upload completed, but verification failed",
}

// GetRules returns a copy of the helper's validation rules and error labels.
func GetRules() Rules {
	return Rules{
		Site: SiteRules{
			MaxDomainLen:    MaxDomainLen,
			DomainPattern:   site.DomainPattern,
			RootPattern:     rootPattern,
			URLPathPattern:  urlPathPattern,
			URLPattern:      urlPattern,
			AuthUserPattern: authUserPattern,
			MaxRedirects:    MaxRedirects,
		},
		PHP: PHPRules{
			PMs:       slices.Clone(PMs),
			Children:  Bounds{Min: MinChildren, Max: MaxChildren},
			IniLimits: maps.Clone(IniLimits),
		},
		Backup: BackupRules{
			Passphrase:    Bounds{Min: MinPassphrase, Max: MaxPassphrase},
			MaxCredLen:    maxCredLen,
			MaxPrivateKey: maxPrivateKey,
			PEMKeyStart:   pemKeyStart,
			Target: TargetPatterns{
				Endpoint: endpointPattern,
				Host:     hostPattern,
				Bucket:   bucketPattern,
				Region:   regionPattern,
				Prefix:   prefixPattern,
				User:     sftpUserPattern,
				Finger:   fingerPattern,
				DirSeg:   dirSegPattern,
			},
			ErrorLabels: maps.Clone(BackupErrorLabels),
		},
		Cron: CronRules{
			MaxEntries:    MaxCronEntries,
			Specials:      slices.Clone(CronSpecials),
			Ranges:        cronRanges,
			FieldPattern:  cronFieldPattern,
			ScriptPattern: cronScriptPattern,
		},
	}
}
