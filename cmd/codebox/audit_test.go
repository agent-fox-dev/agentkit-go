package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/agent-fox-dev/agentkit-go/core"
)

// record is one audit record: a stderr line that is a JSON object.
type record map[string]any

// str is the record's field k as a string, "" when it is not one.
func (r record) str(k string) string {
	s, _ := r[k].(string)
	return s
}

// list is the record's field k as a list of strings.
func (r record) list(k string) []string {
	var out []string
	if vs, ok := r[k].([]any); ok {
		for _, v := range vs {
			s, _ := v.(string)
			out = append(out, s)
		}
	}
	return out
}

// records are the audit records in stderr, in order.
func records(stderr string) []record {
	var out []record
	for _, l := range lines(stderr) {
		var r record
		if json.Unmarshal([]byte(l), &r) == nil && r != nil {
			out = append(out, r)
		}
	}
	return out
}

// withMsg are the records of rs whose msg is msg.
func withMsg(rs []record, msg string) []record {
	return slices.DeleteFunc(slices.Clone(rs), func(r record) bool { return r.str("msg") != msg })
}

func TestTheStartRecordSaysWhatIsServed(t *testing.T) {
	g := newGitRepo(t, sampleFiles()).remote("origin", "https://example.invalid/r.git").remoteHEAD("origin")
	res := run(t, "tools", "--dir", g.dir, "--allow", "echo", "--protect", "main,release/*", "--remotes", "origin")
	if res.exit != 0 {
		t.Fatalf("exit %d, stderr %s", res.exit, res.stderr)
	}
	starts := withMsg(records(res.stderr), "codebox start")
	if len(starts) != 1 {
		t.Fatalf("%d codebox start records, want 1; stderr:\n%s", len(starts), res.stderr)
	}
	st := starts[0]
	all := allTools(t, g.dir)
	declaresExactly(t, servedDescription(t, res), all, st.list("tools"))
	if len(st.list("tools")) != len(all) {
		t.Errorf("tools = %v, want every tool of %v", st.list("tools"), toolNames(all))
	}
	version := strings.TrimSpace(run(t, "--version").stdout)
	if st.str("level") != "INFO" || st.str("mode") != "tools" || st.str("dir") != g.dir || st.str("version") != version ||
		!slices.Equal(st.list("allow"), []string{"echo"}) || !slices.Equal(st.list("protected"), []string{"main", "release/*"}) ||
		!slices.Equal(st.list("remotes"), []string{"origin"}) {
		t.Errorf("codebox start = %v; want level INFO, mode tools, dir %s, version %s, allow [echo], protected [main release/*], remotes [origin]",
			st, g.dir, version)
	}

	s := startSession(t, "--dir", sampleTree(t))
	s.call(t, "code_mode", map[string]any{"script": `print(read_file(path="a.go"))`})
	_ = s.conn.Close()
	waitExit(t, s)
	rs := records(s.stderr.String())
	if len(rs) < 3 || rs[0].str("msg") != "codebox start" || rs[0].str("mode") != "mcp" || len(withMsg(rs, "codebox start")) != 1 {
		t.Fatalf("the first record is not the only codebox start: %v", rs)
	}
}

// callRecords are the tool call records of rs.
func callRecords(rs []record) []record { return withMsg(rs, "tool call") }

func TestEveryCallIsRecorded(t *testing.T) {
	dir := sampleTree(t)
	res := runIn(t, "", testEnv(), "call", "--dir", dir, "--request",
		scriptRequest(t, `read_file(path="a.go")
read_file(path="missing.go")
git_status()`))
	if res.exit != 0 {
		t.Fatalf("exit %d, stderr %s", res.exit, res.stderr)
	}
	calls := callRecords(records(res.stderr))
	if len(calls) != 4 {
		t.Fatalf("%d tool call records, want 4: %v", len(calls), calls)
	}
	top := calls[3]
	if top.str("tool") != "code_mode" || top.str("parent") != "" || top.str("session") != "call" || top.str("id") == "" || top["ok"] != true {
		t.Fatalf("the last record is %v, want the code_mode call's, parent \"\", session call, ok", top)
	}
	for i, want := range []struct {
		tool string
		ok   bool
		err  string
	}{{"read_file", true, ""}, {"read_file", false, "read_failed"}, {"git_status", true, ""}} {
		c := calls[i]
		if c.str("tool") != want.tool || c["ok"] != want.ok || c.str("error") != want.err || c.str("parent") != top.str("id") ||
			c.str("session") != "call" || c.str("id") == "" {
			t.Errorf("record %d = %v, want tool %s, ok %v, error %q, parent %s, session call", i, c, want.tool, want.ok, want.err, top.str("id"))
		}
		if _, has := c["error"]; has != !want.ok {
			t.Errorf("record %d: error present %v, want %v", i, has, !want.ok)
		}
	}
	for _, c := range calls {
		if d, ok := c["duration_ms"].(float64); !ok || d < 0 {
			t.Errorf("record %v: duration_ms is not a number >= 0", c)
		}
	}

	res = runIn(t, "", testEnv(), "call", "--dir", dir, "--allow", "echo", "--request",
		scriptRequest(t, `read_file(path=".git/config")
run_command(argv=["touch", "x"])`))
	if res.exit != 0 {
		t.Fatalf("exit %d, stderr %s", res.exit, res.stderr)
	}
	calls = callRecords(records(res.stderr))
	nested := slices.DeleteFunc(slices.Clone(calls), func(r record) bool { return r.str("parent") == "" })
	if len(nested) != 2 {
		t.Fatalf("%d nested tool call records, want 2: %v", len(nested), calls)
	}
	for i, tool := range []string{"read_file", "run_command"} {
		if c := nested[i]; c.str("tool") != tool || c["ok"] != false || c.str("error") != "blocked_by_policy" {
			t.Errorf("nested record %d = %v, want %s, ok false, error blocked_by_policy", i, c, tool)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "x")); err == nil {
		t.Error("the blocked command ran")
	}
}

func TestAToolErrorThatIsNotACodeIsRecordedAsOther(t *testing.T) {
	var buf bytes.Buffer
	ts := newAudit(&buf, "call").toolset(nil, nil)
	if ts.After == nil || ts.Events == nil {
		t.Fatal("the Toolset has no After or no Events")
	}
	ts.After(context.Background(), core.AfterToolCallContext{ToolName: "read_file", ToolUseID: "u1",
		ToolResult: core.ToolResult{OK: false, Error: "Bad Thing: x"}})
	ts.Events(core.ToolExecutionEndEvent{ToolUseID: "u1", Name: "read_file", IsError: true, ElapsedMS: 3})
	rs := callRecords(records(buf.String()))
	if len(rs) != 1 || rs[0].str("id") != "u1" || rs[0].str("error") != "other" {
		t.Fatalf("records %v, want one for u1 with error other", rs)
	}
	ts.Events(core.ToolExecutionEndEvent{ToolUseID: "u2", Name: "nope", IsError: true})
	if rs = callRecords(records(buf.String())); len(rs) != 2 || rs[1].str("error") != "not_run" {
		t.Fatalf("a failed call that stored no code: %v, want error not_run", rs)
	}

	for code, want := range map[string]string{
		"read_failed":           "read_failed",
		"blocked_by_policy":     "blocked_by_policy",
		strings.Repeat("a", 40): strings.Repeat("a", 40),
		strings.Repeat("a", 41): "other",
		"Bad Thing: x":          "other",
		"":                      "other",
	} {
		if got := auditError(code); got != want {
			t.Errorf("auditError(%q) = %q, want %q", code, got, want)
		}
	}
}

// sessionTrail is the session open and session close records of rs, as
// "open <id> <transport>" and "close <id>", and each call record as
// "call <session>", in order.
func sessionTrail(rs []record) []string {
	var out []string
	for _, r := range rs {
		switch r.str("msg") {
		case "session open":
			out = append(out, "open "+r.str("session")+" "+r.str("transport"))
		case "session close":
			out = append(out, "close "+r.str("session"))
		case "tool call":
			out = append(out, "call "+r.str("session"))
		}
	}
	return out
}

func TestSessionsFrameTheirCalls(t *testing.T) {
	t.Run("mcp", func(t *testing.T) {
		s := startSession(t, "--dir", sampleTree(t))
		s.call(t, "code_mode", map[string]any{"script": `print(read_file(path="a.go"))`})
		_ = s.conn.Close()
		waitExit(t, s)
		got := sessionTrail(records(s.stderr.String()))
		want := []string{"open stdio stdio", "call stdio", "call stdio", "close stdio"}
		if !slices.Equal(got, want) {
			t.Fatalf("records %v, want %v", got, want)
		}
	})
	t.Run("serve", func(t *testing.T) {
		srv := startServe(t, testEnv(), "--dir", sampleTree(t))
		a := connect(t, srv.url, "")
		idA := a.ID()
		runScript(t, a, `print(read_file(path="a.go"))`)
		_ = a.Close()
		b := connect(t, srv.url, "")
		idB := b.ID()
		runScript(t, b, `print(read_file(path="a.go"))`)
		if err := srv.cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		if code := srv.exitWithin(30 * time.Second); code != 143 {
			t.Fatalf("exit %d, want 143; stderr %s", code, srv.stderr)
		}
		got := sessionTrail(records(srv.stderr.String()))
		want := []string{"open " + idA + " http", "call " + idA, "call " + idA, "close " + idA,
			"open " + idB + " http", "call " + idB, "call " + idB, "close " + idB}
		if idA == "" || idB == "" || idA == idB || !slices.Equal(got, want) {
			t.Fatalf("records %v, want %v", got, want)
		}
	})
}

func TestRefChangesAreRecorded(t *testing.T) {
	r := newCloneRemote(t)
	dir := filepath.Join(t.TempDir(), "repo")
	res := runIn(t, "", testEnv(), append(append([]string{"call"}, r.args(dir)...), "--protect", "", "--request",
		scriptRequest(t, `def must(x):
    if is_error(x):
        fail(x.error + ": " + x.detail)
    return x
must(git_branch(action="create", name="fix/x"))
must(git_checkout(target="fix/x"))
must(write_file(path="n.txt", content="n"))
must(git_add(paths=["n.txt"]))
must(git_commit(message="m"))
must(git_push())`))...)
	if res.exit != 0 || !parseCall(t, res.stdout).OK {
		t.Fatalf("exit %d, stdout %s, stderr %s", res.exit, res.stdout, res.stderr)
	}
	head := gitCLI(t, dir, r.ca, "rev-parse", "HEAD")
	type change struct{ tool, op, ref, old, new string }
	want := []change{
		{"git_branch", "branch_create", "refs/heads/fix/x", "", r.trunk},
		{"git_checkout", "checkout", "HEAD", r.trunk, r.trunk},
		{"git_commit", "commit", "refs/heads/fix/x", r.trunk, head},
		{"git_push", "push", "refs/heads/fix/x", "", head},
	}
	rs := records(res.stderr)
	var got []change
	for i, rec := range rs {
		if rec.str("msg") != "ref change" {
			continue
		}
		got = append(got, change{rec.str("tool"), rec.str("op"), rec.str("ref"), rec.str("old"), rec.str("new")})
		if rec.str("session") != "call" {
			t.Errorf("ref change %v: session %q, want call", rec, rec.str("session"))
		}
		next := slices.IndexFunc(rs[i+1:], func(n record) bool { return n.str("msg") == "tool call" })
		if next < 0 || rs[i+1+next].str("tool") != rec.str("tool") {
			t.Errorf("ref change %v is not followed by a tool call record of %s", rec, rec.str("tool"))
		}
		_, hasRemote := rec["remote"]
		_, hasForced := rec["forced"]
		if push := rec.str("op") == "push"; hasRemote != push || hasForced != push {
			t.Errorf("ref change %v: remote and forced present %v %v, want %v", rec, hasRemote, hasForced, push)
		}
		if rec.str("op") == "push" && (rec.str("remote") != "origin" || rec["forced"] != false) {
			t.Errorf("push record %v, want remote origin, forced false", rec)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("ref changes %v, want %v", got, want)
	}
}

// refusedStatus is the status of a POST of an initialize request to url with
// the headers h.
func refusedStatus(t *testing.T, url string, h map[string]string) int {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader(initFrame))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range h {
		req.Header.Set(k, v)
	}
	res, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	return res.StatusCode
}

func TestRefusedRequestsAreRecorded(t *testing.T) {
	const token = "btok-refused-71"
	srv := startServe(t, testEnv(), "--dir", sampleTree(t), "--token-file", tokenFile(t, token))
	cs := connect(t, srv.url, token)
	runScript(t, cs, `print(read_file(path="a.go"))`)
	if got := refusedStatus(t, srv.url, nil); got != http.StatusUnauthorized {
		t.Fatalf("no token: %d, want 401", got)
	}
	if got := refusedStatus(t, strings.TrimSuffix(srv.url, "/mcp")+"/x", map[string]string{"Authorization": "Bearer " + token}); got != http.StatusNotFound {
		t.Fatalf("/x: %d, want 404", got)
	}
	_ = cs.Close()
	if err := srv.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	srv.exitWithin(30 * time.Second)
	rs := records(srv.stderr.String())
	refused := withMsg(rs, "request refused")
	if len(refused) != 2 {
		t.Fatalf("%d request refused records, want 2; stderr:\n%s", len(refused), srv.stderr)
	}
	for _, r := range refused {
		b, _ := json.Marshal(r)
		if r.str("level") != "WARN" || !strings.HasPrefix(r.str("peer"), "127.0.0.1:") || r.str("reason") == "" ||
			strings.Contains(string(b), token) || strings.Contains(string(b), "Authorization") {
			t.Errorf("request refused record %s: want level WARN, peer 127.0.0.1:<port>, a reason, no token and no header", b)
		}
	}
	for _, r := range callRecords(rs) {
		if _, ok := r["id"]; !ok {
			t.Errorf("a tool call record without an id, mcpserve's own: %v", r)
		}
	}
}

func TestTheAuditLeaksNothing(t *testing.T) {
	const gitToken, bearerToken = "gtok-91c7", "btok-4e2a"
	r := newCloneRemoteWith(t, gitToken, map[string]string{"notes.txt": "content-marker-5d1\n"})
	dir := filepath.Join(t.TempDir(), "repo")
	srv := startServe(t, testEnv(), append(r.args(dir), "--token-file", tokenFile(t, bearerToken))...)
	cs := connect(t, srv.url, bearerToken)
	out := runScript(t, cs, `marker = "script-marker-77a"
def must(x):
    if is_error(x):
        fail(x.error + ": " + x.detail)
    return x
must(read_file(path="notes.txt"))
must(git_branch(action="create", name="fix/leak"))
must(git_checkout(target="fix/leak"))
must(write_file(path="path-marker-9f1.txt", content="args-marker-2b9"))
must(git_add(paths=["path-marker-9f1.txt"]))
must(git_commit(message="msg-marker-3d8"))
print("result-marker-e30")
must(git_push())`)
	if !strings.Contains(out, "result-marker-e30") {
		t.Fatalf("the script did not finish: %s", out)
	}
	if got := refusedStatus(t, srv.url, map[string]string{"X-Test": "header-marker-c44"}); got != http.StatusUnauthorized {
		t.Fatalf("a request without the token: %d, want 401", got)
	}
	_ = cs.Close()
	if err := srv.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	srv.exitWithin(30 * time.Second)
	stderr := srv.stderr.String()
	for _, l := range lines(stderr) {
		for _, m := range []string{gitToken, bearerToken, "content-marker-5d1", "script-marker-77a", "args-marker-2b9",
			"path-marker-9f1", "msg-marker-3d8", "result-marker-e30", "header-marker-c44"} {
			if strings.Contains(l, m) {
				t.Errorf("stderr line holds %s: %s", m, l)
			}
		}
	}
	rs := records(stderr)
	if len(callRecords(rs)) < 8 || len(withMsg(rs, "ref change")) != 4 {
		t.Fatalf("%d tool call and %d ref change records, want the script's: %v", len(callRecords(rs)), len(withMsg(rs, "ref change")), rs)
	}
}
