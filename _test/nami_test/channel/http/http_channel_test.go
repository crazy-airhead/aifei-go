package http_test

import (
	"io"
	nethttp "net/http"
	"net/http/httptest"
	"testing"

	"github.com/crazy-airhead/aifei-go/nami"
	http "github.com/crazy-airhead/aifei-go/nami/channel/http"
	jsoncoder "github.com/crazy-airhead/aifei-go/nami/coder/json"
)

// newClient builds a Nami client that uses the given channel directly on the
// config (bypassing the global registry), with JSON codec wired in.
func newClient(t *testing.T, ch nami.Channel) *nami.Nami {
	t.Helper()
	cfg := nami.NewConfig()
	cfg.SetChannel(ch)
	cfg.SetEncoder(jsoncoder.NewEncoder())
	cfg.SetDecoder(jsoncoder.NewDecoder())
	return nami.NewWithConfig(cfg)
}

func TestGetSuccess(t *testing.T) {
	srv := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		if r.Method != nethttp.MethodGet {
			t.Errorf("method = %s, want GET", r.Method)
		}
		w.Write([]byte("hello"))
	}))
	defer srv.Close()

	rst, err := newClient(t, http.New()).Action(nami.MethodGet).URL(srv.URL).CallOrThrow(nil, nil, nil)
	if err != nil {
		t.Fatalf("CallOrThrow: %v", err)
	}
	if err := rst.AssertSuccess(); err != nil {
		t.Fatalf("AssertSuccess: %v", err)
	}
	if rst.BodyAsString() != "hello" {
		t.Fatalf("body = %q, want hello", rst.BodyAsString())
	}
}

func TestPostJSONBody(t *testing.T) {
	srv := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		if r.Method != nethttp.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		body, _ := io.ReadAll(r.Body)
		if string(body) != `{"key":"val"}` {
			t.Errorf("body = %q, want {\"key\":\"val\"}", body)
		}
		if r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("Content-Type = %q, want application/json", r.Header.Get("Content-Type"))
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"new"}`))
	}))
	defer srv.Close()

	type payload struct {
		Key string `json:"key"`
	}
	type resp struct {
		ID string `json:"id"`
	}

	var out resp
	err := newClient(t, http.New()).Action(nami.MethodPost).URL(srv.URL).
		CallAndBind(nil, nil, payload{Key: "val"}, &out)
	if err != nil {
		t.Fatalf("CallAndBind: %v", err)
	}
	if out.ID != "new" {
		t.Fatalf("id = %q, want new", out.ID)
	}
}

func TestGetWithQueryAndHeaders(t *testing.T) {
	srv := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		if r.URL.Query().Get("q") != "search" {
			t.Errorf("q = %q, want search", r.URL.Query().Get("q"))
		}
		if r.Header.Get("X-Token") != "s3cr3t" {
			t.Errorf("X-Token = %q, want s3cr3t", r.Header.Get("X-Token"))
		}
		w.Write([]byte("ok"))
	}))
	defer srv.Close()

	rst, err := newClient(t, http.New()).Action(nami.MethodGet).URL(srv.URL).
		CallOrThrow(map[string]string{"X-Token": "s3cr3t"}, map[string]string{"q": "search"}, nil)
	if err != nil {
		t.Fatalf("CallOrThrow: %v", err)
	}
	if rst.BodyAsString() != "ok" {
		t.Fatalf("body = %q, want ok", rst.BodyAsString())
	}
}

func TestPostFormBody(t *testing.T) {
	srv := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		if r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
			t.Errorf("Content-Type = %q", r.Header.Get("Content-Type"))
		}
		body, _ := io.ReadAll(r.Body)
		if string(body) != "name=x" {
			t.Errorf("form body = %q, want name=x", body)
		}
		w.Write([]byte("ok"))
	}))
	defer srv.Close()

	// Force form encoding via Content-Type header.
	rst, err := newClient(t, http.New()).Action(nami.MethodPost).URL(srv.URL).
		CallOrThrow(map[string]string{nami.HeaderContentType: nami.FormURLEncodedValue},
			map[string]string{"name": "x"}, nil)
	if err != nil {
		t.Fatalf("CallOrThrow: %v", err)
	}
	if rst.Code() != nethttp.StatusOK {
		t.Fatalf("status = %d", rst.Code())
	}
}

// form-urlencoded with a body entity: the entity expands into form fields
// (对照 solon 6d51e96f63「form 提交不支持实体」); coexisting args ride the
// query string and never enter the form body.
func TestPostFormEntityBody(t *testing.T) {
	srv := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		if r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
			t.Errorf("Content-Type = %q", r.Header.Get("Content-Type"))
		}
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm: %v", err)
		}
		// PostForm = body only; Form merges the query string in.
		if got := r.PostForm.Get("name"); got != "noear" {
			t.Errorf("form name = %q, want noear", got)
		}
		if got := r.PostForm.Get("age"); got != "18" {
			t.Errorf("form age = %q, want 18", got)
		}
		if len(r.PostForm) != 2 {
			t.Errorf("form fields = %v, want exactly name+age (args must not enter the body)", r.PostForm)
		}
		if got := r.URL.Query().Get("q"); got != "x" {
			t.Errorf("query q = %q, want x (args must ride the query string)", got)
		}
		w.Write([]byte("ok"))
	}))
	defer srv.Close()

	type namiform struct {
		Name string `json:"name"`
		Age  int    `json:"age"`
	}

	rst, err := newClient(t, http.New()).Action(nami.MethodPost).URL(srv.URL).
		CallOrThrow(map[string]string{nami.HeaderContentType: nami.FormURLEncodedValue},
			map[string]string{"q": "x"}, namiform{Name: "noear", Age: 18})
	if err != nil {
		t.Fatalf("CallOrThrow: %v", err)
	}
	if rst.Code() != nethttp.StatusOK {
		t.Fatalf("status = %d", rst.Code())
	}
}

// Map bodies expand directly: nil values are skipped, composite values
// render as their JSON text (ONode.getString() counterpart).
func TestPostFormEntityMapBody(t *testing.T) {
	srv := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm: %v", err)
		}
		if _, ok := r.Form["empty"]; ok {
			t.Errorf("nil value must be skipped, form = %v", r.Form)
		}
		if got := r.Form.Get("tags"); got != `["a","b"]` {
			t.Errorf("form tags = %q, want [\"a\",\"b\"] (JSON text)", got)
		}
		if got := r.Form.Get("flag"); got != "true" {
			t.Errorf("form flag = %q, want true", got)
		}
		w.Write([]byte("ok"))
	}))
	defer srv.Close()

	body := map[string]any{"tags": []string{"a", "b"}, "flag": true, "empty": nil}
	if _, err := newClient(t, http.New()).Action(nami.MethodPost).URL(srv.URL).
		CallOrThrow(map[string]string{nami.HeaderContentType: nami.FormURLEncodedValue}, nil, body); err != nil {
		t.Fatalf("CallOrThrow: %v", err)
	}
}

func TestNon2xx(t *testing.T) {
	srv := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		w.WriteHeader(nethttp.StatusNotFound)
		w.Write([]byte("not found"))
	}))
	defer srv.Close()

	rst, err := newClient(t, http.New()).Action(nami.MethodGet).URL(srv.URL).CallOrThrow(nil, nil, nil)
	if err != nil {
		t.Fatalf("CallOrThrow: %v", err)
	}
	if err := rst.AssertSuccess(); err == nil {
		t.Fatal("expected error for 404")
	}
}

func TestNewWithClient(t *testing.T) {
	custom := &nethttp.Client{}
	ch := http.NewWithClient(custom)
	if ch == nil {
		t.Fatal("channel is nil")
	}
	ch.SetClient(custom) // ensure SetClient does not panic
}

// The package init() registers http and https schemes.
func TestRegistersDefaultSchemes(t *testing.T) {
	if nami.GetChannel("http") == nil {
		t.Fatal("http channel not registered")
	}
	if nami.GetChannel("https") == nil {
		t.Fatal("https channel not registered")
	}
}
