package server

import (
	"testing"

	"meow/internal/panel/helper/rpc"
)

const busyHolder = `site example.com is being changed by "meow site add example.com" (pid 42, running 3s)`

func TestBusyHelperErrorsNameTheHolder(t *testing.T) {
	se := newSiteEnv(t)
	id := se.siteWithID(t)
	for _, c := range []struct {
		helperMsg, want string
	}{
		{busyHolder, busyHolder},
		{"", "another change is still running; try again shortly"},
	} {
		se.h.fail[rpc.ActionSiteServing] = &rpc.Error{Code: rpc.CodeBusy, Message: c.helperMsg}
		upd := site("example.com")
		upd["root"] = "web"
		code, out := se.req(t, "PUT", "/api/v1/sites/"+id, upd)
		if got, msg, _ := errOf(out); code != 409 || got != "busy" || msg != c.want {
			t.Fatalf("site save with busy %q: %d %v", c.helperMsg, code, out)
		}
	}
	delete(se.h.fail, rpc.ActionSiteServing)

	for _, c := range []struct {
		helperMsg, want string
	}{
		{busyHolder, busyHolder},
		{"", "another tool is still running; wait for it to finish"},
	} {
		se.h.fail = map[string]error{rpc.ActionToolsRun: &rpc.Error{Code: rpc.CodeBusy, Message: c.helperMsg}}
		code, out := se.req(t, "POST", "/api/v1/tools/wp_install/run", map[string]any{"domain": "wp.example.com"})
		if got, msg, _ := errOf(out); code != 409 || got != "busy" || msg != c.want {
			t.Fatalf("tool run with busy %q: %d %v", c.helperMsg, code, out)
		}
	}
}
