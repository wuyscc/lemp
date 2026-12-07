package helper

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/url"
	"regexp"
	"strings"

	"meow/internal/panel/helper/rpc"
)

func tokenErr(code string) *rpc.Error { return errf(code, code) }

// RemoteObject is one archive found on a target.
type RemoteObject struct {
	Name string
	Size int64
}

// Target is a remote store of archive files. Implementations return *rpc.Error
// (fixed tokens) only.
type Target interface {
	// Put stores size bytes from r as name, replacing any existing object,
	// and verifies the stored size.
	Put(ctx context.Context, name string, r io.Reader, size int64) error
	List(ctx context.Context) ([]RemoteObject, error)
	// Get streams the object; a missing one is CodeNotFound.
	Get(ctx context.Context, name string) (io.ReadCloser, error)
	// Delete removes the object; a missing one is CodeNotFound.
	Delete(ctx context.Context, name string) error
	Close() error
}

var remoteName = regexp.MustCompile(`^\.?[A-Za-z0-9][A-Za-z0-9._-]{0,200}$`)

func validateTargetDial(t rpc.TargetSpec) error {
	if f, _ := t.Check(true); f != "" {
		if f == "host_key" && t.Type == rpc.TargetSFTP && t.HostKey == "" {
			return tokenErr(rpc.CodeHostKeyMissing)
		}
		return errf(rpc.CodeInvalidArgs, "invalid target: "+f)
	}
	return nil
}

func targetPort(t rpc.TargetSpec) int {
	if t.Port == 0 {
		return 22
	}
	return t.Port
}

// ArchiveName is the remote/local file name of backup id.
func archiveNames(id string) []string {
	return []string{id + archiveExt, id + archiveExt + encryptedExt}
}

// idOfArchive returns the backup id of a file name archiveNames produced.
func idOfArchive(name string) (string, bool) {
	id, found := strings.CutSuffix(strings.TrimSuffix(name, encryptedExt), archiveExt)
	return id, found && rpc.ValidBackupID(id)
}

// openTarget connects to spec using the real network.
func openTarget(ctx context.Context, spec rpc.TargetSpec) (Target, error) {
	if err := validateTargetDial(spec); err != nil {
		return nil, err
	}
	if spec.Type == rpc.TargetS3 {
		return newS3Target(spec)
	}
	return newSFTPTarget(ctx, spec)
}

// mapNetErr maps transport-level failures common to both target types.
func mapNetErr(ctx context.Context, err error) *rpc.Error {
	var he *rpc.Error
	switch {
	case errors.As(err, &he):
		return he
	case ctx.Err() != nil:
		return errf(rpc.CodeTimeout, rpc.CodeTimeout)
	}
	var ua x509.UnknownAuthorityError
	var ci x509.CertificateInvalidError
	var hn x509.HostnameError
	var rh tls.RecordHeaderError
	var ce *tls.CertificateVerificationError
	switch {
	case errors.As(err, &ua), errors.As(err, &ci), errors.As(err, &hn), errors.As(err, &rh), errors.As(err, &ce),
		strings.Contains(err.Error(), "server gave HTTP response to HTTPS client"):
		return tokenErr(rpc.CodeTLS)
	}
	var ne net.Error
	var ue *url.Error
	if errors.As(err, &ne) || errors.As(err, &ue) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		return tokenErr(rpc.CodeUnreachable)
	}
	return tokenErr(rpc.CodeRemoteFailed)
}
