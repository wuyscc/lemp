package rpc

import (
	"errors"
	"regexp"
	"strings"
)

// Target error codes (Error.Code and Error.Message are the same token).
const (
	CodeAuthFailed       = "auth_failed"
	CodeUnreachable      = "unreachable"
	CodeHostKeyBad       = "host_key_mismatch"
	CodeHostKeyMissing   = "host_key_required" // sftp target without a pinned host key
	CodeNoPermission     = "no_permission"
	CodeTLS              = "tls"
	CodeNoBucket         = "no_bucket"
	CodeRemoteFailed     = "remote_failed"
	CodeChecksum         = "checksum"          // the transferred bytes do not match the expected size or hash
	CodeUploadUnverified = "upload_unverified" // the remote write succeeded but verification failed
)

// ErrorToken returns the fixed error code for a helper *Error, or fallback
// when err is not a *rpc.Error.
func ErrorToken(err error, fallback string) string {
	var he *Error
	if errors.As(err, &he) {
		return he.Code
	}
	return fallback
}

const (
	TargetS3   = "s3"
	TargetSFTP = "sftp"
)

// TargetSpec is one remote target including its credentials. Only the fields
// of its Type are used; the rest must be empty.
type TargetSpec struct {
	Type string `json:"type"`

	// s3: Endpoint is host[:port] (never a URL). TLS is always used unless
	// Insecure is set (MinIO on a dev box).
	Endpoint  string `json:"endpoint,omitempty"`
	Region    string `json:"region,omitempty"`
	Bucket    string `json:"bucket,omitempty"`
	Prefix    string `json:"prefix,omitempty"`
	AccessKey string `json:"access_key,omitempty"`
	SecretKey string `json:"secret_key,omitempty"`
	PathStyle bool   `json:"path_style,omitempty"`
	Insecure  bool   `json:"insecure,omitempty"`

	// sftp: exactly one of Password and PrivateKey. HostKey is the pinned
	// "SHA256:<base64>" fingerprint of the server's host key.
	Host       string `json:"host,omitempty"`
	Port       int    `json:"port,omitempty"`
	User       string `json:"user,omitempty"`
	Password   string `json:"password,omitempty"`
	PrivateKey string `json:"private_key,omitempty"`
	Dir        string `json:"dir,omitempty"`
	HostKey    string `json:"host_key,omitempty"`
}

// TargetSecrets holds the write-only credential fields of a TargetSpec.
type TargetSecrets struct {
	SecretKey  string `json:"secret_key,omitempty"`
	Password   string `json:"password,omitempty"`
	PrivateKey string `json:"private_key,omitempty"`
}

// TargetFieldError reports an invalid request field path and message.
type TargetFieldError struct {
	Field   string
	Message string
}

func (e *TargetFieldError) Error() string { return e.Field + ": " + e.Message }

// WithoutSecrets returns a copy of t with all credential fields cleared.
func (t TargetSpec) WithoutSecrets() TargetSpec {
	t.SecretKey, t.Password, t.PrivateKey = "", "", ""
	return t
}

// WithSecrets returns a copy of t with its credential fields populated from s.
func (t TargetSpec) WithSecrets(s TargetSecrets) TargetSpec {
	t.SecretKey, t.Password, t.PrivateKey = s.SecretKey, s.Password, s.PrivateKey
	return t
}

// SameDestination reports whether t and other point to the same remote archive
// location. Credentials and the SSH trust pin can rotate without changing that
// location.
func (t TargetSpec) SameDestination(other TargetSpec) bool {
	if t.Type != other.Type {
		return false
	}
	switch t.Type {
	case TargetS3:
		return t.Insecure == other.Insecure && t.s3Endpoint() == other.s3Endpoint() &&
			t.Bucket == other.Bucket && t.Prefix == other.Prefix &&
			t.Region == other.Region && t.PathStyle == other.PathStyle
	case TargetSFTP:
		// A zero port uses SSH's default. The account can select a different
		// login directory or chroot even when the configured path is absolute.
		return strings.EqualFold(t.Host, other.Host) && sftpPort(t.Port) == sftpPort(other.Port) &&
			t.User == other.User && t.Dir == other.Dir
	default:
		return false
	}
}

func (t TargetSpec) s3Endpoint() string {
	defaultPort := ":443"
	if t.Insecure {
		defaultPort = ":80"
	}
	return strings.ToLower(strings.TrimSuffix(t.Endpoint, defaultPort))
}

func sftpPort(port int) int {
	if port == 0 {
		return 22
	}
	return port
}

// MergeTarget combines non-secret config, incoming secrets, and (when of the
// same type) previously stored secrets into a full TargetSpec and normalized
// TargetSecrets. Any credential fields smuggled in cfg are ignored.
func MergeTarget(typ string, cfg TargetSpec, in TargetSecrets, prevType string, prev TargetSecrets) (TargetSpec, TargetSecrets, error) {
	cfg = cfg.WithoutSecrets()
	cfg.Type = typ
	if in.Password != "" && in.PrivateKey != "" {
		return cfg, in, &TargetFieldError{Field: "secrets.password", Message: "set either a password or a private key, not both"}
	}
	out := in
	if prevType != "" && prevType == typ {
		if out.SecretKey == "" {
			out.SecretKey = prev.SecretKey
		}
		if in.PrivateKey == "" && in.Password == "" {
			out.Password, out.PrivateKey = prev.Password, prev.PrivateKey
		}
	}
	if typ == TargetS3 {
		out.Password, out.PrivateKey = "", ""
	} else {
		out.SecretKey = ""
	}
	return cfg.WithSecrets(out), out, nil
}

const (
	hostPattern     = `^(?:[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?)(?:\.[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?){0,10}$`
	endpointPattern = `^(?:[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?)(?:\.[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?){0,10}(?::[0-9]{1,5})?$`
	bucketPattern   = `^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`
	regionPattern   = `^[a-z0-9-]{1,32}$`
	prefixPattern   = `^[A-Za-z0-9._-]{1,64}(?:/[A-Za-z0-9._-]{1,64}){0,7}$`
	sftpUserPattern = `^[A-Za-z0-9._-]{1,64}$`
	fingerPattern   = `^SHA256:[A-Za-z0-9+/]{43}$`
	dirSegPattern   = `^[A-Za-z0-9._-]+$`
	pemKeyStart     = "-----BEGIN "
)

var (
	hostRe     = regexp.MustCompile(hostPattern)
	bucketRe   = regexp.MustCompile(bucketPattern)
	regionRe   = regexp.MustCompile(regionPattern)
	prefixRe   = regexp.MustCompile(prefixPattern)
	sftpUserRe = regexp.MustCompile(sftpUserPattern)
	fingerRe   = regexp.MustCompile(fingerPattern)
	dirSegRe   = regexp.MustCompile(dirSegPattern)
)

const maxCredLen = 256
const maxPrivateKey = 16 << 10

func validCred(s string, max int) bool {
	if s == "" || len(s) > max {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func validEndpoint(e string) bool {
	host, port, hasPort := strings.Cut(e, ":")
	if !hostRe.MatchString(host) || len(host) > 253 {
		return false
	}
	if hasPort {
		n := 0
		if len(port) == 0 || len(port) > 5 {
			return false
		}
		for _, c := range port {
			if c < '0' || c > '9' {
				return false
			}
			n = n*10 + int(c-'0')
		}
		return n >= 1 && n <= 65535
	}
	return true
}

// validRemoteDir: a plain path (absolute or relative to the login directory)
// of up to 8 segments without "." or ".." segments.
func validRemoteDir(d string) bool {
	if len(d) == 0 || len(d) > 255 {
		return false
	}
	for _, seg := range strings.Split(strings.TrimPrefix(d, "/"), "/") {
		if seg == "" || seg == "." || seg == ".." || !dirSegRe.MatchString(seg) {
			return false
		}
	}
	return strings.Count(d, "/") <= 8
}

// Check validates the spec and returns the offending JSON field with a fixed
// message, or "", "" when it is acceptable. requirePin demands a pinned
// sftp host key (everything but the trust-on-first-use probe).
func (t TargetSpec) Check(requirePin bool) (field, msg string) {
	switch t.Type {
	case TargetS3:
		switch {
		case t.Host != "" || t.Port != 0 || t.User != "" || t.Password != "" || t.PrivateKey != "" || t.Dir != "" || t.HostKey != "":
			return "type", "has fields that do not belong to an s3 target"
		case !validEndpoint(t.Endpoint):
			return "endpoint", "must be host or host:port, without scheme, path or credentials"
		case t.Region != "" && !regionRe.MatchString(t.Region):
			return "region", "is not a valid region name"
		case !bucketRe.MatchString(t.Bucket) || strings.Contains(t.Bucket, ".."):
			return "bucket", "is not a valid bucket name"
		case t.Prefix != "" && (!prefixRe.MatchString(t.Prefix) || hasDotSeg(t.Prefix)):
			return "prefix", "must be plain path segments (letters, digits, . _ -) without dot segments"
		case !validCred(t.AccessKey, maxCredLen):
			return "access_key", "is required"
		case !validCred(t.SecretKey, maxCredLen):
			return "secret_key", "is required"
		}
	case TargetSFTP:
		switch {
		case t.Endpoint != "" || t.Region != "" || t.Bucket != "" || t.Prefix != "" || t.AccessKey != "" || t.SecretKey != "" || t.PathStyle || t.Insecure:
			return "type", "has fields that do not belong to an sftp target"
		case !hostRe.MatchString(t.Host) || len(t.Host) > 253:
			return "host", "must be a host name or IPv4 address"
		case t.Port < 0 || t.Port > 65535:
			return "port", "must be 1-65535"
		case !sftpUserRe.MatchString(t.User):
			return "user", "is not a valid user name"
		case !validRemoteDir(t.Dir):
			return "dir", "must be a plain path without dot segments"
		case (t.Password == "") == (t.PrivateKey == ""):
			return "password", "set exactly one of password and private key"
		case t.Password != "" && !validCred(t.Password, maxCredLen):
			return "password", "is not valid"
		case t.PrivateKey != "" && (len(t.PrivateKey) > maxPrivateKey || !strings.HasPrefix(strings.TrimSpace(t.PrivateKey), pemKeyStart)):
			return "private_key", "must be a PEM private key"
		case t.HostKey != "" && !fingerRe.MatchString(t.HostKey):
			return "host_key", "must be a SHA256:<base64> fingerprint"
		case requirePin && t.HostKey == "":
			return "host_key", "must be pinned: test the connection and trust the fingerprint"
		}
	default:
		return "type", "must be s3 or sftp"
	}
	return "", ""
}

// CheckInput validates t and maps the offending field to its request path
// ("type", "config.<field>", or "secrets.<field>").
func (t TargetSpec) CheckInput(requirePin bool) (field, msg string) {
	f, m := t.Check(requirePin)
	if f == "" {
		return "", ""
	}
	switch f {
	case "secret_key", "password", "private_key":
		return "secrets." + f, m
	case "type":
		return f, m
	default:
		return "config." + f, m
	}
}

func hasDotSeg(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		if seg == "." || seg == ".." {
			return true
		}
	}
	return false
}
