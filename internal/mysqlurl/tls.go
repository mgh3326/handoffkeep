package mysqlurl

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/go-sql-driver/mysql"
)

// The pinned CA is for a MySQL endpoint whose certificate is signed by a
// private CA and carries no SAN, reached by IP. The system roots cannot verify
// it, and tls=skip-verify verifies nothing, so the CA and the expected server
// name come from the environment.
const (
	caPEMEnv      = "HANDOFFKEEP_MYSQL_CA_PEM"
	serverNameEnv = "HANDOFFKEEP_MYSQL_SERVER_NAME"
	// pinnedTLSName is the driver registry key of the pinned config. While the
	// CA is set, a URL tls= value may only be this name or empty.
	pinnedTLSName = "hk-pinned"
)

// pinnedTLS returns the pinned TLS config when HANDOFFKEEP_MYSQL_CA_PEM is set
// and registers it with the driver under pinnedTLSName. It returns nil, nil
// only when the variable is absent. A set but empty or blank value is an error:
// treating it as unset would drop the pin and let the URL's tls= decide.
// Each call registers again; the environment is fixed for the life of a
// process, so every call registers the same config.
func pinnedTLS() (*tls.Config, error) {
	pemText, set := os.LookupEnv(caPEMEnv)
	if !set {
		return nil, nil
	}
	serverName := strings.TrimSpace(os.Getenv(serverNameEnv))
	if serverName == "" {
		return nil, fmt.Errorf("%s is required when %s is set", serverNameEnv, caPEMEnv)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(pemText)) {
		return nil, fmt.Errorf("%s holds no PEM certificate", caPEMEnv)
	}
	cfg := &tls.Config{
		RootCAs:    roots,
		ServerName: serverName,
		MinVersion: tls.VersionTLS12,
		// Go's own check matches names only against SANs and ignores the CN when
		// there are none, so it is off here and verifyPinned does the chain and
		// name checks instead.
		InsecureSkipVerify:    true,
		VerifyPeerCertificate: verifyPinned(roots, serverName),
	}
	if err := mysql.RegisterTLSConfig(pinnedTLSName, cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}

// checkPinnedParams refuses a URL parameter that would let the driver leave the
// pinned TLS config. With allowFallbackToPlaintext on, the driver drops TLS and
// connects in plaintext when the server greeting offers no SSL, which would
// bypass the pin. Only an explicit false is allowed.
func checkPinnedParams(params map[string]string) error {
	v, ok := params["allowFallbackToPlaintext"]
	if !ok {
		return nil
	}
	if on, err := strconv.ParseBool(v); err == nil && !on {
		return nil
	}
	return fmt.Errorf("mysql URL parameter allowFallbackToPlaintext is not allowed while %s is set", caPEMEnv)
}

// PinError is a refusal of the MySQL server by the CA pin: its certificate did
// not chain to HANDOFFKEEP_MYSQL_CA_PEM, did not name HANDOFFKEEP_MYSQL_SERVER_NAME,
// or could not be parsed. Its text is the refusal; Unwrap is the underlying
// error. The API matches it with errors.As and answers store_unavailable.
type PinError struct {
	Err error
}

func (e *PinError) Error() string { return e.Err.Error() }

func (e *PinError) Unwrap() error { return e.Err }

// verifyPinned accepts the server only when its leaf chains to roots and the
// leaf names serverName, by CN or by a DNS SAN, compared case-insensitively.
// VerifyOptions carries no DNSName, so the chain check skips the host name and
// the name rule is the one here.
func verifyPinned(roots *x509.CertPool, serverName string) func([][]byte, [][]*x509.Certificate) error {
	return func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
		if len(rawCerts) == 0 {
			return &PinError{Err: errors.New("mysql server sent no certificate")}
		}
		leaf, err := x509.ParseCertificate(rawCerts[0])
		if err != nil {
			return &PinError{Err: fmt.Errorf("parse mysql server certificate: %w", err)}
		}
		intermediates := x509.NewCertPool()
		for _, raw := range rawCerts[1:] {
			c, err := x509.ParseCertificate(raw)
			if err != nil {
				return &PinError{Err: fmt.Errorf("parse mysql server intermediate certificate: %w", err)}
			}
			intermediates.AddCert(c)
		}
		if _, err := leaf.Verify(x509.VerifyOptions{
			Roots:         roots,
			Intermediates: intermediates,
			KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		}); err != nil {
			return &PinError{Err: fmt.Errorf("mysql server certificate is not signed by %s: %w", caPEMEnv, err)}
		}
		if !leafNameIs(leaf, serverName) {
			return &PinError{Err: fmt.Errorf("mysql server certificate is not for %s", serverNameEnv)}
		}
		return nil
	}
}

// leafNameIs reports whether the leaf's CN or one of its DNS SANs is name.
func leafNameIs(leaf *x509.Certificate, name string) bool {
	if strings.EqualFold(leaf.Subject.CommonName, name) {
		return true
	}
	for _, dns := range leaf.DNSNames {
		if strings.EqualFold(dns, name) {
			return true
		}
	}
	return false
}
