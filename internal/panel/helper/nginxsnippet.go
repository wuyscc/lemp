package helper

import (
	"context"
	"encoding/json"
	"errors"
	"path"
	"path/filepath"
	"strings"

	"meow/internal/core/stack/nginx/snippets"
	"meow/internal/core/stack/site"
	"meow/internal/core/txn"
	"meow/internal/panel/helper/rpc"
)

// snippetTestFile is the throwaway vhost that stages a snippet that no live
// vhost includes yet (never written for real).
const snippetTestFile = "zz-meow-snippet-test.conf"

// snippetPath is the absolute path a vhost includes for a conf.d-relative name.
func (s *Server) snippetPath(rel string) string { return path.Join(s.cfg.NginxDir, rel) }

// snippetIncludes returns the include paths of the named snippets: the
// server-block files and the http-level ones.
func (s *Server) snippetIncludes(domain string, names []string) (server, http []string) {
	for _, n := range names {
		server = append(server, s.snippetPath(snippets.ServerFile(domain, n)))
		if sn, ok := snippets.Lookup(n); ok && sn.HTTP {
			http = append(http, s.snippetPath(snippets.HTTPFile(domain, n)))
		}
	}
	return
}

func (s *Server) nginxSnippetList(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.NginxSnippetListArgs](raw)
	if err != nil {
		return nil, err
	}
	if a.Domain != "" && !rpc.ValidDomain(a.Domain) {
		return nil, errf(rpc.CodeInvalidArgs, "invalid domain")
	}
	out := rpc.NginxSnippetListResult{Snippets: []rpc.NginxSnippetInfo{}}
	for _, sn := range snippets.Catalogue() {
		if sn.Vars == nil {
			sn.Vars = []snippets.Var{} // "vars": [] on the wire, never null
		}
		info := rpc.NginxSnippetInfo{Snippet: sn}
		if a.Domain != "" {
			conf, err := s.vhosts().ReadRel(snippets.ServerFile(a.Domain, sn.Name))
			info.Applied = err == nil && snippets.Owned(conf)
		}
		out.Snippets = append(out.Snippets, info)
	}
	return out, nil
}

// snippetPlan is a validated, rendered request.
type snippetPlan struct {
	r     snippets.Rendered
	files []rpc.NginxSnippetFile
}

func (s *Server) planSnippet(a rpc.NginxSnippetArgs) (*snippetPlan, error) {
	if !rpc.ValidDomain(a.Domain) {
		return nil, errf(rpc.CodeInvalidArgs, "invalid domain")
	}
	if _, ok := snippets.Lookup(a.Name); !ok {
		return nil, errf(rpc.CodeInvalidArgs, "unknown snippet")
	}
	r, err := snippets.Render(a.Name, a.Domain, a.Vars)
	if err != nil {
		return nil, errf(rpc.CodeInvalidArgs, err.Error())
	}
	p := &snippetPlan{r: r, files: []rpc.NginxSnippetFile{{Name: snippets.ServerFile(a.Domain, a.Name), Content: r.Server}}}
	if r.HTTP != "" {
		p.files = append(p.files, rpc.NginxSnippetFile{Name: snippets.HTTPFile(a.Domain, a.Name), Content: r.HTTP})
	}
	return p, nil
}

// checkOwned refuses to touch an existing file that is not the snippet's own
// (a hand edit that dropped the header) unless reset.
func (s *Server) checkOwned(names []string, reset bool) error {
	for _, n := range names {
		conf, err := s.vhosts().ReadRel(n)
		switch {
		case errors.Is(err, site.ErrNotRegular):
			return errf(rpc.CodePathEscape, "not a regular file")
		case err != nil:
			return errf(rpc.CodeIO, err.Error())
		case conf != "" && !snippets.Owned(conf) && !reset:
			return errf(rpc.CodeConflict, n+" was changed by hand; reset it to let the panel manage it again")
		}
	}
	return nil
}

// stageSnippet runs nginx -t with the plan's files in place. When no live
// vhost includes the snippet yet, a throwaway server block does.
func (s *Server) stageSnippet(ctx context.Context, a rpc.NginxSnippetArgs, p *snippetPlan) (string, error) {
	files := map[string]string{}
	for _, f := range p.files {
		files[f.Name] = f.Content
	}
	vhost, err := s.readVhost(a.Domain)
	if err != nil {
		return "", err
	}
	if !strings.Contains(vhost, s.snippetPath(p.files[0].Name)) {
		var b strings.Builder
		for _, f := range p.files[1:] {
			b.WriteString("include " + s.snippetPath(f.Name) + ";\n")
		}
		b.WriteString("server {\n    listen 80;\n    server_name meow-snippet-test.invalid;\n    include " + s.snippetPath(p.files[0].Name) + ";\n}\n")
		files[snippetTestFile] = b.String()
	}
	return s.stage(ctx, files)
}

func (s *Server) nginxSnippetPreview(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.NginxSnippetArgs](raw)
	if err != nil {
		return nil, err
	}
	p, err := s.planSnippet(a)
	if err != nil {
		return nil, err
	}
	out, err := s.stageSnippet(ctx, a, p)
	if err != nil {
		return nil, err
	}
	return rpc.NginxSnippetResult{Files: p.files, Vars: p.r.Vars, Output: out}, nil
}

func (s *Server) nginxSnippetApply(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.NginxSnippetArgs](raw)
	if err != nil {
		return nil, err
	}
	p, err := s.planSnippet(a)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(p.files))
	for i, f := range p.files {
		names[i] = f.Name
	}
	if err := s.checkOwned(names, a.Reset); err != nil {
		return nil, err
	}
	out, err := s.stageSnippet(ctx, a, p)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(s.cfg.NginxDir, snippetsDir)
	if err := s.ensureSnippetsDir(dir); err != nil {
		return nil, err
	}
	var steps []txn.Step
	for _, f := range p.files {
		steps = append(steps, s.put(dir, path.Base(f.Name), f.Content, 0o644, -1))
	}
	if err := s.transact(ctx, steps, "nginx"); err != nil {
		return nil, err
	}
	return rpc.NginxSnippetResult{Files: p.files, Vars: p.r.Vars, Output: out}, nil
}

func (s *Server) nginxSnippetRemove(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.NginxSnippetArgs](raw)
	if err != nil {
		return nil, err
	}
	if !rpc.ValidDomain(a.Domain) {
		return nil, errf(rpc.CodeInvalidArgs, "invalid domain")
	}
	sn, ok := snippets.Lookup(a.Name)
	if !ok {
		return nil, errf(rpc.CodeInvalidArgs, "unknown snippet")
	}
	names := []string{snippets.ServerFile(a.Domain, a.Name)}
	if sn.HTTP {
		names = append(names, snippets.HTTPFile(a.Domain, a.Name))
	}
	if err := s.checkOwned(names, a.Reset); err != nil {
		return nil, err
	}
	dir := filepath.Join(s.cfg.NginxDir, snippetsDir)
	var steps []txn.Step
	for _, n := range names {
		steps = append(steps, s.remove(dir, path.Base(n)))
	}
	return struct{}{}, s.transact(ctx, steps, "nginx")
}
