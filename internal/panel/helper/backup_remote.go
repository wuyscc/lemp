package helper

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"meow/internal/panel/helper/rpc"
	"os"
	"slices"
	"strings"
	"time"
)

// dial opens the target; nothing but *rpc.Error leaves it.
func (s *Server) dial(ctx context.Context, spec rpc.TargetSpec) (Target, error) {
	if err := validateTargetDial(spec); err != nil {
		return nil, err
	}
	open := openTarget
	if s.cfg.OpenTarget != nil {
		open = s.cfg.OpenTarget
	}
	t, err := open(ctx, spec)
	if err != nil {
		return nil, mapNetErr(ctx, err)
	}
	return t, nil
}

func (s *Server) takeBackupSlot() (release func(), err error) {
	if !s.backupRunning.CompareAndSwap(false, true) {
		return nil, errf(rpc.CodeBusy, "another backup operation is still running")
	}
	return func() { s.backupRunning.Store(false) }, nil
}

func (s *Server) backupPush(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.BackupPushArgs](raw)
	if err != nil {
		return nil, err
	}
	if err := s.needBackups(); err != nil {
		return nil, err
	}
	if !rpc.ValidBackupID(a.ID) {
		return nil, errf(rpc.CodeInvalidArgs, "invalid backup id")
	}
	dir, err := s.openBackupDir()
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	name, _, err := archiveFile(dir, a.ID)
	if err != nil {
		return nil, err
	}
	release, err := s.takeBackupSlot()
	if err != nil {
		return nil, err
	}
	defer release()
	f, err := dir.Open(name)
	if err != nil {
		return nil, mapFSErr(err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return nil, errf(rpc.CodeIO, "archive is not a regular file")
	}
	t, err := s.dial(ctx, a.Target)
	if err != nil {
		return nil, err
	}
	defer t.Close()
	h := sha256.New()
	if err := t.Put(ctx, name, io.TeeReader(ctxReader{ctx, f}, h), fi.Size()); err != nil {
		var unverified unverifiedPut
		if errors.As(err, &unverified) {
			return nil, tokenErr(rpc.CodeUploadUnverified)
		}
		return nil, mapNetErr(ctx, err)
	}
	return rpc.BackupPushResult{Name: name, Size: fi.Size(), SHA256: hex.EncodeToString(h.Sum(nil))}, nil
}

func (s *Server) backupPull(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.BackupPullArgs](raw)
	if err != nil {
		return nil, err
	}
	if err := s.needBackups(); err != nil {
		return nil, err
	}
	if !rpc.ValidBackupID(a.ID) {
		return nil, errf(rpc.CodeInvalidArgs, "invalid backup id")
	}
	if a.SHA256 != "" && (len(a.SHA256) != 64 || strings.Trim(a.SHA256, "0123456789abcdef") != "") {
		return nil, errf(rpc.CodeInvalidArgs, "invalid sha256")
	}
	dir, err := s.openBackupDir()
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	if name, enc, err := archiveFile(dir, a.ID); err == nil {
		fi, err := dir.Lstat(name)
		if err != nil {
			return nil, mapFSErr(err)
		}
		return rpc.BackupPullResult{Size: fi.Size(), Encrypted: enc}, nil
	}
	release, err := s.takeBackupSlot()
	if err != nil {
		return nil, err
	}
	defer release()
	t, err := s.dial(ctx, a.Target)
	if err != nil {
		return nil, err
	}
	defer t.Close()
	objs, err := t.List(ctx)
	if err != nil {
		return nil, mapNetErr(ctx, err)
	}
	var name string
	var size int64
	for _, cand := range archiveNames(a.ID) {
		if i := slices.IndexFunc(objs, func(o RemoteObject) bool { return o.Name == cand }); i >= 0 {
			name, size = cand, objs[i].Size
			break
		}
	}
	if name == "" {
		return nil, tokenErr(rpc.CodeNotFound)
	}
	if err := s.checkSpace(s.cfg.BackupDir, size+restoreMargin); err != nil {
		return nil, err
	}
	rc, err := t.Get(ctx, name)
	if err != nil {
		return nil, mapNetErr(ctx, err)
	}
	defer rc.Close()
	rnd := make([]byte, 4)
	rand.Read(rnd)
	part := "." + name + ".pull-" + hex.EncodeToString(rnd)
	out, err := dir.OpenFile(part, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, errf(rpc.CodeIO, err.Error())
	}
	ok := false
	defer func() {
		if !ok {
			out.Close()
			dir.Remove(part)
		}
	}()
	sum := &sumWriter{w: out, h: sha256.New()}
	// One byte past the listed size catches a longer object.
	if _, err := io.Copy(sum, io.LimitReader(ctxReader{ctx, rc}, size+1)); err != nil {
		return nil, mapNetErr(ctx, err)
	}
	if sum.n != size || (a.SHA256 != "" && hex.EncodeToString(sum.h.Sum(nil)) != a.SHA256) {
		return nil, tokenErr(rpc.CodeChecksum)
	}
	if err := out.Sync(); err != nil {
		return nil, errf(rpc.CodeIO, err.Error())
	}
	if err := out.Close(); err != nil {
		return nil, errf(rpc.CodeIO, err.Error())
	}
	if err := dir.Rename(part, name); err != nil {
		return nil, errf(rpc.CodeIO, err.Error())
	}
	ok = true
	return rpc.BackupPullResult{Size: size, Encrypted: strings.HasSuffix(name, encryptedExt)}, nil
}

func (s *Server) backupRemoteList(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.BackupRemoteListArgs](raw)
	if err != nil {
		return nil, err
	}
	t, err := s.dial(ctx, a.Target)
	if err != nil {
		return nil, err
	}
	defer t.Close()
	objs, err := t.List(ctx)
	if err != nil {
		return nil, mapNetErr(ctx, err)
	}
	res := rpc.BackupListResult{Backups: []rpc.BackupInfo{}}
	for _, o := range objs {
		id, ok := idOfArchive(o.Name)
		if !ok {
			continue
		}
		m := rpc.BackupIDRe.FindStringSubmatch(id)
		created, _ := time.Parse("20060102T150405Z", m[2])
		res.Backups = append(res.Backups, rpc.BackupInfo{ID: id, Domain: m[1], Created: created, Size: o.Size, Encrypted: strings.HasSuffix(o.Name, encryptedExt)})
	}
	slices.SortFunc(res.Backups, func(x, y rpc.BackupInfo) int { return strings.Compare(y.ID, x.ID) })
	return res, nil
}

// backupRemoteDelete removes the selected archive format or both legacy names.
func (s *Server) backupRemoteDelete(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.BackupRemoteDeleteArgs](raw)
	if err != nil {
		return nil, err
	}
	if !rpc.ValidBackupID(a.ID) {
		return nil, errf(rpc.CodeInvalidArgs, "invalid backup id")
	}
	t, err := s.dial(ctx, a.Target)
	if err != nil {
		return nil, err
	}
	defer t.Close()
	names := archiveNames(a.ID)
	if a.Encrypted != nil {
		if *a.Encrypted {
			names = names[1:]
		} else {
			names = names[:1]
		}
	}
	for _, n := range names {
		if err := t.Delete(ctx, n); err != nil {
			var he *rpc.Error
			if e := mapNetErr(ctx, err); !(errors.As(e, &he) && he.Code == rpc.CodeNotFound) {
				return nil, e
			}
		}
	}
	return struct{}{}, nil
}

func (s *Server) backupTargetTest(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.TargetTestArgs](raw)
	if err != nil {
		return nil, err
	}
	if f, _ := a.Target.Check(false); f != "" {
		return nil, errf(rpc.CodeInvalidArgs, "invalid target: "+f)
	}
	if a.Target.Type == rpc.TargetSFTP && a.Target.HostKey == "" {
		probe := probeHostKey
		if s.cfg.ProbeHostKey != nil {
			probe = s.cfg.ProbeHostKey
		}
		fp, err := probe(ctx, a.Target)
		if err != nil {
			return nil, mapNetErr(ctx, err)
		}
		return rpc.TargetTestResult{Fingerprint: fp}, nil
	}
	t, err := s.dial(ctx, a.Target)
	if err != nil {
		return nil, err
	}
	defer t.Close()
	rnd := make([]byte, 6)
	rand.Read(rnd)
	name := ".lemp-test-" + hex.EncodeToString(rnd)
	body := []byte("lemp")
	if err := t.Put(ctx, name, bytes.NewReader(body), int64(len(body))); err != nil {
		return nil, mapNetErr(ctx, err)
	}
	if err := t.Delete(ctx, name); err != nil {
		return nil, mapNetErr(ctx, err)
	}
	return rpc.TargetTestResult{Fingerprint: a.Target.HostKey, Pinned: a.Target.Type == rpc.TargetSFTP, Writable: true}, nil
}
