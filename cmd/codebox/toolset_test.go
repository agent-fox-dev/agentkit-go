package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/agent-fox-dev/agentkit-go/codemode"
	"github.com/agent-fox-dev/agentkit-go/codesearch"
	"github.com/agent-fox-dev/agentkit-go/core"
	"github.com/agent-fox-dev/agentkit-go/gittools"
	"github.com/agent-fox-dev/agentkit-go/tools"
	"github.com/agent-fox-dev/agentkit-go/workspace"
)

// builtinNames are the tools of tools.For codebox serves without --allow: all
// but execute and run_command.
var builtinNames = []string{"read_file", "write_file", "edit_file", "list_files", "find_files", "search_files",
	"file_outline", "find_symbol", "find_references"}

// allTools are every tool codebox can bind over dir, in serving order: the
// tools of tools.For, the shell tools among them, code_search where the
// platform has it, and the git tools.
func allTools(t *testing.T, dir string) []core.Tool {
	t.Helper()
	ws, err := workspace.Open(dir, workspace.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var opts tools.Options
	idx, err := codesearch.New(ws, codesearch.Options{})
	switch {
	case errors.Is(err, codesearch.ErrUnsupported):
	case err != nil:
		t.Fatal(err)
	default:
		t.Cleanup(func() { _ = idx.Close() })
		opts.Index = idx
	}
	ts, err := tools.For(ws, opts)
	if err != nil {
		t.Fatal(err)
	}
	return append(ts, gitTools(t, dir)...)
}

// wantTools are the tools codebox binds into code_mode over dir without
// --allow: all but the shell tools.
func wantTools(t *testing.T, dir string) []core.Tool {
	t.Helper()
	return slices.DeleteFunc(allTools(t, dir), func(tl core.Tool) bool { return tl.Name == "execute" || tl.Name == "run_command" })
}

// wantCodeMode is code_mode as codebox serves it over dir without a flag:
// bound to wantTools, with the default script limits.
func wantCodeMode(t *testing.T, dir string) core.Tool {
	t.Helper()
	cm, _, err := codemode.New(wantTools(t, dir), codemode.Options{MaxTimeout: 10 * time.Minute, MaxCalls: 50})
	if err != nil {
		t.Fatal(err)
	}
	return cm
}

// declares reports, for each of the named tools of all, whether desc holds
// its signature, and fails the test unless desc declares exactly the tools of
// want, in want's order.
func declaresExactly(t *testing.T, desc string, all []core.Tool, want []string) {
	t.Helper()
	last := -1
	for _, n := range want {
		i := slices.IndexFunc(all, func(tl core.Tool) bool { return tl.Name == n })
		if i < 0 {
			t.Fatalf("no tool %s to look for", n)
		}
		at := strings.Index(desc, codemode.RenderSignature(all[i]))
		if at < 0 {
			t.Errorf("code_mode does not declare %s", n)
			continue
		}
		if at < last {
			t.Errorf("code_mode declares %s out of order", n)
		}
		last = at
	}
	for _, tl := range all {
		if !slices.Contains(want, tl.Name) && strings.Contains(desc, codemode.RenderSignature(tl)) {
			t.Errorf("code_mode declares %s", tl.Name)
		}
	}
}

// gitTools are the git tools gittools builds over dir.
func gitTools(t *testing.T, dir string) []core.Tool {
	t.Helper()
	repo, err := gittools.New(dir, gittools.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return repo.Tools()
}

// gitNames are the names of the git tools, in serving order.
var gitNames = []string{"git_status", "git_diff", "git_log", "git_show", "git_blame", "git_add", "git_restore",
	"git_commit", "git_branch", "git_checkout", "git_merge", "git_reset", "git_tag", "git_fetch", "git_pull", "git_push"}

func marshal(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestTheDirectoryIsServedWithThePackagesToolsInServingOrder(t *testing.T) {
	dir := sampleTree(t)
	want := wantCodeMode(t, dir)
	for _, c := range []struct {
		name string
		res  func() result
	}{
		{"--dir", func() result { return run(t, "tools", "--dir", dir) }},
		{"working directory", func() result { return runIn(t, dir, testEnv(), "tools") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			res := c.res()
			if res.exit != 0 {
				t.Fatalf("exit %d, stderr %s", res.exit, res.stderr)
			}
			got := parseListing(t, res.stdout)
			if !slices.Equal(got.names(), []string{"code_mode"}) {
				t.Fatalf("names = %v, want [code_mode]", got.names())
			}
			d := got.get("code_mode")
			if desc := marshal(t, want.Description); string(d["description"]) != desc {
				t.Errorf("the description differs from the package's:\n%s\nwant\n%s", d["description"], desc)
			}
			if in := marshal(t, want.InputSchema); string(d["input_schema"]) != in {
				t.Errorf("input_schema = %s, want %s", d["input_schema"], in)
			}
			if out := marshal(t, want.OutputSchema); string(d["output_schema"]) != out {
				t.Errorf("output_schema = %s, want %s", d["output_schema"], out)
			}
		})
	}
}

func TestADirectoryThatIsMissingOrAFileServesNothing(t *testing.T) {
	dir := sampleTree(t)
	tmp := t.TempDir()
	file := func(name, body string) string {
		p := filepath.Join(tmp, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	blank := file("blank-token", "  \n")
	notPEM := file("not.pem", "not pem")
	keyOnly := file("key.pem", "-----BEGIN RSA PRIVATE KEY-----\nAAAA\n-----END RSA PRIVATE KEY-----\n")
	missing, aFile := filepath.Join(dir, "missing"), filepath.Join(dir, "a.go")
	noToken, noCA := filepath.Join(tmp, "no-token"), filepath.Join(tmp, "no-ca.pem")
	inside, outside := filepath.Join(dir, "idx"), filepath.Join(tmp, "outside-idx")
	req := scriptRequest(t, `write_file(path="marker.txt", content="x")`)
	cases := []struct {
		name string
		args []string
		env  []string
		want []string // what the one line names
	}{
		{"--dir missing", []string{"--dir", missing}, nil, []string{missing}},
		{"--dir a file", []string{"--dir", aFile}, nil, []string{aFile}},
		{"CODEBOX_READ_ONLY=maybe", nil, []string{"CODEBOX_READ_ONLY=maybe"}, []string{"CODEBOX_READ_ONLY", "--read-only"}},
		{"--script-timeout 0s", []string{"--script-timeout", "0s"}, nil, []string{"--script-timeout"}},
		{"--script-timeout -1s", []string{"--script-timeout", "-1s"}, nil, []string{"--script-timeout"}},
		{"--script-timeout soon", []string{"--script-timeout", "soon"}, nil, []string{"--script-timeout"}},
		{"--script-max-calls 0", []string{"--script-max-calls", "0"}, nil, []string{"--script-max-calls"}},
		{"--script-max-calls -5", []string{"--script-max-calls", "-5"}, nil, []string{"--script-max-calls"}},
		{"--script-max-calls two", []string{"--script-max-calls", "two"}, nil, []string{"--script-max-calls"}},
		{"--git-token-file missing", []string{"--git-token-file", noToken}, nil, []string{"--git-token-file", noToken}},
		{"a blank token file", []string{"--git-token-file", blank}, nil, []string{"--git-token-file", blank}},
		{"--git-ca-file missing", []string{"--git-ca-file", noCA}, nil, []string{"--git-ca-file", noCA}},
		{"a CA file that is not PEM", []string{"--git-ca-file", notPEM}, nil, []string{"--git-ca-file", notPEM}},
		{"a CA file with no certificate", []string{"--git-ca-file", keyOnly}, nil, []string{"--git-ca-file", keyOnly}},
		{"--read-only=maybe", []string{"--read-only=maybe"}, nil, []string{"--read-only"}},
		{"an index dir inside --dir", []string{"--index-dir", inside}, nil, []string{"--index-dir", inside}},
	}
	for i, c := range cases {
		for _, sub := range [][]string{{"tools"}, {"mcp"}, {"call", "--request", req}} {
			t.Run(c.name+"/"+sub[0], func(t *testing.T) {
				args := slices.Clone(sub)
				if !slices.Contains(c.args, "--dir") {
					args = append(args, "--dir", dir)
				}
				args = append(args, c.args...)
				if i < len(cases)-1 {
					args = append(args, "--index-dir", outside)
				}
				res := runIn(t, "", testEnv(c.env...), args...)
				if res.exit != 2 || res.stdout != "" {
					t.Fatalf("exit %d, stdout %q, stderr %q", res.exit, res.stdout, res.stderr)
				}
				l := lines(res.stderr)
				if len(l) != 1 || !strings.HasPrefix(l[0], "codebox") {
					t.Fatalf("stderr = %q, want one line beginning codebox", res.stderr)
				}
				for _, w := range c.want {
					if !strings.Contains(l[0], w) {
						t.Errorf("the line does not name %s: %s", w, l[0])
					}
				}
				for _, p := range []string{inside, outside, filepath.Join(dir, "marker.txt")} {
					if _, err := os.Stat(p); err == nil {
						t.Fatalf("%s exists after a refusal", p)
					}
				}
			})
		}
	}

	secret := file("secret-token", "s3cret-token")
	res := run(t, "tools", "--dir", dir, "--git-token-file", secret, "--git-ca-file", noCA)
	if res.exit != 2 || strings.Contains(res.stderr, "s3cret-token") {
		t.Fatalf("exit %d, stderr %q: want 2 and no token", res.exit, res.stderr)
	}
}

func TestWithoutCodeSearchOnThePlatformTheOtherToolsAreServed(t *testing.T) {
	old := newIndex
	newIndex = func(*workspace.Workspace, string) (tools.Index, error) { return nil, codesearch.ErrUnsupported }
	t.Cleanup(func() { newIndex = old })

	dir := sampleTree(t)
	res := inProcess("tools", "--dir", dir)
	if res.exit != 0 {
		t.Fatalf("exit %d, stderr %s", res.exit, res.stderr)
	}
	got := parseListing(t, res.stdout)
	if !slices.Equal(got.names(), []string{"code_mode"}) {
		t.Fatalf("names = %v, want [code_mode]", got.names())
	}
	var desc string
	if err := json.Unmarshal(got.get("code_mode")["description"], &desc); err != nil {
		t.Fatal(err)
	}
	declaresExactly(t, desc, allTools(t, dir), append(slices.Clone(builtinNames), gitNames...))
	if l := lines(res.stderr); len(l) != 1 || !strings.Contains(l[0], "code_search") {
		t.Fatalf("stderr = %q, want one line naming code_search", res.stderr)
	}

	// A selection that only code_search would have filled leaves nothing.
	none := inProcess("tools", "--dir", dir, "--tools", "code_search")
	if none.exit != 2 || !strings.Contains(none.stderr, "no tool is selected") {
		t.Fatalf("--tools code_search without code_search: exit %d, stderr %q", none.exit, none.stderr)
	}
}

func TestVersionPrintsTheModuleVersion(t *testing.T) {
	res := run(t, "--version")
	if res.exit != 0 || res.stdout != "(devel)\n" || res.stderr != "" {
		t.Fatalf("--version: exit %d, stdout %q, stderr %q", res.exit, res.stdout, res.stderr)
	}
	const self = "github.com/agent-fox-dev/agentkit-go/cmd/codebox"
	for _, c := range []struct {
		bi   *debug.BuildInfo
		want string
	}{
		{nil, "(devel)"},
		{&debug.BuildInfo{Main: debug.Module{Path: self, Version: "v1.2.3"}}, "v1.2.3"},
		{&debug.BuildInfo{Main: debug.Module{Path: "example.test/x"}, Deps: []*debug.Module{{Path: self, Version: "v0.4.0"}}}, "v0.4.0"},
		{&debug.BuildInfo{Main: debug.Module{Path: "example.test/x"}, Deps: []*debug.Module{{Path: self, Version: "v0.4.0", Replace: &debug.Module{Version: "v0.5.0"}}}}, "v0.5.0"},
		{&debug.BuildInfo{Main: debug.Module{Path: self}}, "(devel)"},
		// The command's old module path is not its own.
		{&debug.BuildInfo{Main: debug.Module{Path: "github.com/agent-fox-dev/agentkit-go/cmd/agentkit-tools", Version: "v1.2.3"}}, "(devel)"},
	} {
		if got := versionFrom(c.bi); got != c.want {
			t.Errorf("versionFrom = %q, want %q", got, c.want)
		}
	}
}

func TestAMisspelledCommandLinePrintsUsage(t *testing.T) {
	req := filepath.Join(t.TempDir(), "req.json")
	if err := os.WriteFile(req, []byte(`{"name":"read_file"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{},
		{"serv"},
		{"mcp", "--guard", "allow-all"},
		{"tools", "--guard", "restricted"},
		{"tools", "extra"},
		{"call", "--nope"},
		{"mcp", "--request", req},
		{"tools", "--timeout", "1s"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			res := run(t, args...)
			if res.exit != 2 || res.stdout != "" {
				t.Fatalf("exit %d, stdout %q", res.exit, res.stdout)
			}
			if !strings.Contains(res.stderr, "usage: codebox <command> [flags]") {
				t.Errorf("stderr holds no usage:\n%s", res.stderr)
			}
		})
	}
}

// searchNames is [code_search] where the platform serves it, else empty.
func searchNames(all []core.Tool) []string {
	if slices.ContainsFunc(all, func(tl core.Tool) bool { return tl.Name == "code_search" }) {
		return []string{"code_search"}
	}
	return nil
}

func TestToolsAndReadOnlyChooseWhatIsServed(t *testing.T) {
	dir := sampleTree(t)
	all := allTools(t, dir)
	res := run(t, "tools", "--dir", dir, "--read-only", "--allow", "echo")
	if res.exit != 0 {
		t.Fatalf("exit %d, stderr %s", res.exit, res.stderr)
	}
	l := parseListing(t, res.stdout)
	if !slices.Equal(l.names(), []string{"code_mode"}) {
		t.Fatalf("names = %v, want [code_mode]", l.names())
	}
	var desc string
	if err := json.Unmarshal(l.get("code_mode")["description"], &desc); err != nil {
		t.Fatal(err)
	}
	want := []string{"read_file", "list_files", "find_files", "search_files", "file_outline", "find_symbol", "find_references"}
	want = append(append(want, searchNames(all)...), "git_status", "git_diff", "git_log", "git_show", "git_blame")
	declaresExactly(t, desc, all, want)

	if got := script(t, dir, `write_file(path="made.txt", content="x")`, "--read-only"); got.OK {
		t.Fatalf("a script calling write_file succeeded: %s", got.Text)
	}
	if _, err := os.Stat(filepath.Join(dir, "made.txt")); err == nil {
		t.Fatal("the script wrote a file under --read-only")
	}
}

func TestCodeModeIsBoundToExactlyTheServedTools(t *testing.T) {
	dir := sampleTree(t)
	all := allTools(t, dir)
	for _, c := range []struct {
		flags []string
		want  []string
	}{
		{[]string{"--tools", "read_file"}, []string{"read_file"}},
		{[]string{"--tools", " git_log , read_file "}, []string{"read_file", "git_log"}},
		{[]string{"--tools", "code_mode,git_status"}, []string{"git_status"}},
		{[]string{"--tools", "run_command", "--allow", "echo"}, []string{"run_command"}},
	} {
		t.Run(strings.Join(c.flags, " "), func(t *testing.T) {
			res := run(t, append([]string{"tools", "--dir", dir}, c.flags...)...)
			if res.exit != 0 {
				t.Fatalf("exit %d, stderr %s", res.exit, res.stderr)
			}
			l := parseListing(t, res.stdout)
			if !slices.Equal(l.names(), []string{"code_mode"}) {
				t.Fatalf("names = %v, want [code_mode]", l.names())
			}
			var desc string
			if err := json.Unmarshal(l.get("code_mode")["description"], &desc); err != nil {
				t.Fatal(err)
			}
			declaresExactly(t, desc, all, c.want)
		})
	}
}

func TestASelectionThatNamesNoToolOrLeavesNoneIsRefused(t *testing.T) {
	dir := sampleTree(t)
	const empty = "codebox tools: --tools: no tool is selected: --tools and --read-only leave nothing to bind"
	for _, c := range []struct {
		name   string
		args   []string
		env    []string
		prefix string // the line begins so
		exact  bool   // the line is the prefix
		lists  []string
	}{
		{"an unknown name", []string{"--tools", "nope"}, nil, "codebox tools: --tools: names no tool nope; the tools are ", false, []string{"read_file", "git_status"}},
		{"an unknown name from the variable", nil, []string{"CODEBOX_TOOLS=nope"}, "codebox tools: CODEBOX_TOOLS (--tools): names no tool nope", false, nil},
		{"run_command without --allow", []string{"--tools", "run_command"}, nil, "codebox tools: --tools: names no tool run_command", false, nil},
		{"write_file under --read-only", []string{"--tools", "write_file", "--read-only"}, nil, empty, true, nil},
		{"git_commit under --read-only", []string{"--tools", "git_commit", "--read-only"}, nil, empty, true, nil},
		{"an empty list", []string{"--tools", ""}, nil, empty, true, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			idx := filepath.Join(t.TempDir(), "idx")
			res := runIn(t, "", testEnv(c.env...), append([]string{"tools", "--dir", dir, "--index-dir", idx}, c.args...)...)
			if res.exit != 2 || res.stdout != "" {
				t.Fatalf("exit %d, stdout %q, stderr %q", res.exit, res.stdout, res.stderr)
			}
			l := lines(res.stderr)
			if len(l) != 1 || !strings.HasPrefix(l[0], c.prefix) || (c.exact && l[0] != c.prefix) {
				t.Fatalf("stderr = %q, want one line beginning %q", res.stderr, c.prefix)
			}
			for _, n := range c.lists {
				if !strings.Contains(l[0], n) {
					t.Errorf("the line does not list %s: %s", n, l[0])
				}
			}
			if _, err := os.Stat(idx); err == nil {
				t.Fatal("a refused selection created the index directory")
			}
		})
	}
}

func TestScriptLimitsComeFromTheFlags(t *testing.T) {
	dir := sampleTree(t)
	if d := codeModeDescription(t, testEnv(), "--dir", dir); !strings.Contains(d, "50 tool calls") || !strings.Contains(d, "10m0s wall time") {
		t.Fatalf("the default limits are not 50 tool calls and 10m0s:\n%s", d)
	}
	if d := codeModeDescription(t, testEnv(), "--dir", dir, "--script-timeout", "1s", "--script-max-calls", "2"); !strings.Contains(d, "2 tool calls") || !strings.Contains(d, "1s wall time") {
		t.Fatalf("the limits are not 2 tool calls and 1s:\n%s", d)
	}
	two := `read_file(path="a.go")
read_file(path="b.go")`
	if got := script(t, dir, two, "--script-max-calls", "2", "--timeout", "1m"); !got.OK {
		t.Fatalf("two calls under a limit of two: %s %s", got.Error, got.Detail)
	}
	if got := script(t, dir, two+"\nread_file(path=\"c.go\")", "--script-max-calls", "2", "--timeout", "1m"); got.OK || got.Error != "call_limit_exceeded" {
		t.Fatalf("three calls under a limit of two: ok %v, error %q", got.OK, got.Error)
	}
	if runtime.GOOS == "windows" {
		return
	}
	limit := []string{"--script-timeout", "1s", "--allow", "sleep", "--timeout", "1m"}
	if got := script(t, dir, `run_command(argv=["sleep", "0"])`, limit...); !got.OK {
		t.Fatalf("a script within the time limit: %s %s", got.Error, got.Detail)
	}
	start := time.Now()
	got := script(t, dir, `run_command(argv=["sleep", "3"])`, limit...)
	if took := time.Since(start); got.OK || got.Error != "timeout" || took > 5*time.Second {
		t.Fatalf("a script past the time limit: ok %v, error %q after %v; want a timeout within 5s", got.OK, got.Error, took)
	}

	s := startSession(t, "--dir", dir, "--script-timeout", "1s", "--allow", "sleep")
	start = time.Now()
	text, isErr := s.try(t, "code_mode", map[string]any{"script": `run_command(argv=["sleep", "3"])`})
	if !isErr || !strings.Contains(text, "timeout") || time.Since(start) > 5*time.Second {
		t.Fatalf("in a session: error %v after %v, text %q; want a timeout within 5s", isErr, time.Since(start), text)
	}
}

func TestTheEnvironmentSetsEveryFlag(t *testing.T) {
	dir := sampleTree(t)
	all := allTools(t, dir)
	desc := func(t *testing.T, env []string, args ...string) string {
		return codeModeDescription(t, testEnv(env...), append([]string{"--dir", dir}, args...)...)
	}
	declared := func(d, name string) bool { return strings.Contains(d, "def "+name+"(") }
	refused := func(t *testing.T, env []string, variable string, args ...string) {
		t.Helper()
		res := runIn(t, "", testEnv(env...), args...)
		if l := lines(res.stderr); res.exit != 2 || len(l) != 1 || !strings.Contains(l[0], variable) {
			t.Fatalf("exit %d, stderr %q; want 2 and one line naming %s", res.exit, res.stderr, variable)
		}
	}
	notPEM := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(notPEM, []byte("not pem"), 0o600); err != nil {
		t.Fatal(err)
	}
	commitOnMain := func(t *testing.T, env []string, args ...string) string {
		t.Helper()
		got := scriptIn(t, testEnv(env...), sampleTree(t), commitScript, args...)
		return strings.TrimSpace(output(t, got))
	}

	t.Run("CODEBOX_DIR", func(t *testing.T) {
		g := newGitRepo(t, sampleFiles()).branch("from-env", nil).checkout("from-env")
		res := runIn(t, "", testEnv("CODEBOX_DIR="+g.dir), "call", "--request", scriptRequest(t, `print(git_status()["branch"])`))
		if res.exit != 0 || strings.TrimSpace(output(t, parseCall(t, res.stdout))) != "from-env" {
			t.Fatalf("exit %d, stdout %s, stderr %s", res.exit, res.stdout, res.stderr)
		}
	})
	t.Run("CODEBOX_TOOLS", func(t *testing.T) {
		declaresExactly(t, desc(t, []string{"CODEBOX_TOOLS=read_file"}), all, []string{"read_file"})
	})
	t.Run("CODEBOX_READ_ONLY", func(t *testing.T) {
		if declared(desc(t, []string{"CODEBOX_READ_ONLY=true"}), "write_file") {
			t.Fatal("write_file is declared")
		}
	})
	t.Run("CODEBOX_ALLOW", func(t *testing.T) {
		if !declared(desc(t, []string{"CODEBOX_ALLOW=echo"}), "run_command") {
			t.Fatal("run_command is not declared")
		}
	})
	t.Run("CODEBOX_PROTECT", func(t *testing.T) {
		if sha := commitOnMain(t, []string{"CODEBOX_PROTECT="}); len(sha) != 40 {
			t.Fatalf("commit on main: %q, want a SHA", sha)
		}
	})
	t.Run("CODEBOX_REMOTES", func(t *testing.T) {
		out := output(t, scriptIn(t, testEnv("CODEBOX_REMOTES="), dir, remoteScript("origin")))
		if !strings.HasPrefix(out, "unknown_remote") {
			t.Fatalf("fetch origin: %q, want unknown_remote", out)
		}
	})
	t.Run("CODEBOX_GIT_TOKEN_FILE", func(t *testing.T) {
		refused(t, []string{"CODEBOX_GIT_TOKEN_FILE=" + filepath.Join(dir, "missing")}, "CODEBOX_GIT_TOKEN_FILE", "tools", "--dir", dir)
	})
	t.Run("CODEBOX_GIT_CA_FILE", func(t *testing.T) {
		refused(t, []string{"CODEBOX_GIT_CA_FILE=" + notPEM}, "CODEBOX_GIT_CA_FILE", "tools", "--dir", dir)
	})
	t.Run("CODEBOX_SCRIPT_TIMEOUT", func(t *testing.T) {
		refused(t, []string{"CODEBOX_SCRIPT_TIMEOUT=0s"}, "CODEBOX_SCRIPT_TIMEOUT", "tools", "--dir", dir)
	})
	t.Run("CODEBOX_SCRIPT_MAX_CALLS", func(t *testing.T) {
		if d := desc(t, []string{"CODEBOX_SCRIPT_MAX_CALLS=2"}); !strings.Contains(d, "2 tool calls") {
			t.Fatal("the description does not say 2 tool calls")
		}
	})
	t.Run("CODEBOX_REQUEST", func(t *testing.T) {
		res := runIn(t, "", testEnv("CODEBOX_REQUEST="+scriptRequest(t, `print("from the variable")`)), "call", "--dir", dir)
		if res.exit != 0 || !strings.Contains(output(t, parseCall(t, res.stdout)), "from the variable") {
			t.Fatalf("exit %d, stdout %s, stderr %s", res.exit, res.stdout, res.stderr)
		}
	})
	t.Run("CODEBOX_TIMEOUT", func(t *testing.T) {
		refused(t, []string{"CODEBOX_TIMEOUT=soon"}, "CODEBOX_TIMEOUT", "call", "--dir", dir, "--request", scriptRequest(t, `print(1)`))
	})

	t.Run("the command line wins over CODEBOX_READ_ONLY", func(t *testing.T) {
		if !declared(desc(t, []string{"CODEBOX_READ_ONLY=true"}, "--read-only=false"), "write_file") {
			t.Fatal("write_file is not declared")
		}
	})
	t.Run("the command line wins over CODEBOX_SCRIPT_MAX_CALLS", func(t *testing.T) {
		if d := desc(t, []string{"CODEBOX_SCRIPT_MAX_CALLS=2"}, "--script-max-calls", "3"); !strings.Contains(d, "3 tool calls") {
			t.Fatal("the description does not say 3 tool calls")
		}
	})
	t.Run("the command line wins over CODEBOX_PROTECT", func(t *testing.T) {
		if sha := commitOnMain(t, []string{"CODEBOX_PROTECT=main"}, "--protect", ""); len(sha) != 40 {
			t.Fatalf("commit on main: %q, want a SHA", sha)
		}
	})
	t.Run("the command line wins over CODEBOX_ALLOW", func(t *testing.T) {
		if declared(desc(t, []string{"CODEBOX_ALLOW=echo"}, "--allow", ""), "run_command") {
			t.Fatal("run_command is declared")
		}
	})
	t.Run("the command line wins over CODEBOX_INDEX_DIR", func(t *testing.T) {
		idx := filepath.Join(t.TempDir(), "idx")
		res := runIn(t, "", testEnv("CODEBOX_INDEX_DIR="+idx), "call", "--dir", dir, "--index-dir", "", "--request", searchRequest(t, "needle"))
		if res.exit != 0 {
			t.Fatalf("exit %d, stderr %s", res.exit, res.stderr)
		}
		if _, err := os.Stat(idx); err == nil {
			t.Fatal("the variable's index directory was created")
		}
	})
}
