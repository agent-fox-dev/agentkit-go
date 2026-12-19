package testutil

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// get is the status of a smart-HTTP ref advertisement request to g with the
// password pass ("" for no credential), trusting only g's CA.
func get(t *testing.T, g *Git, pass string) int {
	t.Helper()
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(g.CAPEM) {
		t.Fatal("CAPEM holds no certificate")
	}
	c := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
	req, _ := http.NewRequest(http.MethodGet, g.URL+"/info/refs?service=git-upload-pack", nil)
	if pass != "" {
		req.SetBasicAuth("x-access-token", pass)
	}
	res, err := c.Do(req)
	if err != nil {
		return 0
	}
	_ = res.Body.Close()
	return res.StatusCode
}

func TestGitServerServesItsRepositoryBehindItsTokenAndCertificate(t *testing.T) {
	g := GitServer(t, GitServerOptions{Token: "tok", ForbiddenToken: "denied"})
	for pass, want := range map[string]int{"tok": http.StatusOK, "": http.StatusUnauthorized, "wrong": http.StatusUnauthorized, "denied": http.StatusForbidden} {
		if got := get(t, g, pass); got != want {
			t.Errorf("password %q: %d, want %d", pass, got, want)
		}
	}
	if n := g.Requests(); n != 4 {
		t.Errorf("Requests() = %d after four requests", n)
	}

	work := t.TempDir()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, g.CAPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	authed := strings.Replace(g.URL, "https://", "https://x-access-token:tok@", 1)
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=T", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false",
			"-c", "http.sslCAInfo=" + ca, "-c", "init.defaultBranch=main"}, args...)...)
		cmd.Dir = work
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("commit", "-q", "--allow-empty", "-m", "first")
	git("push", "-q", authed, "HEAD:refs/heads/main")
	head := git("rev-parse", "HEAD")
	served, err := exec.Command("git", "--git-dir", g.Dir, "rev-parse", "refs/heads/main").Output()
	if err != nil || strings.TrimSpace(string(served)) != head {
		t.Fatalf("the bare repository's main is %q (%v), want the pushed %s", served, err, head)
	}

	g.Close()
	g.Close()
	if got := get(t, g, "tok"); got != 0 {
		t.Errorf("after Close a request was answered %d, want a refused connection", got)
	}
}
