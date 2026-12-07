package server

import (
	_ "embed"

	"github.com/gofiber/fiber/v3"
)

// openapiSpec is the hand-maintained OpenAPI 3.1 document; openapi_test.go
// fails when it drifts from the registered routes.
//
//go:embed openapi.json
var openapiSpec []byte

// openapiJSON serves the spec raw (not enveloped). It sits behind requireAuth like every
// other /api/v1 route: it holds no secrets, but there is no reason to publish the route map.
func openapiJSON(c fiber.Ctx) error {
	c.Set(fiber.HeaderContentType, fiber.MIMEApplicationJSON)
	return c.Send(openapiSpec)
}
