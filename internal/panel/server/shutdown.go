package server

import (
	"context"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/gofiber/fiber/v3"
)

// Serve runs app on ln until ctx ends, then shuts it down gracefully: the
// listener closes, log streams end, and in-flight requests get up to timeout
// to finish. It returns nil once every request has finished, and an error
// when the drain ran out of time or the server failed.
func Serve(ctx context.Context, app *fiber.App, ln net.Listener, timeout time.Duration) error {
	// Fiber hands the drain's result only to the OnPostShutdown hooks. Listener
	// returns after they ran, so reading drainErr afterwards is ordered.
	var mu sync.Mutex
	var drainErr error
	app.Hooks().OnPostShutdown(func(err error) error {
		mu.Lock()
		drainErr = err
		mu.Unlock()
		return nil
	})
	// GracefulContext rather than a ShutdownWithTimeout call: Fiber then also
	// stops a Serve that had not registered its listener when ctx ended.
	if err := app.Listener(ln, fiber.ListenConfig{
		GracefulContext:       ctx,
		ShutdownTimeout:       timeout,
		DisableStartupMessage: true,
	}); err != nil {
		return err
	}
	mu.Lock()
	defer mu.Unlock()
	if drainErr != nil {
		return fmt.Errorf("requests still running after %s: %w", timeout, drainErr)
	}
	return nil
}

// shuttingDown returns a channel closed when app begins to shut down, before
// it waits for in-flight requests, so long-lived responses can end.
func shuttingDown(app *fiber.App) <-chan struct{} {
	c := make(chan struct{})
	var once sync.Once
	app.Hooks().OnPreShutdown(func() error {
		once.Do(func() { close(c) })
		return nil
	})
	return c
}
