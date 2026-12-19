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

	"github.com/agent-fox-dev/agentkit-go/codemode"
	"github.com/agent-fox-dev/agentkit-go/codesearch"
	"github.com/agent-fox-dev/agentkit-go/core"
	"github.com/agent-fox-dev/agentkit-go/gittools"
	"github.com/agent-fox-dev/agentkit-go/tools"
	"github.com/agent-fox-dev/agentkit-go/workspace"
)

var builtinNames = []string{"read_file", "write_file", "edit_file", "list_files", "find_files", "search_files",
	"file_outline", "find_symbol", "find_references", "execute", "run_command"}

// wantTools is the tool set the packages themselves build over dir: the
// built-in tools, code_search where the platform has it, the git tools, then
// code_mode over all of them.
func wantTools(t *testing.T, dir string) []core.Tool {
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
	ts = append(ts, gitTools(t, dir)...)
	cm, _, err := codemode.New(ts, codemode.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return append(ts, cm)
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
	want := wantTools(t, dir)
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
			var wantNames []string
			for _, w := range want {
				wantNames = append(wantNames, w.Name)
			}
			if !slices.Equal(got.names(), wantNames) {
				t.Fatalf("names = %v, want %v", got.names(), wantNames)
			}
			for _, w := range want {
				d := got.get(w.Name)
				if desc := marshal(t, w.Description); string(d["description"]) != desc {
					t.Errorf("%s: description differs from the package's", w.Name)
				}
				if in := marshal(t, w.InputSchema); string(d["input_schema"]) != in {
					t.Errorf("%s: input_schema = %s, want %s", w.Name, d["input_schema"], in)
				}
				if w.OutputSchema != nil {
					if out := marshal(t, w.OutputSchema); string(d["output_schema"]) != out {
						t.Errorf("%s: output_schema = %s, want %s", w.Name, d["output_schema"], out)
					}
				}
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

	res := inProcess("tools", "--dir", sampleTree(t))
	if res.exit != 0 {
		t.Fatalf("exit %d, stderr %s", res.exit, res.stderr)
	}
	got := parseListing(t, res.stdout)
	if want := append(append(slices.Clone(builtinNames), gitNames...), "code_mode"); !slices.Equal(got.names(), want) {
		t.Fatalf("names = %v, want %v", got.names(), want)
	}
	if strings.Contains(string(got.get("code_mode")["description"]), "code_search") {
		t.Error("code_mode's description declares code_search")
	}
	if l := lines(res.stderr); len(l) != 1 || !strings.Contains(l[0], "code_search") {
		t.Fatalf("stderr = %q, want one line naming code_search", res.stderr)
	}
}

func TestTheShellToolsGetTheReducedEnvironment(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	req := writeRequest(t, `{"name":"execute","input":{"command":"env"}}`)
	res := runIn(t, "", testEnv("ANTHROPIC_API_KEY=sk-fake"), "call", "--dir", sampleTree(t), "--request", req)
	if res.exit != 0 {
		t.Fatalf("exit %d, stderr %s", res.exit, res.stderr)
	}
	got := parseCall(t, res.stdout)
	if !got.OK || !strings.Contains(got.Text, "PATH=") || strings.Contains(got.Text, "ANTHROPIC_API_KEY") {
		t.Fatalf("the shell's environment is not the reduced one: ok %v\n%s", got.OK, got.Text)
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

func TestToolsAndReadOnlyChooseWhatIsServed(t *testing.T) {
	dir := sampleTree(t)
	readOnly := append(append([]string{"read_file", "list_files", "find_files", "search_files", "file_outline", "find_symbol", "find_references", "code_search"}, gitNames...), "code_mode")
	for _, c := range []struct {
		flags []string
		want  []string
	}{
		{[]string{"--tools", "code_search,read_file"}, []string{"read_file", "code_search"}},
		{[]string{"--read-only"}, readOnly},
		{[]string{"--read-only", "--tools", "execute,read_file,code_mode"}, []string{"read_file", "code_mode"}},
		{[]string{"--tools", " read_file , find_files"}, []string{"read_file", "find_files"}},
	} {
		t.Run(strings.Join(c.flags, " "), func(t *testing.T) {
			res := run(t, append([]string{"tools", "--dir", dir}, c.flags...)...)
			if res.exit != 0 {
				t.Fatalf("exit %d, stderr %s", res.exit, res.stderr)
			}
			if got := parseListing(t, res.stdout).names(); !slices.Equal(got, c.want) {
				t.Fatalf("names = %v, want %v", got, c.want)
			}
		})
	}
}

func TestCodeModeIsBoundToExactlyTheServedTools(t *testing.T) {
	dir := sampleTree(t)
	res := run(t, "tools", "--dir", dir, "--tools", "read_file,code_mode")
	if res.exit != 0 {
		t.Fatalf("exit %d, stderr %s", res.exit, res.stderr)
	}
	var desc string
	if err := json.Unmarshal(parseListing(t, res.stdout).get("code_mode")["description"], &desc); err != nil {
		t.Fatal(err)
	}
	for _, tl := range wantTools(t, dir) {
		if tl.Name == "code_mode" {
			continue
		}
		if has := strings.Contains(desc, codemode.RenderSignature(tl)); has != (tl.Name == "read_file") {
			t.Errorf("code_mode declares %s: %v", tl.Name, has)
		}
	}

	body, _ := json.Marshal(map[string]any{"name": "code_mode", "input": map[string]string{"script": `result = write_file(path="made.txt", content="x")`}})
	call := run(t, "call", "--dir", dir, "--tools", "read_file,code_mode", "--request", writeRequest(t, string(body)))
	if call.exit != 0 {
		t.Fatalf("exit %d, stderr %s", call.exit, call.stderr)
	}
	if got := parseCall(t, call.stdout); got.OK {
		t.Fatalf("a script calling write_file succeeded: %s", got.Text)
	}
	if _, err := os.Stat(filepath.Join(dir, "made.txt")); err == nil {
		t.Fatal("the script wrote a file through a tool that is not served")
	}

	only := run(t, "tools", "--dir", dir, "--tools", "read_file")
	if got := parseListing(t, only.stdout).names(); !slices.Equal(got, []string{"read_file"}) {
		t.Fatalf("names = %v, want [read_file]", got)
	}
}

func TestASelectionThatNamesNoToolOrLeavesNoneIsRefused(t *testing.T) {
	dir := sampleTree(t)
	for _, flags := range [][]string{
		{"--tools", "read_file,reed"},
		{"--tools", "code_mode"},
		{"--read-only", "--tools", "execute"},
		{"--tools", ""},
	} {
		t.Run(strings.Join(flags, " "), func(t *testing.T) {
			res := run(t, append([]string{"tools", "--dir", dir}, flags...)...)
			if res.exit != 2 || res.stdout != "" {
				t.Fatalf("exit %d, stdout %q", res.exit, res.stdout)
			}
			l := lines(res.stderr)
			if len(l) != 1 {
				t.Fatalf("stderr = %q, want one line", res.stderr)
			}
			if flags[1] == "read_file,reed" {
				if !strings.Contains(l[0], `"reed"`) {
					t.Errorf("stderr does not quote reed: %s", l[0])
				}
				for _, n := range append(slices.Clone(builtinNames), "code_mode") {
					if !strings.Contains(l[0], n) {
						t.Errorf("stderr does not list %s: %s", n, l[0])
					}
				}
			}
		})
	}
}
