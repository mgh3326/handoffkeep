package ui

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/mgh3326/handoffkeep/internal/api"
	"github.com/mgh3326/handoffkeep/internal/cfaccess"
	"github.com/mgh3326/handoffkeep/internal/store"
)

type serveHTTPFixture struct {
	handler *Handler
	token   string
}

func newServeHTTPFixture(t *testing.T) serveHTTPFixture {
	t.Helper()
	private, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	key := "ui-redirect-test"
	certs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kid": key, "kty": "RSA",
			"n": base64.RawURLEncoding.EncodeToString(private.PublicKey.N.Bytes()),
			"e": "AQAB",
		}}})
	}))
	t.Cleanup(certs.Close)
	verifier, err := cfaccess.New(cfaccess.Config{
		TeamDomain:    "team.example",
		AUD:           "ui-audience",
		AllowedEmails: []string{"operator@example.com"},
		Issuer:        certs.URL,
		CertsURL:      certs.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	handler, err := New(Config{Store: &store.Store{}, Access: verifier})
	if err != nil {
		t.Fatal(err)
	}
	claims := jwt.MapClaims{
		"iss":   certs.URL,
		"aud":   "ui-audience",
		"exp":   time.Now().Add(time.Hour).Unix(),
		"email": "operator@example.com",
	}
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	token.Header["kid"] = key
	raw, err := token.SignedString(private)
	if err != nil {
		t.Fatal(err)
	}
	return serveHTTPFixture{handler: handler, token: raw}
}

func (f serveHTTPFixture) serve(method, target string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	req.Header.Set("Cf-Access-Jwt-Assertion", f.token)
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	return rec
}

func TestServeHTTPRedirectsGetAndHeadTrailingSlash(t *testing.T) {
	fixture := newServeHTTPFixture(t)
	for _, tc := range []struct {
		method, target, want string
	}{
		{http.MethodGet, "/", "/ui"},
		{http.MethodHead, "/", "/ui"},
		{http.MethodGet, "/ui/", "/ui"},
		{http.MethodHead, "/ui/", "/ui"},
		{http.MethodGet, "/ui/?tab=open", "/ui?tab=open"},
		{http.MethodGet, "/ui/work/?project=x", "/ui/work?project=x"},
		{http.MethodGet, "/ui/work//?project=x", "/ui/work/?project=x"},
		{http.MethodGet, "/ui/doc/guide/example/?tab=open", "/ui/doc/guide/example?tab=open"},
		{http.MethodGet, "/ui/work%2F", "/ui/work"},
		{http.MethodGet, "/ui/work%2f", "/ui/work"},
		{http.MethodGet, "/ui/tasks/101%2F?x=1", "/ui/tasks/101?x=1"},
		{http.MethodGet, "/ui/doc/guide%2F%2Fexample/", "/ui/doc/guide%2F%2Fexample"},
		{http.MethodGet, "/ui/work/?", "/ui/work?"},
		{http.MethodGet, "/ui/tasks/101/?x=1", "/ui/tasks/101?x=1"},
	} {
		rec := fixture.serve(tc.method, tc.target)
		if rec.Code != http.StatusFound || rec.Header().Get("Location") != tc.want {
			t.Errorf("%s %s: status=%d location=%q want 302 %q", tc.method, tc.target, rec.Code, rec.Header().Get("Location"), tc.want)
		}
	}
}

func TestServeHTTPEncodedSlashRedirectDoesNotRepeatAndFilesKeepShape(t *testing.T) {
	fixture := newServeHTTPFixture(t)
	rec := fixture.serve(http.MethodGet, "/ui/work%2F")
	if rec.Code != http.StatusFound || rec.Header().Get("Location") == "/ui/work%2F" {
		t.Fatalf("encoded slash: status=%d location=%q", rec.Code, rec.Header().Get("Location"))
	}
	next := fixture.serve(http.MethodGet, rec.Header().Get("Location"))
	if next.Code == http.StatusFound {
		t.Fatalf("canonical target redirected again: status=%d location=%q", next.Code, next.Header().Get("Location"))
	}

	for _, target := range []string{"/ui/work?", "/ui/tasks/101?x=1"} {
		follow := fixture.serve(http.MethodGet, target)
		if follow.Code == http.StatusFound {
			t.Errorf("canonical target %s redirected again: status=%d location=%q", target, follow.Code, follow.Header().Get("Location"))
		}
	}
	docReq := httptest.NewRequest(http.MethodGet, "/ui/doc/guide%2F%2Fexample", nil)
	if loc, ok := redirectLocation(docReq); ok {
		t.Errorf("canonical doc target redirected again: location=%q", loc)
	}

	file := fixture.serve(http.MethodGet, "/ui/files/"+strings.Repeat("a", 64)+"/")
	if file.Code != http.StatusNotFound || file.Header().Get("Location") != "" {
		t.Fatalf("file with trailing slash: status=%d location=%q want 404 without redirect", file.Code, file.Header().Get("Location"))
	}
}

func TestServeHTTPRedirectLeavesOtherMethodsAndApiStaticAlone(t *testing.T) {
	fixture := newServeHTTPFixture(t)
	for _, tc := range []struct {
		method, target string
		want           int
	}{
		{http.MethodPost, "/ui/", http.StatusMethodNotAllowed},
		{http.MethodPost, "/ui/work/", http.StatusMethodNotAllowed},
		{http.MethodGet, "/ui/api/", http.StatusMethodNotAllowed},
		{http.MethodGet, "/ui/api/board/tasks/", http.StatusBadRequest},
		{http.MethodGet, "/ui/static/console/shell.css/", http.StatusOK},
	} {
		rec := fixture.serve(tc.method, tc.target)
		if rec.Code != tc.want || rec.Header().Get("Location") != "" {
			t.Errorf("%s %s: status=%d location=%q want %d and no redirect", tc.method, tc.target, rec.Code, rec.Header().Get("Location"), tc.want)
		}
	}
}

func TestServeHTTPRootMountedThroughAPIServer(t *testing.T) {
	fixture := newServeHTTPFixture(t)
	server := api.Server{UI: fixture.handler}.Handler()
	req := httptest.NewRequest(http.MethodGet, "/?tab=open", nil)
	req.Header.Set("Cf-Access-Jwt-Assertion", fixture.token)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/ui?tab=open" {
		t.Fatalf("status=%d location=%q want 302 /ui?tab=open", rec.Code, rec.Header().Get("Location"))
	}
}
