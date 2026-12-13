package server

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"meow/internal/panel/helper/rpc"
)

// Cancelling Serve's ctx (SIGTERM in production) lets an in-flight request
// finish, ends an open log stream and returns well before the drain bound.
func TestServeShutsDownGracefully(t *testing.T) {
	oldP, oldH := logPoll, logHeartbeat
	logPoll, logHeartbeat = time.Hour, time.Hour // the stream stays idle; only shutdown ends it
	defer func() { logPoll, logHeartbeat = oldP, oldH }()
	se := newSiteEnv(t)
	writeLog(t, se, "access.log", "x\n")

	const slowFor = 500 * time.Millisecond
	entered := make(chan struct{})
	se.h.on = func(action string, _ any) (any, bool) {
		if action == rpc.ActionLogList {
			close(entered)
			time.Sleep(slowFor)
			return rpc.LogListResult{}, true
		}
		return nil, false
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	served := make(chan error, 1)
	go func() { served <- Serve(ctx, se.app, ln, 5*time.Second) }()

	client := &http.Client{Transport: &http.Transport{}}
	defer client.CloseIdleConnections()
	get := func(path string) (*http.Response, error) {
		req, err := http.NewRequest("GET", "http://"+ln.Addr().String()+path, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Cookie", "lemp_session="+se.tok)
		return client.Do(req)
	}

	stream, err := get("/api/v1/logs/nginx-access/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Body.Close()
	br := bufio.NewReader(stream.Body)
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("stream ended before ready: %v", err)
		}
		if strings.HasPrefix(line, "event: ready") {
			break
		}
	}

	type result struct {
		code int
		body string
		err  error
	}
	slow := make(chan result, 1)
	go func() {
		res, err := get("/api/v1/logs")
		if err != nil {
			slow <- result{err: err}
			return
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		slow <- result{res.StatusCode, string(b), err}
	}()
	<-entered

	begin := time.Now()
	cancel()
	select {
	case err := <-served:
		if err != nil {
			t.Fatalf("Serve: %v", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("Serve did not return after ctx was cancelled")
	}
	elapsed := time.Since(begin)
	if elapsed > 3*time.Second {
		t.Fatalf("shutdown took %v", elapsed)
	}

	r := <-slow
	if r.err != nil || r.code != 200 {
		t.Fatalf("in-flight request: %d %q (%v)", r.code, r.body, r.err)
	}
	rest, _ := io.ReadAll(br)
	if !strings.Contains(string(rest), "event: end") {
		t.Fatalf("stream did not end with an end event: %q", rest)
	}
	if _, err := net.DialTimeout("tcp", ln.Addr().String(), time.Second); err == nil {
		t.Fatal("listener still accepts after shutdown")
	}
}
