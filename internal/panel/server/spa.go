package server

import (
	"io/fs"
	"path"
	"strings"

	"github.com/gofiber/fiber/v3"
)

// spa serves the embedded SvelteKit build; unknown non-/api paths fall back to index.html for client routing.
func spa(fsys fs.FS) fiber.Handler {
	return func(c fiber.Ctx) error {
		p := c.Path()
		if p == "/api" || strings.HasPrefix(p, "/api/") || (c.Method() != fiber.MethodGet && c.Method() != fiber.MethodHead) {
			return fiber.ErrNotFound
		}
		name := strings.TrimPrefix(path.Clean(p), "/")
		if st, err := fs.Stat(fsys, name); err != nil || st.IsDir() {
			name = "index.html"
		}
		b, err := fs.ReadFile(fsys, name)
		if err != nil {
			return fiber.ErrNotFound
		}
		if strings.HasPrefix(name, "_app/immutable/") {
			c.Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		c.Type(path.Ext(name))
		return c.Send(b)
	}
}
