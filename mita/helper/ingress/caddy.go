package ingress

import (
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/metacubex/tls"
)

type tlsMaterial struct{ cert, key string }

func caddyCertificate(host string) (tlsMaterial, *tls.Certificate, error) {
	host = strings.ToLower(host)
	if host == "" || !filepath.IsLocal(host) || strings.ContainsAny(host, "/\\") || host == "." {
		return tlsMaterial{}, nil, errors.New("invalid Caddy server name")
	}
	dir := os.Getenv("MITA_CADDY_CERT_DIR")
	if dir == "" {
		dir = "/certs"
	}
	cert, err := os.ReadFile(filepath.Join(dir, host+".crt"))
	if err != nil {
		return tlsMaterial{}, nil, fmt.Errorf("Caddy certificate for %s is unavailable, check CADDY_CERT_DIR", host)
	}
	key, err := os.ReadFile(filepath.Join(dir, host+".key"))
	if err != nil {
		return tlsMaterial{}, nil, fmt.Errorf("Caddy key for %s is unavailable", host)
	}
	pair, err := tls.X509KeyPair(cert, key)
	if err != nil {
		return tlsMaterial{}, nil, errors.New("invalid Caddy certificate and key pair")
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil || leaf.VerifyHostname(host) != nil {
		return tlsMaterial{}, nil, fmt.Errorf("Caddy certificate does not cover %s", host)
	}
	now := time.Now()
	if now.Before(leaf.NotBefore) || !now.Before(leaf.NotAfter) {
		return tlsMaterial{}, nil, errors.New("Caddy certificate is outside its validity period")
	}
	return tlsMaterial{string(cert), string(key)}, &pair, nil
}

func (e *Engine) refreshTLS() error {
	r := e.current
	if r == nil || !r.config.NeedsCertificate() {
		return nil
	}
	cfg := r.config
	material, pair, err := caddyCertificate(cfg.PublicHost)
	if err != nil || material == cfg.TLS {
		return err
	}
	cfg.TLS = material
	if !cfg.NaiveEnabled && !cfg.AnyTLSEnabled {
		if r.hy != nil {
			r.hy.certificate.Store(pair)
		}
		r.config.TLS = material
		return nil
	}
	_, _, err = e.apply(cfg)
	return err
}
