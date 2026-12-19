package testutil

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// GitServerOptions shape a GitServer.
type GitServerOptions struct {
	// Token, when set, is required as basic auth x-access-token:<Token>; any
	// other credential, or none, is answered 401.
	Token string
	// ForbiddenToken, when set, is a password answered 403, as a remote
	// answers a credential it knows but denies.
	ForbiddenToken string
	// Listen is the address to listen on; empty means 127.0.0.1:0.
	Listen string
	// Hosts are DNS names the certificate is valid for besides 127.0.0.1.
	Hosts []string
	// Hang makes every request wait until its client gives up or the server
	// is closed, as a remote that accepts connections and never answers.
	Hang bool
	// DenyAll answers 403 to every request.
	DenyAll bool
}

// A Git is a bare repository served over HTTPS by git http-backend, pushes
// included, behind a certificate of its own.
type Git struct {
	// URL is the repository's URL, https://127.0.0.1:<port>/repo.git.
	URL string
	// CAPEM is the PEM of the CA that signed the server's certificate, for a
	// client to trust.
	CAPEM []byte
	// Dir is the bare repository on disk. It starts empty, with HEAD naming
	// refs/heads/main; a test fills it by pushing or fetching into it.
	Dir string

	srv       *httptest.Server
	requests  atomic.Int64
	stop      chan struct{}
	closeOnce sync.Once
}

// GitServer starts a Git that stops with the test. It skips the test when git
// is not on PATH.
func GitServer(t testing.TB, o GitServerOptions) *Git {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not on PATH")
	}
	root := t.TempDir()
	g := &Git{Dir: filepath.Join(root, "repo.git"), stop: make(chan struct{})}
	for _, args := range [][]string{
		{"init", "-q", "--bare", g.Dir},
		{"--git-dir", g.Dir, "symbolic-ref", "HEAD", "refs/heads/main"},
		{"--git-dir", g.Dir, "config", "http.receivepack", "true"},
	} {
		if out, err := exec.Command(git, args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	backend := &cgi.Handler{
		Path:       git,
		Args:       []string{"http-backend"},
		Env:        []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"},
		InheritEnv: []string{"PATH", "HOME", "XDG_CONFIG_HOME", "GIT_CONFIG_GLOBAL", "GIT_CONFIG_NOSYSTEM"},
	}
	cert, caPEM := serverCertificate(t, o.Hosts)
	addr := o.Listen
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	l, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("listening on %s: %v", addr, err)
	}
	g.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.requests.Add(1)
		switch {
		case o.Hang:
			select {
			case <-r.Context().Done():
			case <-g.stop:
			}
			return
		case o.DenyAll:
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		case o.Token != "":
			user, pass, ok := r.BasicAuth()
			if ok && o.ForbiddenToken != "" && pass == o.ForbiddenToken {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			if !ok || user != "x-access-token" || pass != o.Token {
				w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
		}
		backend.ServeHTTP(w, r)
	}))
	_ = g.srv.Listener.Close()
	g.srv.Listener = l
	g.srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	g.srv.StartTLS()
	t.Cleanup(g.Close)
	g.URL = g.srv.URL + "/repo.git"
	g.CAPEM = caPEM
	return g
}

// Requests is how many requests the server has received.
func (g *Git) Requests() int64 { return g.requests.Load() }

// Close stops the server, so its URL refuses connections. It is safe to call
// more than once.
func (g *Git) Close() {
	g.closeOnce.Do(func() {
		close(g.stop)
		g.srv.Close()
	})
}

// serverCertificate is a certificate for 127.0.0.1 and hosts, signed by a CA
// made for it, and that CA's PEM.
func serverCertificate(t testing.TB, hosts []string) (tls.Certificate, []byte) {
	t.Helper()
	now := time.Now()
	caKey := newKey(t)
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "testutil git server CA"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	key := newKey(t)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
		DNSNames:     hosts,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key},
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
}

func newKey(t testing.TB) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}
