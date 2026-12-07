package server

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"log"
	"path"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"

	"meow/internal/panel/api"
	"meow/internal/panel/helper/rpc"
)

// fileMgr is the jailed file manager. Every route addresses one site by id
// and a path relative to its directory; the helper does all file access.
type fileMgr struct {
	sites *sites
	h     *rpc.Client
}

type fileEntry struct {
	Name     string    `json:"name"`
	Type     string    `json:"type"` // file | dir | symlink | other
	Size     int64     `json:"size"`
	Mode     string    `json:"mode"`
	Modified time.Time `json:"modified"`
}

type pathReq struct {
	Path string `json:"path" validate:"required,file_path"`
}

type writeFileReq struct {
	Path    string `json:"path" validate:"required,file_path"`
	Content string `json:"content"` // size checked in bytes by the handler
}

type renameReq struct {
	From string `json:"from" validate:"required,file_path"`
	To   string `json:"to" validate:"required,file_path"`
}

func callFileVoid(fn func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), helperTimeout)
	defer cancel()
	if err := fn(ctx); err != nil {
		return fileErr(err)
	}
	return nil
}

func callFileResult[T any](fn func(context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(context.Background(), helperTimeout)
	defer cancel()
	res, err := fn(ctx)
	if err != nil {
		var zero T
		return zero, fileErr(err)
	}
	return res, nil
}

// queryPath reads ?path=, which may be empty only if allowEmpty (the site root).
func queryPath(c fiber.Ctx, allowEmpty bool) (string, error) {
	p := c.Query("path")
	if !rpc.ValidFilePath(p) || (p == "" && !allowEmpty) {
		return "", api.FieldErr("path", "must be a relative path inside the site")
	}
	return p, nil
}

func (f *fileMgr) list(c fiber.Ctx) error {
	st, err := f.sites.get(c.Params("id"))
	if err != nil {
		return err
	}
	p, err := queryPath(c, true)
	if err != nil {
		return err
	}
	res, err := callFileResult(func(ctx context.Context) (rpc.FSListResult, error) {
		return f.h.FSList(ctx, rpc.FileArgs{Domain: st.Domain, Path: p})
	})
	if err != nil {
		return err
	}
	out := make([]fileEntry, 0, len(res.Entries))
	for _, e := range res.Entries {
		out = append(out, fileEntry{e.Name, e.Type, e.Size, e.Mode, time.Unix(e.MTime, 0).UTC()})
	}
	return api.OK(c, fiber.Map{"path": p, "entries": out, "truncated": res.Truncated})
}

func (f *fileMgr) read(c fiber.Ctx) error {
	st, err := f.sites.get(c.Params("id"))
	if err != nil {
		return err
	}
	p, err := queryPath(c, false)
	if err != nil {
		return err
	}
	res, err := callFileResult(func(ctx context.Context) (rpc.FSReadResult, error) {
		return f.h.FSRead(ctx, rpc.FileArgs{Domain: st.Domain, Path: p})
	})
	if err != nil {
		return err
	}
	return api.OK(c, fiber.Map{"path": p, "content": res.Content, "size": res.Size, "mode": res.Mode, "modified": time.Unix(res.MTime, 0).UTC()})
}

func (f *fileMgr) write(c fiber.Ctx) error {
	st, err := f.sites.get(c.Params("id"))
	if err != nil {
		return err
	}
	in, err := api.Bind[writeFileReq](c)
	if err != nil {
		return err
	}
	if len(in.Content) > rpc.MaxEditBytes {
		return errTooLarge
	}
	if err := callFileVoid(func(ctx context.Context) error {
		return f.h.FSWrite(ctx, rpc.FSWriteArgs{Domain: st.Domain, Path: in.Path, Content: in.Content})
	}); err != nil {
		return err
	}
	return api.OK(c, fiber.Map{})
}

func (f *fileMgr) mkdir(c fiber.Ctx) error {
	st, err := f.sites.get(c.Params("id"))
	if err != nil {
		return err
	}
	in, err := api.Bind[pathReq](c)
	if err != nil {
		return err
	}
	if err := callFileVoid(func(ctx context.Context) error {
		return f.h.FSMkdir(ctx, rpc.FileArgs{Domain: st.Domain, Path: in.Path})
	}); err != nil {
		return err
	}
	return c.Status(fiber.StatusCreated).JSON(api.Envelope{Data: fiber.Map{}})
}

// remove deletes a file or empty folder; ?recursive=true also deletes a
// non-empty folder. The site root cannot be addressed (path is required).
func (f *fileMgr) remove(c fiber.Ctx) error {
	st, err := f.sites.get(c.Params("id"))
	if err != nil {
		return err
	}
	p, err := queryPath(c, false)
	if err != nil {
		return err
	}
	if err := callFileVoid(func(ctx context.Context) error {
		return f.h.FSDelete(ctx, rpc.FSDeleteArgs{Domain: st.Domain, Path: p, Recursive: c.Query("recursive") == "true"})
	}); err != nil {
		return err
	}
	return api.OK(c, fiber.Map{})
}

func (f *fileMgr) rename(c fiber.Ctx) error {
	st, err := f.sites.get(c.Params("id"))
	if err != nil {
		return err
	}
	in, err := api.Bind[renameReq](c)
	if err != nil {
		return err
	}
	if err := callFileVoid(func(ctx context.Context) error {
		return f.h.FSRename(ctx, rpc.FSRenameArgs{Domain: st.Domain, From: in.From, To: in.To})
	}); err != nil {
		return err
	}
	return api.OK(c, fiber.Map{})
}

// upload takes multipart/form-data: file (one file), path (target folder,
// "" = site root) and overwrite ("true" to replace). The file is capped at
// rpc.MaxUploadBytes and sent to the helper base64-encoded.
func (f *fileMgr) upload(c fiber.Ctx) error {
	st, err := f.sites.get(c.Params("id"))
	if err != nil {
		return err
	}
	dir := c.FormValue("path")
	if !rpc.ValidFilePath(dir) {
		return api.FieldErr("path", "must be a relative path inside the site")
	}
	fh, err := c.FormFile("file")
	if err != nil {
		return api.FieldErr("file", "is required")
	}
	if fh.Size > rpc.MaxUploadBytes {
		return errTooLarge
	}
	name := fh.Filename
	if name == "" || strings.Contains(name, "/") || !rpc.ValidFilePath(name) {
		return api.FieldErr("file", "has an invalid file name")
	}
	rd, err := fh.Open()
	if err != nil {
		return api.FieldErr("file", "cannot be read")
	}
	defer rd.Close()
	data, err := io.ReadAll(io.LimitReader(rd, rpc.MaxUploadBytes+1))
	if err != nil {
		return api.FieldErr("file", "cannot be read")
	}
	if len(data) > rpc.MaxUploadBytes {
		return errTooLarge
	}
	args := rpc.FSUploadArgs{Domain: st.Domain, Path: path.Join(dir, name), Data: base64.StdEncoding.EncodeToString(data),
		Overwrite: c.FormValue("overwrite") == "true"}
	if err := callFileVoid(func(ctx context.Context) error {
		return f.h.FSUpload(ctx, args)
	}); err != nil {
		return err
	}
	return c.Status(fiber.StatusCreated).JSON(api.Envelope{Data: fiber.Map{"path": args.Path, "size": len(data)}})
}

var errTooLarge = api.Err(fiber.StatusRequestEntityTooLarge, "too_large", "the file is too large")

// fileErr maps helper failures to fixed API errors; messages are logged only.
func fileErr(err error) error {
	var he *rpc.Error
	if !errors.As(err, &he) {
		return helperErr(err)
	}
	log.Printf("files: helper: %v", he)
	switch he.Code {
	case rpc.CodeNotFound:
		return api.Err(fiber.StatusNotFound, "not_found", "file or folder not found")
	case rpc.CodeExists:
		return api.Err(fiber.StatusConflict, "exists", "a file or folder with that name already exists")
	case rpc.CodeNotEmpty:
		return api.Err(fiber.StatusConflict, "not_empty", "the folder is not empty")
	case rpc.CodeTooLarge, rpc.CodeBadRequest:
		return errTooLarge
	case rpc.CodeBinary:
		return api.Err(fiber.StatusUnsupportedMediaType, "binary", "this is not a text file")
	case rpc.CodePathEscape:
		return api.Err(fiber.StatusUnprocessableEntity, "path_escape", "the path leaves the site directory")
	case rpc.CodeInvalidArgs:
		return api.Err(fiber.StatusUnprocessableEntity, "invalid_target", "that is not possible for this path")
	}
	return helperErr(err)
}
