package helper

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
	"meow/internal/panel/helper/rpc"
)

const sftpDialTimeout = 20 * time.Second

type sftpTarget struct {
	ssh *ssh.Client
	c   *sftp.Client
	dir string
}

// dialSSH performs the SSH handshake. With a pinned host key the connection
// is refused unless the server presents exactly that key. With pin == "" no
// credentials are ever offered: the handshake is aborted at the host-key
// check and the presented fingerprint is returned (trust on first use).
func dialSSH(ctx context.Context, spec rpc.TargetSpec, pin string) (client *ssh.Client, seen string, err error) {
	var methods []ssh.AuthMethod
	if pin != "" {
		switch {
		case spec.PrivateKey != "":
			signer, perr := ssh.ParsePrivateKey([]byte(spec.PrivateKey))
			if perr != nil {
				return nil, "", tokenErr(rpc.CodeAuthFailed)
			}
			methods = append(methods, ssh.PublicKeys(signer))
		default:
			methods = append(methods, ssh.Password(spec.Password))
		}
	}
	mismatch := false
	cfg := &ssh.ClientConfig{
		User: spec.User,
		Auth: methods,
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			seen = ssh.FingerprintSHA256(key)
			if pin != "" && seen != pin {
				mismatch = true
				return errors.New("host key mismatch")
			}
			if pin == "" {
				return errors.New("unpinned")
			}
			return nil
		},
		Timeout: sftpDialTimeout,
	}
	d := net.Dialer{Timeout: sftpDialTimeout}
	conn, derr := d.DialContext(ctx, "tcp", net.JoinHostPort(spec.Host, strconv.Itoa(targetPort(spec))))
	if derr != nil {
		return nil, "", mapNetErr(ctx, derr)
	}
	if dl, ok := ctx.Deadline(); ok {
		conn.SetDeadline(dl)
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	cc, chans, reqs, herr := ssh.NewClientConn(conn, net.JoinHostPort(spec.Host, strconv.Itoa(targetPort(spec))), cfg)
	if herr != nil {
		stop()
		conn.Close()
		switch {
		case mismatch:
			return nil, seen, tokenErr(rpc.CodeHostKeyBad)
		case pin == "" && seen != "":
			return nil, seen, nil // probe: fingerprint only
		case ctx.Err() != nil:
			return nil, seen, tokenErr(rpc.CodeTimeout)
		case strings.Contains(herr.Error(), "unable to authenticate"):
			return nil, seen, tokenErr(rpc.CodeAuthFailed)
		}
		return nil, seen, tokenErr(rpc.CodeUnreachable)
	}
	// The connection lives on past this call; ctx ends it (AfterFunc stays armed).
	return ssh.NewClient(cc, chans, reqs), seen, nil
}

// probeHostKey returns the fingerprint of the host key the server presents,
// without authenticating.
func probeHostKey(ctx context.Context, spec rpc.TargetSpec) (string, error) {
	c, seen, err := dialSSH(ctx, spec, "")
	if c != nil {
		c.Close()
	}
	if err != nil {
		return "", err
	}
	if seen == "" {
		return "", tokenErr(rpc.CodeUnreachable)
	}
	return seen, nil
}

func newSFTPTarget(ctx context.Context, spec rpc.TargetSpec) (Target, error) {
	cl, _, err := dialSSH(ctx, spec, spec.HostKey)
	if err != nil {
		return nil, err
	}
	sc, err := sftp.NewClient(cl)
	if err != nil {
		cl.Close()
		return nil, mapSFTPErr(ctx, err)
	}
	return &sftpTarget{ssh: cl, c: sc, dir: strings.TrimRight(spec.Dir, "/")}, nil
}

func (t *sftpTarget) Close() error {
	t.c.Close()
	return t.ssh.Close()
}

func (t *sftpTarget) file(name string) (string, error) {
	if !remoteName.MatchString(name) {
		return "", errf(rpc.CodeInvalidArgs, "invalid remote name")
	}
	if t.dir == "" { // dir "/" was configured
		return "/" + name, nil
	}
	return t.dir + "/" + name, nil
}

func mapSFTPErr(ctx context.Context, err error) *rpc.Error {
	var se *sftp.StatusError
	switch {
	case errors.Is(err, os.ErrNotExist):
		return tokenErr(rpc.CodeNotFound)
	case errors.Is(err, os.ErrPermission):
		return tokenErr(rpc.CodeNoPermission)
	case errors.As(err, &se):
		switch se.Code {
		case 2:
			return tokenErr(rpc.CodeNotFound)
		case 3:
			return tokenErr(rpc.CodeNoPermission)
		}
		return tokenErr(rpc.CodeRemoteFailed)
	}
	return mapNetErr(ctx, err)
}

func (t *sftpTarget) Put(ctx context.Context, name string, r io.Reader, size int64) error {
	dst, err := t.file(name)
	if err != nil {
		return err
	}
	if t.dir != "" {
		if err := t.c.MkdirAll(t.dir); err != nil {
			return mapSFTPErr(ctx, err)
		}
	}
	rnd := make([]byte, 4)
	rand.Read(rnd)
	tmp := dst + ".part-" + hex.EncodeToString(rnd)
	f, err := t.c.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	if err != nil {
		return mapSFTPErr(ctx, err)
	}
	n, err := io.Copy(f, ctxReader{ctx, r})
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n != size {
		err = tokenErr(rpc.CodeChecksum)
	}
	if err == nil {
		if st, serr := t.c.Stat(tmp); serr != nil {
			err = serr
		} else if st.Size() != size {
			err = tokenErr(rpc.CodeChecksum)
		}
	}
	if err == nil {
		if err = t.c.PosixRename(tmp, dst); err != nil {
			t.c.Remove(dst)
			err = t.c.Rename(tmp, dst)
		}
	}
	if err != nil {
		t.c.Remove(tmp)
		return mapSFTPErr(ctx, err)
	}
	return nil
}

func (t *sftpTarget) List(ctx context.Context) ([]RemoteObject, error) {
	dir := t.dir
	if dir == "" {
		dir = "/"
	}
	fis, err := t.c.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil // nothing uploaded yet
		}
		return nil, mapSFTPErr(ctx, err)
	}
	var out []RemoteObject
	for _, fi := range fis {
		if fi.Mode().IsRegular() && remoteName.MatchString(path.Base(fi.Name())) {
			out = append(out, RemoteObject{Name: fi.Name(), Size: fi.Size()})
		}
	}
	return out, nil
}

func (t *sftpTarget) Get(ctx context.Context, name string) (io.ReadCloser, error) {
	p, err := t.file(name)
	if err != nil {
		return nil, err
	}
	f, err := t.c.Open(p)
	if err != nil {
		return nil, mapSFTPErr(ctx, err)
	}
	return f, nil
}

func (t *sftpTarget) Delete(ctx context.Context, name string) error {
	p, err := t.file(name)
	if err != nil {
		return err
	}
	if err := t.c.Remove(p); err != nil {
		return mapSFTPErr(ctx, err)
	}
	return nil
}
