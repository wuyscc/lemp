package helper

import (
	"archive/tar"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"syscall"
	"time"

	"filippo.io/age"
	"github.com/klauspost/compress/zstd"

	"meow/internal/core/isolation"
	"meow/internal/core/stack/db"
	"meow/internal/panel/helper/rpc"
)

// BackupDir is where archives are written; fixed by the helper (ConfigFor),
// never taken from env or requests. It must be root-owned with mode 0700.
const BackupDir = "/var/backups/lemp"

// Archive layout (tar, then zstd, then optionally age/scrypt):
//
//	manifest.json        first entry
//	db/<name>.sql        one mysqldump per database
//	site/<rel>           directories and regular files of <sites_root>/<domain>
//
// Dumps come before files so a database-only restore can stop early. Symlinks,
// hardlinks, devices, FIFOs and sockets are never archived, and restore
// refuses any such entry.
const (
	manifestName  = "manifest.json"
	dbPrefix      = "db/"
	sitePrefix    = "site/"
	maxManifest   = 1 << 20
	backupMargin  = 256 << 20 // free space kept beyond the data size when archiving
	restoreMargin = 64 << 20
	archiveExt    = ".tar.zst"
	encryptedExt  = ".age"
)

// scryptWorkFactor is the age scrypt cost (2^N); tests lower it.
var scryptWorkFactor = 18

// longRunning actions do not hold the action mutex (see Handle).
var longRunning = map[string]bool{rpc.ActionBackupRun: true, rpc.ActionBackupRestore: true, rpc.ActionBackupPush: true, rpc.ActionBackupPull: true}

// networkOnly actions do not mutate local stack configuration and skip
// the action mutex (a slow remote must not stall other actions) but keep the default timeout.
var networkOnly = map[string]bool{rpc.ActionPackageStatus: true, rpc.ActionPackageCheck: true, rpc.ActionPackageSystem: true, rpc.ActionPackageSystemCheck: true, rpc.ActionPHPPackages: true, rpc.ActionPHPLegacy: true, rpc.ActionBackupRemoteList: true, rpc.ActionBackupRemoteDelete: true, rpc.ActionBackupTargetTest: true,
	// Public certificate metadata is read from atomically replaced files.
	rpc.ActionCertGet: true,
	// The vhost a site.www read parses is replaced atomically.
	rpc.ActionSiteWWW: true,
	// site.linked_database reads the site registry, the credentials store
	// and the ownership ledger, each of which is written atomically.
	rpc.ActionSiteLinkedDatabase: true,
	// tools.* keep their own state (toolState) and must answer while a job runs.
	rpc.ActionToolsRun: true, rpc.ActionToolsStatus: true, rpc.ActionToolsList: true}

type backupManifest struct {
	Version    int       `json:"version"`
	Domain     string    `json:"domain"`
	Created    time.Time `json:"created"`
	DBs        []string  `json:"dbs"`
	Files      int       `json:"files"`
	FilesBytes int64     `json:"files_bytes"`
}

func (s *Server) needBackups() error {
	if s.cfg.BackupDir == "" {
		return errf(rpc.CodeInvalidArgs, "backups not configured")
	}
	return nil
}

// openBackupDir opens the archive directory as a jail, creating it (0700) if
// missing. It must be a real directory owned by the helper's user and not
// accessible to group or others.
func (s *Server) openBackupDir() (*os.Root, error) {
	if err := os.Mkdir(s.cfg.BackupDir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, errf(rpc.CodeIO, err.Error())
	}
	fi, err := os.Lstat(s.cfg.BackupDir)
	if err != nil {
		return nil, errf(rpc.CodeIO, err.Error())
	}
	st, _ := fi.Sys().(*syscall.Stat_t)
	if !fi.IsDir() || st == nil || int(st.Uid) != os.Geteuid() || fi.Mode().Perm()&0o077 != 0 {
		return nil, errf(rpc.CodeIO, "backup dir must be a directory owned by the helper with mode 0700")
	}
	r, err := os.OpenRoot(s.cfg.BackupDir)
	if err != nil {
		return nil, errf(rpc.CodeIO, err.Error())
	}
	return r, nil
}

func freeBytes(dir string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil
}

func (s *Server) checkSpace(dir string, need int64) error {
	free, err := freeBytes(dir)
	if err != nil {
		return errf(rpc.CodeIO, err.Error())
	}
	if need < 0 || free < uint64(need) {
		return errf(rpc.CodeNoSpace, "not enough free disk space")
	}
	return nil
}

// ctxReader stops a copy when ctx ends.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// sumWriter writes to w while hashing and counting.
type sumWriter struct {
	w io.Writer
	h hash.Hash
	n int64
}

func (s *sumWriter) Write(p []byte) (int, error) {
	n, err := s.w.Write(p)
	s.h.Write(p[:n])
	s.n += int64(n)
	return n, err
}

// timeoutOr maps a ctx expiry to a timeout error and anything else to fallback.
func timeoutOr(ctx context.Context, err error) error {
	var he *rpc.Error
	if errors.As(err, &he) {
		return err
	}
	if ctx.Err() != nil {
		return errf(rpc.CodeTimeout, "backup operation timed out")
	}
	return mapFSErr(err)
}

// walkSite calls fn for every directory and regular file below the site root
// (parents first). Everything else is counted as skipped.
func walkSite(ctx context.Context, site *os.Root, fn func(rel string, info fs.FileInfo) error) (skipped int, err error) {
	err = fs.WalkDir(site.FS(), ".", func(p string, d fs.DirEntry, werr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if p == "." {
			return werr
		}
		if werr != nil { // unreadable entry or directory: leave it out
			skipped++
			return nil
		}
		typ := d.Type()
		if !rpc.ValidFilePath(p) || !(typ.IsDir() || typ.IsRegular()) {
			skipped++
			if typ.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			skipped++
			return nil
		}
		return fn(p, info)
	})
	return skipped, err
}

func newBackupID(domain string, now time.Time) (string, error) {
	rnd := make([]byte, 4)
	if _, err := rand.Read(rnd); err != nil {
		return "", err
	}
	return domain + "_" + now.UTC().Format("20060102T150405Z") + "_" + hex.EncodeToString(rnd), nil
}

func (s *Server) dumpCmd() (string, []string) {
	bin := "mariadb-dump"
	if s.cfg.DB.Engine == "mysql" {
		bin = "mysqldump"
	}
	if strings.HasPrefix(s.cfg.DB.Client, "/") {
		bin = path.Join(path.Dir(s.cfg.DB.Client), bin)
	}
	var a []string
	if s.cfg.DB.DefaultsFile != "" {
		a = append(a, "--defaults-extra-file="+s.cfg.DB.DefaultsFile)
	}
	return bin, append(a, "--protocol=SOCKET", "--socket="+s.cfg.DB.Socket, "--user=root",
		"--single-transaction", "--quick", "--routines", "--triggers", "--events",
		"--default-character-set=utf8mb4", "--databases")
}

// streamDB runs a DB client command; failures report only "ERROR <n> (<state>)".
func (s *Server) streamDB(ctx context.Context, in io.Reader, out io.Writer, name string, args ...string) error {
	c := s.cmd(name, args...)
	c.Stdin, c.Stdout = in, out
	res, err := s.cfg.Runner.Run(ctx, c)
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return errf(rpc.CodeTimeout, "db client: "+ctx.Err().Error())
	}
	return errf(rpc.CodeDBFailed, db.ClientFailure(res.Stderr, err).Error())
}

// ownsDBs checks (under the action mutex) that every db is helper-created.
func (s *Server) ownsDBs(ctx context.Context, dbs []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range dbs {
		if err := s.ledger.Owns(d, "", ""); err != nil {
			return dbErr(ctx, err)
		}
	}
	return nil
}

func (s *Server) backupRun(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.BackupRunArgs](raw)
	if err != nil {
		return nil, err
	}
	if err := s.needBackups(); err != nil {
		return nil, err
	}
	switch {
	case !rpc.ValidDomain(a.Domain):
		return nil, errf(rpc.CodeInvalidArgs, "invalid domain")
	case len(a.DBs) > rpc.MaxBackupDBs:
		return nil, errf(rpc.CodeInvalidArgs, "too many databases")
	case a.Passphrase != "" && !rpc.ValidBackupPassphrase(a.Passphrase):
		return nil, errf(rpc.CodeInvalidArgs, "invalid passphrase")
	}
	for i, d := range a.DBs {
		if !db.ValidName(d) || slices.Contains(a.DBs[:i], d) {
			return nil, errf(rpc.CodeInvalidArgs, "invalid or duplicate database name")
		}
	}
	if len(a.DBs) > 0 {
		if err := s.needDB(); err != nil {
			return nil, err
		}
		if err := s.ownsDBs(ctx, a.DBs); err != nil {
			return nil, err
		}
	}
	site, _, err := s.openSite(a.Domain)
	if err != nil {
		return nil, err
	}
	defer site.Close()
	dir, err := s.openBackupDir()
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	release, err := s.takeBackupSlot()
	if err != nil {
		return nil, err
	}
	defer release()

	info, err := s.writeArchive(ctx, a, site, dir)
	if err != nil {
		return nil, timeoutOr(ctx, err)
	}
	return info, nil
}

func (s *Server) writeArchive(ctx context.Context, a rpc.BackupRunArgs, site, dir *os.Root) (*rpc.BackupInfo, error) {
	// Size pass (also the manifest's counts): refuse before writing when the disk is clearly too small.
	man := backupManifest{Version: 1, Domain: a.Domain, Created: time.Now().UTC().Truncate(time.Second), DBs: append([]string{}, a.DBs...)}
	if _, err := walkSite(ctx, site, func(_ string, fi fs.FileInfo) error {
		if fi.Mode().IsRegular() {
			man.FilesBytes += fi.Size()
			man.Files++
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if err := s.checkSpace(s.cfg.BackupDir, man.FilesBytes+backupMargin); err != nil {
		return nil, err
	}

	id, err := newBackupID(a.Domain, man.Created)
	if err != nil {
		return nil, errf(rpc.CodeInternal, err.Error())
	}
	name := id + archiveExt
	if a.Passphrase != "" {
		name += encryptedExt
	}
	rnd := make([]byte, 4)
	rand.Read(rnd)
	suffix := hex.EncodeToString(rnd)

	// Dumps go to temp files first: tar entries need their size up front, and
	// a failing database aborts before any archive bytes are written.
	dumps := map[string]string{}
	defer func() {
		for _, t := range dumps {
			dir.Remove(t)
		}
	}()
	for _, db := range a.DBs {
		tmp := ".dump-" + suffix + "-" + db
		f, err := dir.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return nil, errf(rpc.CodeIO, err.Error())
		}
		dumps[db] = tmp
		bin, args := s.dumpCmd()
		err = s.streamDB(ctx, nil, f, bin, append(args, db)...)
		if cerr := f.Close(); err == nil && cerr != nil {
			err = errf(rpc.CodeIO, cerr.Error())
		}
		if err != nil {
			return nil, err
		}
	}

	part := "." + name + ".part-" + suffix
	f, err := dir.OpenFile(part, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, errf(rpc.CodeIO, err.Error())
	}
	ok := false
	defer func() {
		if !ok {
			f.Close()
			dir.Remove(part)
		}
	}()
	sum := &sumWriter{w: f, h: sha256.New()}
	var w io.Writer = sum
	var enc io.WriteCloser
	if a.Passphrase != "" {
		rec, err := age.NewScryptRecipient(a.Passphrase)
		if err != nil {
			return nil, errf(rpc.CodeInternal, "encryption setup failed")
		}
		rec.SetWorkFactor(scryptWorkFactor)
		if enc, err = age.Encrypt(sum, rec); err != nil {
			return nil, errf(rpc.CodeIO, err.Error())
		}
		w = enc
	}
	zw, err := zstd.NewWriter(w, zstd.WithEncoderConcurrency(2))
	if err != nil {
		return nil, errf(rpc.CodeInternal, err.Error())
	}
	tw := tar.NewWriter(zw)

	mb, _ := json.Marshal(man)
	if err := tw.WriteHeader(&tar.Header{Name: manifestName, Typeflag: tar.TypeReg, Mode: 0o600, Size: int64(len(mb)), ModTime: man.Created}); err != nil {
		return nil, errf(rpc.CodeIO, err.Error())
	}
	if _, err := tw.Write(mb); err != nil {
		return nil, errf(rpc.CodeIO, err.Error())
	}
	for _, db := range a.DBs {
		if err := addTempFile(ctx, tw, dir, dbPrefix+db+".sql", dumps[db], man.Created); err != nil {
			return nil, err
		}
	}
	var written int64
	skipped, err := walkSite(ctx, site, func(rel string, fi fs.FileInfo) error {
		st, _ := fi.Sys().(*syscall.Stat_t)
		hdr := &tar.Header{Name: sitePrefix + rel, Mode: int64(fi.Mode().Perm()), ModTime: fi.ModTime()}
		if st != nil {
			hdr.Uid, hdr.Gid = int(st.Uid), int(st.Gid)
		}
		if fi.IsDir() {
			hdr.Typeflag, hdr.Name = tar.TypeDir, hdr.Name+"/"
			return tw.WriteHeader(hdr)
		}
		// O_NOFOLLOW/O_NONBLOCK: a file swapped for a symlink or FIFO after
		// the walk must neither be followed nor block the helper.
		in, err := site.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			return nil // vanished or became unreadable
		}
		defer in.Close()
		cur, err := in.Stat()
		if err != nil || !cur.Mode().IsRegular() {
			return nil
		}
		hdr.Typeflag, hdr.Size = tar.TypeReg, cur.Size()
		if written += cur.Size(); written > man.FilesBytes+(64<<20) {
			return errf(rpc.CodeIO, "site grew while being archived")
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if _, err := io.Copy(tw, io.LimitReader(ctxReader{ctx, in}, cur.Size())); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, c := range []interface{ Close() error }{tw, zw} {
		if err := c.Close(); err != nil {
			return nil, errf(rpc.CodeIO, err.Error())
		}
	}
	if enc != nil {
		if err := enc.Close(); err != nil {
			return nil, errf(rpc.CodeIO, err.Error())
		}
	}
	if err := f.Sync(); err != nil {
		return nil, errf(rpc.CodeIO, err.Error())
	}
	if err := f.Close(); err != nil {
		return nil, errf(rpc.CodeIO, err.Error())
	}
	if err := dir.Rename(part, name); err != nil {
		return nil, errf(rpc.CodeIO, err.Error())
	}
	ok = true
	return &rpc.BackupInfo{ID: id, Domain: a.Domain, Created: man.Created, Size: sum.n, Encrypted: a.Passphrase != "",
		SHA256: hex.EncodeToString(sum.h.Sum(nil)), Skipped: skipped}, nil
}

func addTempFile(ctx context.Context, tw *tar.Writer, dir *os.Root, entry, tmp string, mod time.Time) error {
	in, err := dir.Open(tmp)
	if err != nil {
		return errf(rpc.CodeIO, err.Error())
	}
	defer in.Close()
	fi, err := in.Stat()
	if err != nil {
		return errf(rpc.CodeIO, err.Error())
	}
	if err := tw.WriteHeader(&tar.Header{Name: entry, Typeflag: tar.TypeReg, Mode: 0o600, Size: fi.Size(), ModTime: mod}); err != nil {
		return errf(rpc.CodeIO, err.Error())
	}
	if _, err := io.Copy(tw, ctxReader{ctx, in}); err != nil {
		return err
	}
	return nil
}

// archiveFile finds the stored file for id and whether it is encrypted.
func archiveFile(dir *os.Root, id string) (name string, encrypted bool, err error) {
	for _, n := range []string{id + archiveExt, id + archiveExt + encryptedExt} {
		if _, err := dir.Lstat(n); err == nil {
			return n, strings.HasSuffix(n, encryptedExt), nil
		}
	}
	return "", false, errf(rpc.CodeNotFound, "backup not found")
}

func (s *Server) backupList(ctx context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	if err := s.needBackups(); err != nil {
		return nil, err
	}
	dir, err := s.openBackupDir()
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	d, err := dir.Open(".")
	if err != nil {
		return nil, errf(rpc.CodeIO, err.Error())
	}
	defer d.Close()
	des, err := d.ReadDir(-1)
	if err != nil {
		return nil, errf(rpc.CodeIO, err.Error())
	}
	res := rpc.BackupListResult{Backups: []rpc.BackupInfo{}}
	for _, de := range des {
		n := de.Name()
		enc := strings.HasSuffix(n, encryptedExt)
		id, found := strings.CutSuffix(strings.TrimSuffix(n, encryptedExt), archiveExt)
		m := rpc.BackupIDRe.FindStringSubmatch(id)
		if !found || m == nil || !de.Type().IsRegular() {
			continue
		}
		fi, err := de.Info()
		if err != nil {
			continue
		}
		created, _ := time.Parse("20060102T150405Z", m[2])
		res.Backups = append(res.Backups, rpc.BackupInfo{ID: id, Domain: m[1], Created: created, Size: fi.Size(), Encrypted: enc})
	}
	slices.SortFunc(res.Backups, func(x, y rpc.BackupInfo) int {
		if c := y.Created.Compare(x.Created); c != 0 {
			return c
		}
		return strings.Compare(y.ID, x.ID)
	})
	return res, nil
}

func (s *Server) backupDelete(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.BackupIDArgs](raw)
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
	if err := dir.Remove(name); err != nil {
		return nil, mapFSErr(err)
	}
	return struct{}{}, nil
}

func (s *Server) backupRestore(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.BackupRestoreArgs](raw)
	if err != nil {
		return nil, err
	}
	if err := s.needBackups(); err != nil {
		return nil, err
	}
	switch {
	case !rpc.ValidBackupID(a.ID):
		return nil, errf(rpc.CodeInvalidArgs, "invalid backup id")
	case !a.Files && !a.DB:
		return nil, errf(rpc.CodeInvalidArgs, "nothing to restore")
	case a.Passphrase != "" && !rpc.ValidBackupPassphrase(a.Passphrase):
		return nil, errf(rpc.CodeBadPassphrase, "invalid passphrase")
	}
	domain := rpc.BackupIDRe.FindStringSubmatch(a.ID)[1]
	dir, err := s.openBackupDir()
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	name, encrypted, err := archiveFile(dir, a.ID)
	if err != nil {
		return nil, err
	}
	if encrypted && a.Passphrase == "" {
		return nil, errf(rpc.CodeBadPassphrase, "the archive is encrypted: a passphrase is required")
	}
	var site *os.Root
	var entry isolation.Entry
	if a.Files {
		if site, entry, err = s.openSite(domain); err != nil {
			return nil, err
		}
		defer site.Close()
	}
	if a.DB {
		if err := s.needDB(); err != nil {
			return nil, err
		}
	}
	// The site lock comes before s.mu, which ownsDBs takes during extract.
	known := a.Files
	if !known {
		if entry, known, err = isolation.RegistryAt(s.cfg.Root).Get(domain); err != nil {
			return nil, errf(rpc.CodeInternal, err.Error())
		}
	}
	lockCtx, unlock, he := s.lock(ctx, siteLock, domain)
	if he != nil {
		return nil, he
	}
	defer unlock()
	ctx = lockCtx
	// The site may have been replaced while the request waited for the lock.
	// Only its identity counts: serving changes such as State may happen.
	now, ok, err := isolation.RegistryAt(s.cfg.Root).Get(domain)
	if err != nil {
		return nil, errf(rpc.CodeInternal, err.Error())
	}
	if ok != known || now.ID != entry.ID || now.User != entry.User || now.UID != entry.UID {
		return nil, errf(rpc.CodeSiteIdentityChanged, "site identity has changed")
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
	var src io.Reader = f
	if encrypted {
		id, err := age.NewScryptIdentity(a.Passphrase)
		if err != nil {
			return nil, errf(rpc.CodeBadPassphrase, "invalid passphrase")
		}
		if src, err = age.Decrypt(f, id); err != nil {
			return nil, errf(rpc.CodeBadPassphrase, "wrong passphrase or corrupt archive")
		}
	}
	zr, err := zstd.NewReader(src, zstd.WithDecoderConcurrency(1))
	if err != nil {
		return nil, errf(rpc.CodeBadArchive, "not a valid archive")
	}
	defer zr.Close()
	res, err := s.extract(ctx, tar.NewReader(ctxReader{ctx, zr}), domain, a, site, entry)
	if err != nil {
		return nil, timeoutOr(ctx, err)
	}
	return res, nil
}

func bad(msg string) error { return errf(rpc.CodeBadArchive, msg) }

// extract applies the archive to the site and databases. Every entry name and
// type is validated before it is acted on; the site is only reachable through
// the os.Root, so a name or an existing symlink cannot lead outside it.
func (s *Server) extract(ctx context.Context, tr *tar.Reader, domain string, a rpc.BackupRestoreArgs, site *os.Root, entry isolation.Entry) (*rpc.BackupRestoreResult, error) {
	hdr, err := tr.Next()
	if err != nil || hdr.Name != manifestName || hdr.Typeflag != tar.TypeReg || hdr.Size > maxManifest {
		return nil, bad("missing manifest")
	}
	var man backupManifest
	dec := json.NewDecoder(io.LimitReader(tr, maxManifest))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&man); err != nil || man.Version != 1 || man.Domain != domain || man.FilesBytes < 0 {
		return nil, bad("invalid manifest")
	}
	for _, d := range man.DBs {
		if !db.ValidName(d) {
			return nil, bad("invalid manifest")
		}
	}
	if a.DB {
		if err := s.ownsDBs(ctx, man.DBs); err != nil {
			return nil, err
		}
	}
	if a.Files {
		paths, err := isolation.PathsFor(s.cfg.Root, domain)
		if err != nil {
			return nil, errf(rpc.CodeInvalidArgs, err.Error())
		}
		if err := s.checkSpace(paths.Code, man.FilesBytes+restoreMargin); err != nil {
			return nil, err
		}
	}
	res := &rpc.BackupRestoreResult{DBs: []string{}}
	var written int64
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, bad("corrupt archive")
		}
		switch {
		case strings.HasPrefix(hdr.Name, dbPrefix):
			db, ok := strings.CutSuffix(strings.TrimPrefix(hdr.Name, dbPrefix), ".sql")
			if hdr.Typeflag != tar.TypeReg || !ok || !slices.Contains(man.DBs, db) {
				return nil, bad("unexpected entry")
			}
			if !a.DB {
				continue
			}
			args := append(s.dbArgv(), "--one-database", db)
			if err := s.streamDB(ctx, tr, io.Discard, s.cfg.DB.Client, args...); err != nil {
				return nil, err
			}
			res.DBs = append(res.DBs, db)
		case strings.HasPrefix(hdr.Name, sitePrefix):
			if !a.Files {
				return res, nil // site entries follow all dumps
			}
			rel := strings.TrimSuffix(strings.TrimPrefix(hdr.Name, sitePrefix), "/")
			if !rpc.ValidFilePath(rel) || rel == "" {
				return nil, bad("unsafe entry name")
			}
			switch hdr.Typeflag {
			case tar.TypeDir:
				err = s.restoreDir(site, rel, hdr, entry.UID)
			case tar.TypeReg:
				if written += hdr.Size; hdr.Size < 0 || written > man.FilesBytes {
					return nil, bad("archive is larger than its manifest")
				}
				err = s.restoreFile(ctx, site, rel, hdr, tr, entry.UID)
				res.Files++
			default:
				return nil, bad("links and special files are not restored")
			}
			if err != nil {
				return nil, err
			}
		default:
			return nil, bad("unexpected entry")
		}
	}
	return res, nil
}

// restoreOwner gives every restored file and directory to the site user and
// meow-web, regardless of what uid/gid the archive carried.
func (s *Server) restoreOwner(siteUID int, _ *tar.Header) (uid, gid int) {
	return siteUID, s.cfg.WebGID
}

func restorePerm(h *tar.Header) fs.FileMode { return fs.FileMode(h.Mode).Perm() &^ 0o002 }

func (s *Server) restoreDir(site *os.Root, rel string, h *tar.Header, siteUID int) error {
	fi, err := site.Lstat(rel)
	switch {
	case err == nil && fi.IsDir():
		return nil // existing directories keep owner and mode
	case err == nil:
		return bad("directory replaces a non-directory")
	case !errors.Is(err, fs.ErrNotExist):
		return mapFSErr(err)
	}
	if err := site.Mkdir(rel, 0o700); err != nil {
		return mapFSErr(err)
	}
	d, err := site.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
	if err != nil {
		return mapFSErr(err)
	}
	defer d.Close()
	uid, gid := s.restoreOwner(siteUID, h)
	if err := d.Chown(uid, gid); err != nil {
		return mapFSErr(err)
	}
	if err := d.Chmod(restorePerm(h) | fs.ModeSetgid); err != nil {
		return mapFSErr(err)
	}
	return nil
}

func (s *Server) restoreFile(ctx context.Context, site *os.Root, rel string, h *tar.Header, r io.Reader, siteUID int) error {
	dir, base, err := openParent(site, rel)
	if err != nil {
		return err
	}
	defer dir.Close()
	if fi, err := dir.Lstat(base); err == nil && fi.IsDir() {
		return bad("file replaces a directory")
	}
	rnd := make([]byte, 8)
	rand.Read(rnd)
	tmp := "." + base + ".tmp-" + hex.EncodeToString(rnd)
	if len(tmp) > 255 {
		return bad("name too long")
	}
	f, err := dir.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return mapFSErr(err)
	}
	uid, gid := s.restoreOwner(siteUID, h)
	_, err = io.Copy(f, r)
	if err == nil {
		err = f.Chown(uid, gid)
	}
	if err == nil {
		err = f.Chmod(restorePerm(h))
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = dir.Rename(tmp, base)
	}
	if err != nil {
		dir.Remove(tmp)
		return err
	}
	dir.Chtimes(base, h.ModTime, h.ModTime)
	return nil
}
