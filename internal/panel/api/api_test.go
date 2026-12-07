package api

import (
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
)

type in struct {
	Domain string `json:"domain" validate:"required,fqdn"`
	Name   string `json:"name" validate:"required,min=3"`
}

func app() *fiber.App {
	a := fiber.New(fiber.Config{ErrorHandler: ErrorHandler})
	a.Post("/x", func(c fiber.Ctx) error {
		b, err := Bind[in](c)
		if err != nil {
			return err
		}
		return OK(c, b)
	})
	a.Get("/l", func(c fiber.Ctx) error {
		q, err := ParseList(c, []string{"name"}, []string{"status"}, "-name")
		if err != nil {
			return err
		}
		return List(c, []string{}, q, 45)
	})
	return a
}

func do(t *testing.T, method, url, body string) (int, Envelope) {
	t.Helper()
	req := httptest.NewRequest(method, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	res, err := app().Test(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	var e Envelope
	if err := json.Unmarshal(b, &e); err != nil {
		t.Fatalf("not an envelope: %s", b)
	}
	return res.StatusCode, e
}

func TestBindValidation(t *testing.T) {
	code, e := do(t, "POST", "/x", `{"domain":"nope","name":"a"}`)
	if code != 422 || e.Error == nil || len(e.Error.Fields) != 2 || e.Error.Fields[0].Field != "domain" {
		t.Fatalf("got %d %+v", code, e.Error)
	}
	code, e = do(t, "POST", "/x", `{bad`)
	if code != 400 || e.Error.Code != "bad_json" {
		t.Fatalf("got %d %+v", code, e.Error)
	}
	code, e = do(t, "POST", "/x", `{"domain":"a.example.com","name":"abc"}`)
	if code != 200 || e.Error != nil {
		t.Fatalf("got %d %+v", code, e.Error)
	}
}

func TestListQuery(t *testing.T) {
	code, e := do(t, "GET", "/l?page=2&per_page=10&sort=name", "")
	if code != 200 || e.Meta == nil || *e.Meta != (Meta{2, 10, 45, 5}) {
		t.Fatalf("got %d %+v", code, e.Meta)
	}
	for _, u := range []string{"/l?page=0", "/l?per_page=101", "/l?sort=password"} {
		if code, _ := do(t, "GET", u, ""); code != 422 {
			t.Errorf("%s: got %d", u, code)
		}
	}
}

type nested struct {
	Items []struct {
		Code string `json:"code" validate:"lower3"`
	} `json:"items" validate:"dive"`
}

func TestRegisterAndNestedFieldNames(t *testing.T) {
	Register("lower3", func(s string) bool { return len(s) == 3 && strings.ToLower(s) == s }, "must be 3 lowercase chars")
	a := fiber.New(fiber.Config{ErrorHandler: ErrorHandler})
	a.Post("/n", func(c fiber.Ctx) error {
		if _, err := Bind[nested](c); err != nil {
			return err
		}
		return OK(c, nil)
	})
	req := httptest.NewRequest("POST", "/n", strings.NewReader(`{"items":[{"code":"abc"},{"code":"ABC"}]}`))
	req.Header.Set("Content-Type", "application/json")
	res, _ := a.Test(req)
	b, _ := io.ReadAll(res.Body)
	var e Envelope
	json.Unmarshal(b, &e)
	if res.StatusCode != 422 || len(e.Error.Fields) != 1 || e.Error.Fields[0] != (FieldError{"items[1].code", "must be 3 lowercase chars"}) {
		t.Fatalf("%d %s", res.StatusCode, b)
	}
}

func TestIsolatedValidatorMiddleware(t *testing.T) {
	type isolated struct {
		Code string `json:"code" validate:"only_ok"`
	}
	val := NewValidator()
	val.Register("only_ok", func(s string) bool { return s == "ok" }, "must be ok")
	a := fiber.New(fiber.Config{ErrorHandler: ErrorHandler})
	a.Use(WithValidator(val))
	a.Post("/iso", func(c fiber.Ctx) error {
		if _, err := Bind[isolated](c); err != nil {
			return err
		}
		return OK(c, nil)
	})
	req := httptest.NewRequest("POST", "/iso", strings.NewReader(`{"code":"bad"}`))
	req.Header.Set("Content-Type", "application/json")
	res, _ := a.Test(req)
	b, _ := io.ReadAll(res.Body)
	var e Envelope
	json.Unmarshal(b, &e)
	if res.StatusCode != 422 || len(e.Error.Fields) != 1 || e.Error.Fields[0] != (FieldError{"code", "must be ok"}) {
		t.Fatalf("%d %s", res.StatusCode, b)
	}
}
