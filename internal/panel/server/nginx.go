package server

import (
	"context"

	"github.com/gofiber/fiber/v3"

	"meow/internal/core/stack/nginx/snippets"
	"meow/internal/panel/api"
	"meow/internal/panel/helper/rpc"
)

// nginxCfg serves the host-wide nginx editor and snippet catalogue (/nginx/*).
type nginxCfg struct {
	h       *rpc.Client
	records *siteRecords
}

// --- files ---

type nginxFileReq struct {
	Name    string `json:"name" validate:"required,nginx_name"`
	Content string `json:"content" validate:"max=1048576"`
}

func (n *nginxCfg) listFiles(c fiber.Ctx) error {
	out, err := callHelper(helperTimeout, nginxErr, n.h.NginxFileList)
	if err != nil {
		return err
	}
	return api.OK(c, out.Files)
}

func (n *nginxCfg) readFile(c fiber.Ctx) error {
	name := c.Query("name")
	if !rpc.ValidNginxName(name) {
		return invalid(api.FieldError{Field: "name", Message: "must be NAME.conf or snippets/NAME.conf"})
	}
	out, err := callHelper(helperTimeout, nginxErr, func(ctx context.Context) (rpc.NginxFileReadResult, error) {
		return n.h.NginxFileRead(ctx, name)
	})
	if err != nil {
		return err
	}
	return api.OK(c, out)
}

// testFile stages the candidate content in a copy of the nginx tree; nothing
// is written. A rejected config is 422 nginx_test_failed with nginx's text.
func (n *nginxCfg) testFile(c fiber.Ctx) error {
	in, err := api.Bind[nginxFileReq](c)
	if err != nil {
		return err
	}
	out, err := callHelper(helperTimeout, nginxErr, func(ctx context.Context) (rpc.NginxFileTestResult, error) {
		return n.h.NginxFileTest(ctx, rpc.NginxFileSaveArgs{Name: in.Name, Content: in.Content})
	})
	if err != nil {
		return err
	}
	return api.OK(c, fiber.Map{"ok": true, "output": out.Output})
}

// saveFile stages, writes, reloads and rolls back on failure under the panel site mutex.
func (n *nginxCfg) saveFile(c fiber.Ctx) error {
	in, err := api.Bind[nginxFileReq](c)
	if err != nil {
		return err
	}
	out, err := mutateSites(n.records, func(ctx context.Context) (*rpc.NginxFileReadResult, error) {
		if err := n.h.NginxFileSave(ctx, rpc.NginxFileSaveArgs{Name: in.Name, Content: in.Content}); err != nil {
			return nil, nginxErr(err)
		}
		res, err := n.h.NginxFileRead(ctx, in.Name)
		if err != nil {
			return nil, nginxErr(err)
		}
		return &res, nil
	})
	if err != nil {
		return err
	}
	return api.OK(c, out)
}

// --- snippet catalogue ---

type snippetReq struct {
	Domain string            `json:"domain" validate:"required,domain"`
	Name   string            `json:"name" validate:"required,snippet_name"`
	Vars   map[string]string `json:"vars" validate:"max=40,dive,keys,max=64,endkeys,max=512"`
}

func (n *nginxCfg) catalogue(c fiber.Ctx) error {
	out, err := callHelper(helperTimeout, nginxErr, func(ctx context.Context) (rpc.NginxSnippetListResult, error) {
		return n.h.NginxSnippetList(ctx, "")
	})
	if err != nil {
		return err
	}
	return api.OK(c, out.Snippets)
}

// previewAny renders a snippet for any domain (the /nginx template picker).
// Nothing is written; nginx's test of the result is part of the answer.
func (n *nginxCfg) previewAny(c fiber.Ctx) error {
	in, err := api.Bind[snippetReq](c)
	if err != nil {
		return err
	}
	if _, ok := snippets.Lookup(in.Name); !ok {
		return invalid(api.FieldError{Field: "name", Message: "is not in the catalogue"})
	}
	out, err := callHelper(helperTimeout, nginxErr, func(ctx context.Context) (rpc.NginxSnippetResult, error) {
		return n.h.NginxSnippetPreview(ctx, rpc.NginxSnippetArgs{Domain: in.Domain, Name: in.Name, Vars: in.Vars})
	})
	if err != nil {
		return err
	}
	return api.OK(c, &out)
}
