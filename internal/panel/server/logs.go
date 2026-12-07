package server

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"time"

	"github.com/gofiber/fiber/v3"

	"meow/internal/panel/api"
	"meow/internal/panel/helper"
)

const defaultLogLines = 200

// logs serves allowlisted log files. Clients only ever send opaque ids; the
// helper maps them to files and does every read.
type logs struct {
	h         Helper
	poll      time.Duration // follow poll interval
	heartbeat time.Duration // SSE comment interval while idle
	maxStream time.Duration // follow ends after this long; the client reconnects
}

// Stream timings; tests shorten them.
var logPoll, logHeartbeat, logMaxStream = time.Second, 15 * time.Second, time.Hour

func newLogs(h Helper) *logs {
	return &logs{h: h, poll: logPoll, heartbeat: logHeartbeat, maxStream: logMaxStream}
}

func (l *logs) list(c fiber.Ctx) error {
	ctx, cancel := context.WithTimeout(c.Context(), helperTimeout)
	defer cancel()
	var res helper.LogListResult
	if err := l.h.Call(ctx, helper.ActionLogList, struct{}{}, &res); err != nil {
		return logErr(err)
	}
	return api.OK(c, res.Logs)
}

// logID rejects ids the helper could never have issued.
func logID(c fiber.Ctx) (string, error) {
	id := c.Params("id")
	if !helper.LogIDRe.MatchString(id) {
		return "", api.Err(fiber.StatusNotFound, "not_found", "log not found")
	}
	return id, nil
}

func (l *logs) tail(c fiber.Ctx) error {
	id, err := logID(c)
	if err != nil {
		return err
	}
	lines := defaultLogLines
	if v := c.Query("lines"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return queryErr("lines", "must be a positive integer")
		}
		lines = min(n, helper.MaxTailLines)
	}
	q := c.Query("q")
	if len(q) > helper.MaxQueryLen {
		return queryErr("q", fmt.Sprintf("must be at most %d characters", helper.MaxQueryLen))
	}
	ctx, cancel := context.WithTimeout(c.Context(), helperTimeout)
	defer cancel()
	var res helper.LogTailResult
	if err := l.h.Call(ctx, helper.ActionLogTail, helper.LogTailArgs{ID: id, Lines: lines, Q: q}, &res); err != nil {
		return logErr(err)
	}
	return api.OK(c, fiber.Map{"lines": res.Lines})
}

func queryErr(field, msg string) error {
	return &api.Error{Status: fiber.StatusUnprocessableEntity, Code: "validation_failed", Message: "validation failed",
		Fields: []api.FieldError{{Field: field, Message: msg}}}
}

// stream follows a log over SSE: it sends the new lines (JSON string array) as
// "lines" events, a ": ping" comment as heartbeat, and ends when the client
// goes away, maxStream elapses or the helper fails.
func (l *logs) stream(c fiber.Ctx) error {
	id, err := logID(c)
	if err != nil {
		return err
	}
	q := c.Query("q")
	if len(q) > helper.MaxQueryLen {
		return queryErr("q", fmt.Sprintf("must be at most %d characters", helper.MaxQueryLen))
	}
	call := func(ctx context.Context, a helper.LogTailArgs) (helper.LogTailResult, error) {
		var res helper.LogTailResult
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		a.ID, a.Q = id, q
		return res, l.h.Call(cctx, helper.ActionLogTail, a, &res)
	}
	// Validate before switching to a stream so errors use the normal envelope.
	first, err := call(c.Context(), helper.LogTailArgs{Lines: 1})
	if err != nil {
		return logErr(err)
	}
	c.Set(fiber.HeaderContentType, "text/event-stream")
	c.Set(fiber.HeaderCacheControl, "no-cache, no-transform")
	c.Set("X-Accel-Buffering", "no")
	return c.SendStreamWriter(func(w *bufio.Writer) {
		ctx, cancel := context.WithTimeout(context.Background(), l.maxStream)
		defer cancel()
		send := func(event string, v any) bool {
			b, _ := json.Marshal(v)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
			return w.Flush() == nil
		}
		if !send("ready", fiber.Map{}) {
			return
		}
		offset := first.Offset
		poll, beat := time.NewTicker(l.poll), time.NewTicker(l.heartbeat)
		defer poll.Stop()
		defer beat.Stop()
		for {
			select {
			case <-ctx.Done():
				send("end", fiber.Map{})
				return
			case <-beat.C:
				if _, err := w.WriteString(": ping\n\n"); err != nil || w.Flush() != nil {
					return
				}
			case <-poll.C:
				res, err := call(ctx, helper.LogTailArgs{Follow: true, From: offset, Lines: helper.MaxTailLines})
				if err != nil {
					if ctx.Err() == nil {
						log.Printf("logs: follow %s: %v", id, err)
						send("fail", fiber.Map{"message": "the log can no longer be read"})
					}
					return
				}
				offset = res.Offset
				if len(res.Lines) > 0 && !send("lines", res.Lines) {
					return
				}
			}
		}
	})
}

func logErr(err error) error {
	var he *helper.Error
	if errors.As(err, &he) {
		switch he.Code {
		case helper.CodeNotFound:
			return api.Err(fiber.StatusNotFound, "not_found", "log not found")
		case helper.CodeInvalidArgs:
			return api.Err(fiber.StatusUnprocessableEntity, "helper_rejected", "the helper rejected the request")
		case helper.CodePathEscape, helper.CodeIO:
			log.Printf("logs: helper: %v", he)
			return api.Err(fiber.StatusUnprocessableEntity, "log_unreadable", "the log file cannot be read")
		}
	}
	return helperErr(err)
}
