package update

import (
	"context"
	"debug/buildinfo"
	"debug/elf"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

func (u *Updater) checkLocal(ctx context.Context, edition string) (assessedRelease, VerifiedRelease, error) {
	target, err := resolveReleaseTarget(u.BinDir, edition, u.Arch, "", "")
	if err != nil {
		return assessedRelease{}, VerifiedRelease{}, err
	}
	if filepath.Base(u.File) != target.asset {
		return assessedRelease{}, VerifiedRelease{}, fmt.Errorf("local release must be named %s for the installed %s edition", target.asset, edition)
	}
	checksumPath := u.ChecksumFile
	if checksumPath == "" {
		checksumPath = u.File + ".sha256"
	}
	want, err := localSidecar(checksumPath, target.asset)
	if err != nil {
		return assessedRelease{}, VerifiedRelease{}, fmt.Errorf("read release checksum: %w", err)
	}
	tmp, err := os.MkdirTemp("", "meow-release-*")
	if err != nil {
		return assessedRelease{}, VerifiedRelease{}, err
	}
	rel := VerifiedRelease{tmpDir: tmp, Dir: filepath.Join(tmp, "extract"), SHA256: want}
	keep := false
	defer func() {
		if !keep {
			rel.Cleanup()
		}
	}()
	archive := filepath.Join(tmp, target.asset)
	src, err := openLocalFile(u.File)
	if err != nil {
		return assessedRelease{}, VerifiedRelease{}, err
	}
	defer src.Close()
	dst, err := os.OpenFile(archive, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return assessedRelease{}, VerifiedRelease{}, err
	}
	const maxArchive = 2*maxBinaryBytes + 1<<20
	n, copyErr := io.Copy(dst, io.LimitReader(localReader{ctx, src}, maxArchive+1))
	if err := errors.Join(copyErr, dst.Close()); err != nil {
		return assessedRelease{}, VerifiedRelease{}, err
	}
	if n > maxArchive {
		return assessedRelease{}, VerifiedRelease{}, errors.New("local release archive exceeds size limit")
	}
	if err := VerifySum(archive, "sha256", want); err != nil {
		return assessedRelease{}, VerifiedRelease{}, fmt.Errorf("checksum verification: %w", err)
	}
	if err := os.Mkdir(rel.Dir, 0700); err != nil {
		return assessedRelease{}, VerifiedRelease{}, err
	}
	bins := editionBinaries(edition)
	if err := extractReleaseBinaries(archive, rel.Dir, bins, true); err != nil {
		return assessedRelease{}, VerifiedRelease{}, fmt.Errorf("extraction: %w", err)
	}
	res := assessedRelease{
		CheckResult: CheckResult{
			Edition: edition, Arch: target.arch, Asset: target.asset,
			RemoteSHA256: want, LocalSHA256: u.localChecksum(target.binDir, target.asset),
			CurrentVersion: u.CurrentVersion,
		},
		release: checkedRelease{asset: target.asset, sha256: want},
	}
	for _, name := range bins {
		path := filepath.Join(rel.Dir, name)
		if err := verifyLinuxBinary(path, name, target.arch); err != nil {
			return assessedRelease{}, VerifiedRelease{}, err
		}
		sum, err := fileSum(path, "sha256")
		if err != nil {
			return assessedRelease{}, VerifiedRelease{}, err
		}
		res.UpdateAvailable = res.UpdateAvailable || !releaseBinaryMatches(filepath.Join(target.binDir, name), sum)
	}
	if err := ctx.Err(); err != nil {
		return assessedRelease{}, VerifiedRelease{}, err
	}
	keep = true
	return res, rel, nil
}

func detectInstalledEdition(root, binDir string) string {
	if DetectEdition(binDir) == EditionFull {
		return EditionFull
	}
	if fi, err := os.Stat(rootPath(root, "/opt/meow-lemp/panel/meow-panel")); err == nil && fi.Mode().IsRegular() {
		return EditionFull
	}
	return EditionCLI
}

type localReader struct {
	context.Context
	io.Reader
}

func (r localReader) Read(p []byte) (int, error) {
	if err := r.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

func openLocalFile(path string) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("%s is not a regular file", path)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func localSidecar(path, asset string) (string, error) {
	f, err := openLocalFile(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	body, err := io.ReadAll(io.LimitReader(f, maxChecksumBytes+1))
	if err != nil {
		return "", err
	}
	line := strings.TrimRight(string(body), "\r\n")
	fields := strings.Fields(line)
	if len(body) > maxChecksumBytes || strings.ContainsAny(line, "\r\n") || len(fields) != 2 || strings.TrimPrefix(fields[1], "*") != asset {
		return "", fmt.Errorf("expected one SHA-256 record for %s", asset)
	}
	sum, err := hex.DecodeString(fields[0])
	if err != nil || len(sum) != 32 {
		return "", errors.New("invalid SHA-256 digest")
	}
	return strings.ToLower(fields[0]), nil
}

func verifyLinuxBinary(path, name, arch string) error {
	bin, err := elf.Open(path)
	if err != nil {
		return fmt.Errorf("%s is not a Linux ELF executable: %w", name, err)
	}
	defer bin.Close()
	want := elf.EM_X86_64
	if arch == "arm64" {
		want = elf.EM_AARCH64
	}
	if bin.Machine != want || bin.Class != elf.ELFCLASS64 || bin.Data != elf.ELFDATA2LSB ||
		(bin.Type != elf.ET_EXEC && bin.Type != elf.ET_DYN) ||
		(bin.OSABI != elf.ELFOSABI_NONE && bin.OSABI != elf.ELFOSABI_LINUX) {
		return fmt.Errorf("%s is not a Linux %s executable", name, arch)
	}
	info, err := buildinfo.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read %s build information: %w", name, err)
	}
	if info.Path != "meow/cmd/"+name {
		return fmt.Errorf("%s has unexpected executable identity %q", name, info.Path)
	}
	settings := make(map[string]string, len(info.Settings))
	for _, setting := range info.Settings {
		settings[setting.Key] = setting.Value
	}
	if settings["GOOS"] != "linux" || settings["GOARCH"] != arch {
		return fmt.Errorf("%s was not built for Linux %s", name, arch)
	}
	return nil
}
