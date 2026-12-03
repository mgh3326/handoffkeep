package api

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/mgh3326/handoffkeep/internal/mysqlurl"
	"github.com/mgh3326/handoffkeep/internal/telemetry"
)

// A failure that says the store cannot be reached or used answers 503
// store_unavailable, and the one log line names the same code and the route.
// A MySQL error the store did not map to a sentinel is a server failure (500);
// the data and constraint numbers stay client errors (400).
func TestStoreFailureAnswers(t *testing.T) {
	refused := refusedPGConnectError(t)
	for _, tc := range []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"x509 unknown authority", x509.UnknownAuthorityError{}, http.StatusServiceUnavailable, "store_unavailable"},
		{"x509 certificate invalid", x509.CertificateInvalidError{Reason: x509.Expired}, http.StatusServiceUnavailable, "store_unavailable"},
		{"x509 hostname", x509.HostnameError{Certificate: &x509.Certificate{}, Host: "mysql.test"}, http.StatusServiceUnavailable, "store_unavailable"},
		{"tls verification", &tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}, http.StatusServiceUnavailable, "store_unavailable"},
		{"pinned CA refusal", fmt.Errorf("open store: %w", &mysqlurl.PinError{Err: errors.New("mysql server certificate is not for mysql.test")}), http.StatusServiceUnavailable, "store_unavailable"},
		{"driver bad conn", driver.ErrBadConn, http.StatusServiceUnavailable, "store_unavailable"},
		{"mysql invalid conn", mysql.ErrInvalidConn, http.StatusServiceUnavailable, "store_unavailable"},
		{"sql conn done", sql.ErrConnDone, http.StatusServiceUnavailable, "store_unavailable"},
		{"postgres connect", refused, http.StatusServiceUnavailable, "store_unavailable"},
		{"postgres connection class", &pgconn.PgError{Code: "08006"}, http.StatusServiceUnavailable, "store_unavailable"},
		{"mysql access denied", &mysql.MySQLError{Number: 1045}, http.StatusServiceUnavailable, "store_unavailable"},
		{"mysql too many connections", &mysql.MySQLError{Number: 1040}, http.StatusServiceUnavailable, "store_unavailable"},
		{"mysql server lost", &mysql.MySQLError{Number: 2013}, http.StatusServiceUnavailable, "store_unavailable"},
		{"dial failure", &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}, http.StatusServiceUnavailable, "store_unavailable"},
		{"mysql unmapped 1146", &mysql.MySQLError{Number: 1146}, http.StatusInternalServerError, "internal_error"},
		{"mysql deadlock 1213 is rolled back and retryable", &mysql.MySQLError{Number: 1213}, http.StatusServiceUnavailable, "store_retryable"},
		{"mysql lock wait 1205 is rolled back and retryable", &mysql.MySQLError{Number: 1205}, http.StatusServiceUnavailable, "store_retryable"},
		{"mysql bad null 1048", &mysql.MySQLError{Number: 1048}, http.StatusBadRequest, "invalid_context"},
		{"mysql invalid json 3140", &mysql.MySQLError{Number: 3140}, http.StatusBadRequest, "invalid_context"},
		{"mysql access to db 1044", &mysql.MySQLError{Number: 1044}, http.StatusServiceUnavailable, "store_unavailable"},
		{"mysql host blocked 1129", &mysql.MySQLError{Number: 1129}, http.StatusServiceUnavailable, "store_unavailable"},
		{"mysql secure transport 3159", &mysql.MySQLError{Number: 3159}, http.StatusServiceUnavailable, "store_unavailable"},
		{"mysql duplicate key 1022", &mysql.MySQLError{Number: 1022}, http.StatusBadRequest, "invalid_context"},
		{"mysql division by zero 1365 is a server fault", &mysql.MySQLError{Number: 1365}, http.StatusInternalServerError, "internal_error"},
		{"mysql no default for field 1364 is a server fault", &mysql.MySQLError{Number: 1364}, http.StatusInternalServerError, "internal_error"},
		{"network read failure", &net.OpError{Op: "read", Net: "tcp", Err: errors.New("connection reset")}, http.StatusServiceUnavailable, "store_unavailable"},
		{"mysql data too long 1406", &mysql.MySQLError{Number: 1406}, http.StatusBadRequest, "invalid_context"},
		{"mysql duplicate 1062", &mysql.MySQLError{Number: 1062}, http.StatusBadRequest, "invalid_context"},
		{"mysql check 3819", &mysql.MySQLError{Number: 3819}, http.StatusBadRequest, "invalid_context"},
		{"plain validation", errors.New("invalid bench rep"), http.StatusBadRequest, "invalid_context"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			log.SetOutput(&logs)
			t.Cleanup(func() { log.SetOutput(os.Stderr) })
			mux := http.NewServeMux()
			mux.HandleFunc("GET /v1/probe", func(w http.ResponseWriter, r *http.Request) {
				appErr(w, r, tc.err)
			})
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/probe", nil))
			if w.Code != tc.status {
				t.Fatalf("status=%d want %d body=%s", w.Code, tc.status, w.Body.String())
			}
			var body map[string]string
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body["error"] != tc.code {
				t.Fatalf("error=%q want %q", body["error"], tc.code)
			}
			if tc.status == http.StatusBadRequest {
				if strings.Contains(logs.String(), "api.internal_error") {
					t.Fatalf("a client error was logged as internal: %q", logs.String())
				}
				return
			}
			line := logs.String()
			if strings.Count(line, "api.internal_error ") != 1 {
				t.Fatalf("want one api.internal_error line, got %q", line)
			}
			for _, want := range []string{"code=" + tc.code + " ", `route="GET /v1/probe"`} {
				if !strings.Contains(line, want) {
					t.Fatalf("log line %q lacks %q", line, want)
				}
			}
		})
	}
}

// A 503 store_unavailable carries the request_id, as a 500 does.
func TestStoreUnavailableCarriesRequestID(t *testing.T) {
	t.Setenv("HANDOFFKEEP_SENTRY_DSN", "")
	monitor, err := telemetry.FromEnv("test-revision")
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		appErr(w, r, &mysql.MySQLError{Number: 1045})
	})
	w := httptest.NewRecorder()
	monitor.Handler(mux).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/tasks/7", nil))
	id := w.Header().Get("X-Request-ID")
	var body map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"error": "store_unavailable", "request_id": id}
	if w.Code != http.StatusServiceUnavailable || id == "" || !reflect.DeepEqual(body, want) {
		t.Fatalf("status=%d header=%q body=%v", w.Code, id, body)
	}
	if !strings.Contains(logs.String(), "request_id="+id+" ") {
		t.Fatalf("log line %q lacks request_id=%s", logs.String(), id)
	}
}

// The pinned CA's refusal of a real TLS handshake answers 503. The config comes
// from mysqlurl.Parse, as the store opens it; the leaf is signed by another CA
// and so is refused by the pin, through the real verify function.
func TestPinnedCARefusalAnswersStoreUnavailable(t *testing.T) {
	pinnedCA := newTestCA(t, "pinned-ca")
	otherCA := newTestCA(t, "other-ca")
	leaf := newTestLeaf(t, otherCA, "mysql.test")

	t.Setenv("HANDOFFKEEP_MYSQL_CA_PEM", pinnedCA.pem)
	t.Setenv("HANDOFFKEEP_MYSQL_SERVER_NAME", "mysql.test")
	cfg, err := mysqlurl.Parse("mysql://u:p@127.0.0.1:3306/db")
	if err != nil {
		t.Fatal(err)
	}
	dsn, err := mysql.ParseDSN(cfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	if dsn.TLS == nil {
		t.Fatal("driver resolved no pinned TLS config")
	}
	handshakeErr := serveAndDial(t, leaf, dsn.TLS)
	var pin *mysqlurl.PinError
	if !errors.As(handshakeErr, &pin) {
		t.Fatalf("handshake error %v is not a mysqlurl.PinError", handshakeErr)
	}
	var unknown x509.UnknownAuthorityError
	if !errors.As(handshakeErr, &unknown) {
		t.Fatalf("pin refusal %v does not wrap the x509 error", handshakeErr)
	}
	w := httptest.NewRecorder()
	appErr(w, httptest.NewRequest(http.MethodGet, "/v1/tasks/1", nil), fmt.Errorf("open: %w", handshakeErr))
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), `"error":"store_unavailable"`) {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}

// A system-roots refusal (no pin configured) is the same class: the TLS
// handshake fails verification and the store is unavailable.
func TestSystemRootsRefusalAnswersStoreUnavailable(t *testing.T) {
	leaf := newTestLeaf(t, newTestCA(t, "unknown-ca"), "mysql.test")
	handshakeErr := serveAndDial(t, leaf, &tls.Config{ServerName: "mysql.test", MinVersion: tls.VersionTLS12})
	w := httptest.NewRecorder()
	appErr(w, httptest.NewRequest(http.MethodGet, "/v1/tasks/1", nil), handshakeErr)
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), `"error":"store_unavailable"`) {
		t.Fatalf("status=%d body=%s err=%v", w.Code, w.Body.String(), handshakeErr)
	}
}

// refusedPGConnectError returns the error pgconn gives for a dial to a closed
// local port. No server runs there; the refusal is immediate.
func refusedPGConnectError(t *testing.T) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := pgconn.Connect(ctx, "postgres://u:p@127.0.0.1:1/db?sslmode=disable&connect_timeout=1")
	if err == nil {
		_ = conn.Close(ctx)
		t.Fatal("connect to a closed port succeeded")
	}
	var connect *pgconn.ConnectError
	if !errors.As(err, &connect) {
		t.Fatalf("connect error %T is not a *pgconn.ConnectError: %v", err, err)
	}
	return err
}

// serveAndDial serves leaf on a local TLS listener and dials it with cfg; it
// returns the client's handshake error.
func serveAndDial(t *testing.T, leaf tls.Certificate, cfg *tls.Config) error {
	t.Helper()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{leaf}, MinVersion: tls.VersionTLS12})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.(*tls.Conn).Handshake()
	}()
	conn, err := tls.Dial("tcp", ln.Addr().String(), cfg)
	if err == nil {
		_ = conn.Close()
		t.Fatal("handshake succeeded; the refusal did not happen")
	}
	return err
}

type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pem  string
}

func newTestCA(t *testing.T, cn string) testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(time.Now().UnixNano()),
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return testCA{cert: cert, key: key, pem: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))}
}

func newTestLeaf(t *testing.T, ca testCA, dnsName string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano() + 1),
		Subject:      pkix.Name{CommonName: dnsName},
		DNSNames:     []string{dnsName},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}
