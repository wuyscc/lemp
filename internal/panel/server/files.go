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
	"meow/internal/panel/helper"
)

func init() {
	api.Register("file_path", helper.ValidFilePath, "must be a relative path without '..', control characters or backslashes")
}

// fileMgr is the jailed file manager. Every route addresses one site by id
// and a path relative to its directory; the helper does all file access.
type fileMgr struct {
	sites *sites
	h     Helper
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

func (f *fileMgr) call(action string, args, out any) error {
	ctx, cancel := context.WithTimeout(context.Background(), helperTimeout)
	defer cancel()
	if err := f.h.Call(ctx, action, args, out); err != nil {
		return fileErr(err)
	}
	return nil
}

// queryPath reads ?path=, which may be empty only if allowEmpty (the site root).
func queryPath(c fiber.Ctx, allowEmpty bool) (string, error) {
	p := c.Query("path")
	if !helper.ValidFilePath(p) || (p == "" && !allowEmpty) {
		return "", queryErr("path", "must be a relative path inside the site")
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
	var res helper.FSListResult
	if err := f.call(helper.ActionFSList, helper.FileArgs{Domain: st.Domain, Path: p}, &res); err != nil {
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
	var res helper.FSReadResult
	if err := f.call(helper.ActionFSRead, helper.FileArgs{Domain: st.Domain, Path: p}, &res); err != nil {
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
	if len(in.Content) > helper.MaxEditBytes {
		return errTooLarge
	}
	if err := f.call(helper.ActionFSWrite, helper.FSWriteArgs{Domain: st.Domain, Path: in.Path, Content: in.Content}, nil); err != nil {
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
	if err := f.call(helper.ActionFSMkdir, helper.FileArgs{Domain: st.Domain, Path: in.Path}, nil); err != nil {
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
	if err := f.call(helper.ActionFSDelete, helper.FSDeleteArgs{Domain: st.Domain, Path: p, Recursive: c.Query("recursive") == "true"}, nil); err != nil {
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
	if err := f.call(helper.ActionFSRename, helper.FSRenameArgs{Domain: st.Domain, From: in.From, To: in.To}, nil); err != nil {
		return err
	}
	return api.OK(c, fiber.Map{})
}

// upload takes multipart/form-data: file (one file), path (target folder,
// "" = site root) and overwrite ("true" to replace). The file is capped at
// helper.MaxUploadBytes and sent to the helper base64-encoded.
func (f *fileMgr) upload(c fiber.Ctx) error {
	st, err := f.sites.get(c.Params("id"))
	if err != nil {
		return err
	}
	dir := c.FormValue("path")
	if !helper.ValidFilePath(dir) {
		return queryErr("path", "must be a relative path inside the site")
	}
	fh, err := c.FormFile("file")
	if err != nil {
		return queryErr("file", "is required")
	}
	if fh.Size > helper.MaxUploadBytes {
		return errTooLarge
	}
	name := fh.Filename
	if name == "" || strings.Contains(name, "/") || !helper.ValidFilePath(name) {
		return queryErr("file", "has an invalid file name")
	}
	rd, err := fh.Open()
	if err != nil {
		return queryErr("file", "cannot be read")
	}
	defer rd.Close()
	data, err := io.ReadAll(io.LimitReader(rd, helper.MaxUploadBytes+1))
	if err != nil {
		return queryErr("file", "cannot be read")
	}
	if len(data) > helper.MaxUploadBytes {
		return errTooLarge
	}
	args := helper.FSUploadArgs{Domain: st.Domain, Path: path.Join(dir, name), Data: base64.StdEncoding.EncodeToString(data),
		Overwrite: c.FormValue("overwrite") == "true"}
	if err := f.call(helper.ActionFSUpload, args, nil); err != nil {
		return err
	}
	return c.Status(fiber.StatusCreated).JSON(api.Envelope{Data: fiber.Map{"path": args.Path, "size": len(data)}})
}

var errTooLarge = api.Err(fiber.StatusRequestEntityTooLarge, "too_large", "the file is too large")

// fileErr maps helper failures to fixed API errors; messages are logged only.
func fileErr(err error) error {
	var he *helper.Error
	if !errors.As(err, &he) {
		return helperErr(err)
	}
	log.Printf("files: helper: %v", he)
	switch he.Code {
	case helper.CodeNotFound:
		return api.Err(fiber.StatusNotFound, "not_found", "file or folder not found")
	case helper.CodeExists:
		return api.Err(fiber.StatusConflict, "exists", "a file or folder with that name already exists")
	case helper.CodeNotEmpty:
		return api.Err(fiber.StatusConflict, "not_empty", "the folder is not empty")
	case helper.CodeTooLarge, helper.CodeBadRequest:
		return errTooLarge
	case helper.CodeBinary:
		return api.Err(fiber.StatusUnsupportedMediaType, "binary", "this is not a text file")
	case helper.CodePathEscape:
		return api.Err(fiber.StatusUnprocessableEntity, "path_escape", "the path leaves the site directory")
	case helper.CodeInvalidArgs:
		return api.Err(fiber.StatusUnprocessableEntity, "invalid_target", "that is not possible for this path")
	}
	return helperErr(err)
}
