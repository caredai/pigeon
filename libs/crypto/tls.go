package crypto

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"
)

// ServerTLS serves TLS from certificate files, optionally verifying client
// certificates against a CA bundle (mTLS). The files are checked for
// changes at most every CheckInterval, on a handshake, and reloaded when
// their modification time or size changed, so rotated certificates (for
// example a renewed Kubernetes Secret) take effect without a restart. A
// reload that fails keeps the previous files in use and reports the error
// to OnReloadError.
type ServerTLS struct {
	CertFile, KeyFile string
	// ClientCAFile, if set, is a PEM bundle of the CAs client
	// certificates must chain to.
	ClientCAFile string
	// ClientAuth applies with ClientCAFile: tls.RequireAndVerifyClientCert
	// or tls.VerifyClientCertIfGiven.
	ClientAuth tls.ClientAuthType
	// CheckInterval defaults to DefaultTLSCheckInterval.
	CheckInterval time.Duration
	OnReloadError func(error)
	// Now defaults to time.Now.
	Now func() time.Time

	mu        sync.Mutex
	current   *tls.Config
	stamps    []fileStamp
	lastCheck time.Time
}

// DefaultTLSCheckInterval is how often ServerTLS looks for new files.
const DefaultTLSCheckInterval = 10 * time.Second

type fileStamp struct {
	mod  time.Time
	size int64
}

func (s *ServerTLS) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *ServerTLS) files() []string {
	f := []string{s.CertFile, s.KeyFile}
	if s.ClientCAFile != "" {
		f = append(f, s.ClientCAFile)
	}
	return f
}

func (s *ServerTLS) stat() ([]fileStamp, error) {
	var out []fileStamp
	for _, f := range s.files() {
		fi, err := os.Stat(f)
		if err != nil {
			return nil, err
		}
		out = append(out, fileStamp{fi.ModTime(), fi.Size()})
	}
	return out, nil
}

func (s *ServerTLS) load() (*tls.Config, error) {
	cert, err := tls.LoadX509KeyPair(s.CertFile, s.KeyFile)
	if err != nil {
		return nil, fmt.Errorf("crypto: TLS certificate: %w", err)
	}
	cfg := &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{cert},
		NextProtos:   []string{"h2", "http/1.1"},
	}
	if s.ClientCAFile != "" {
		pem, err := os.ReadFile(s.ClientCAFile)
		if err != nil {
			return nil, fmt.Errorf("crypto: client CA: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("crypto: client CA %s holds no PEM certificate", s.ClientCAFile)
		}
		cfg.ClientCAs = pool
		cfg.ClientAuth = s.ClientAuth
		if cfg.ClientAuth == tls.NoClientCert {
			cfg.ClientAuth = tls.RequireAndVerifyClientCert
		}
		if cfg.ClientAuth != tls.RequireAndVerifyClientCert && cfg.ClientAuth != tls.VerifyClientCertIfGiven {
			return nil, errors.New("crypto: client auth must require or verify client certificates")
		}
	}
	return cfg, nil
}

// Config loads the files and returns the server's tls.Config. Its
// GetConfigForClient picks up changed files.
func (s *ServerTLS) Config() (*tls.Config, error) {
	stamps, err := s.stat()
	if err != nil {
		return nil, fmt.Errorf("crypto: TLS files: %w", err)
	}
	cfg, err := s.load()
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.current, s.stamps, s.lastCheck = cfg, stamps, s.now()
	s.mu.Unlock()
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		NextProtos: []string{"h2", "http/1.1"},
		GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
			return s.config(), nil
		},
	}, nil
}

// config returns the current configuration, reloading changed files.
func (s *ServerTLS) config() *tls.Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if now.Sub(s.lastCheck) < cmpOr(s.CheckInterval, DefaultTLSCheckInterval) {
		return s.current
	}
	s.lastCheck = now
	stamps, err := s.stat()
	if err == nil && equalStamps(stamps, s.stamps) {
		return s.current
	}
	var cfg *tls.Config
	if err == nil {
		cfg, err = s.load()
	}
	if err != nil {
		if s.OnReloadError != nil {
			s.OnReloadError(err)
		}
		return s.current
	}
	s.current, s.stamps = cfg, stamps
	return cfg
}

func equalStamps(a, b []fileStamp) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !a[i].mod.Equal(b[i].mod) || a[i].size != b[i].size {
			return false
		}
	}
	return true
}
