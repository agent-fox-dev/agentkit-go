package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// needPOSIX skips a test that runs POSIX programs.
func needPOSIX(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs POSIX programs")
	}
}

// codeModeDescription is code_mode's description as `codebox tools` lists it
// with args.
func codeModeDescription(t *testing.T, env []string, args ...string) string {
	t.Helper()
	return servedDescription(t, runIn(t, "", env, append([]string{"tools"}, args...)...))
}

// servedDescription is the description of code_mode in the listing res
// wrote. The listing must have exited 0 and hold code_mode alone.
func servedDescription(t *testing.T, res result) string {
	t.Helper()
	if res.exit != 0 {
		t.Fatalf("codebox tools: exit %d, stderr %s", res.exit, res.stderr)
	}
	l := parseListing(t, res.stdout)
	if !slices.Equal(l.names(), []string{"code_mode"}) {
		t.Fatalf("names = %v, want [code_mode]", l.names())
	}
	var desc string
	if err := json.Unmarshal(l.get("code_mode")["description"], &desc); err != nil {
		t.Fatal(err)
	}
	return desc
}

// declares reports whether a code_mode description declares the tool name.
func declares(desc, name string) bool { return strings.Contains(desc, "def "+name+"(") }

// declaresShell reports whether a code_mode description declares execute and
// whether it declares run_command.
func declaresShell(desc string) (execute, runCommand bool) {
	return declares(desc, "execute"), declares(desc, "run_command")
}

func TestTheAllowlistRunsTheProgramsItNames(t *testing.T) {
	needPOSIX(t)
	dir := sampleTree(t)
	if e, r := declaresShell(codeModeDescription(t, testEnv(), "--dir", dir, "--allow", "echo,pwd")); !e || !r {
		t.Fatalf("with --allow echo,pwd code_mode declares execute %v, run_command %v", e, r)
	}
	out := output(t, script(t, dir, `print(run_command(argv=["echo", "hi"])["output"])
print(run_command(argv=["pwd"])["output"])
print(execute(command="echo there")["output"])`, "--allow", "echo,pwd"))
	for _, w := range []string{"hi", "there", resolvedDir(dir)} {
		if !strings.Contains(out, w) {
			t.Errorf("the output lacks %q:\n%s", w, out)
		}
	}
}

func TestAProgramOffTheAllowlistIsBlocked(t *testing.T) {
	needPOSIX(t)
	dir := sampleTree(t)
	for _, c := range []struct {
		name, call, detail string
	}{
		{"run_command of touch", `run_command(argv=["touch", "made.txt"])`, "touch"},
		{"execute of touch", `execute(command="touch made.txt")`, "touch"},
		{"a shell operator", `execute(command="echo a; touch made.txt")`, "shell operator"},
	} {
		t.Run(c.name, func(t *testing.T) {
			out := output(t, script(t, dir, `r = `+c.call+`
print(r.error if is_error(r) else "ok")
print(r.detail if is_error(r) else "")
print(run_command(argv=["echo", "a"])["output"])`, "--allow", "echo"))
			got := strings.SplitN(out, "\n", 3)
			if len(got) < 3 || got[0] != "blocked_by_policy" || !strings.Contains(got[1], c.detail) || !strings.HasPrefix(got[2], "a") {
				t.Fatalf("output = %q, want blocked_by_policy naming %q, then echo's output", out, c.detail)
			}
			if _, err := os.Stat(filepath.Join(dir, "made.txt")); err == nil {
				t.Fatal("the blocked command ran")
			}
		})
	}
}

func TestWithoutAnAllowlistThereIsNoShell(t *testing.T) {
	needPOSIX(t)
	touch := `run_command(argv=["touch", "made.txt"])`
	for _, c := range []struct {
		name string
		args []string
		env  []string
	}{
		{"no --allow", nil, nil},
		{`--allow ""`, []string{"--allow", ""}, nil},
		{`CODEBOX_ALLOW=""`, nil, []string{"CODEBOX_ALLOW="}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := sampleTree(t)
			if e, r := declaresShell(codeModeDescription(t, testEnv(c.env...), append([]string{"--dir", dir}, c.args...)...)); e || r {
				t.Fatalf("code_mode declares execute %v, run_command %v", e, r)
			}
			if got := scriptIn(t, testEnv(c.env...), dir, touch, c.args...); got.OK {
				t.Fatalf("a script calling run_command succeeded: %s", got.Text)
			}
			if _, err := os.Stat(filepath.Join(dir, "made.txt")); err == nil {
				t.Fatal("run_command ran without an allowlist")
			}
		})
	}
	dir := sampleTree(t)
	if got := script(t, dir, touch, "--allow", "touch"); !got.OK {
		t.Fatalf("with --allow touch: %s %s", got.Error, got.Detail)
	}
	if _, err := os.Stat(filepath.Join(dir, "made.txt")); err != nil {
		t.Fatalf("with --allow touch the file was not made: %v", err)
	}
}

func TestTheShellGetsNoCodeboxVariable(t *testing.T) {
	needPOSIX(t)
	tok := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tok, []byte("tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := testEnv("CODEBOX_GIT_TOKEN_FILE="+tok, "CODEBOX_ALLOW=env", "CODEBOX_X=1", "GITHUB_TOKEN=gh-secret", "ANTHROPIC_API_KEY=sk-fake")
	out := output(t, scriptIn(t, env, sampleTree(t), `print(run_command(argv=["env"])["output"])`))
	if !strings.Contains(out, "PATH=") {
		t.Fatalf("the shell's environment has no PATH:\n%s", out)
	}
	for _, w := range []string{"CODEBOX_", tok, "gh-secret", "ANTHROPIC_API_KEY"} {
		if strings.Contains(out, w) {
			t.Errorf("the shell's environment holds %q:\n%s", w, out)
		}
	}
}

func TestGitMayNotBeAllowed(t *testing.T) {
	dir := sampleTree(t)
	const (
		flagLine = "codebox tools: --allow: git is served by the git tools"
		envLine  = "codebox tools: CODEBOX_ALLOW (--allow): git is served by the git tools"
	)
	for _, c := range []struct {
		name string
		args []string
		env  []string
		want string // "" when it is served
	}{
		{"git", []string{"--allow", "git"}, nil, flagLine},
		{"a path to git", []string{"--allow", "go,/usr/bin/git"}, nil, flagLine},
		{"the variable", nil, []string{"CODEBOX_ALLOW=git"}, envLine},
		{"git in capitals", []string{"--allow", "GIT"}, nil, flagLine},
		{"git.exe", []string{"--allow", `C:\Git\bin\git.exe`}, nil, flagLine},
		{"gitk", []string{"--allow", "gitk"}, nil, ""},
		{"github-cli", []string{"--allow", "github-cli"}, nil, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			res := runIn(t, "", testEnv(c.env...), append([]string{"tools", "--dir", dir}, c.args...)...)
			if c.want == "" {
				if res.exit != 0 {
					t.Fatalf("exit %d, stderr %s", res.exit, res.stderr)
				}
				return
			}
			if res.exit != 2 || res.stdout != "" || res.stderr != c.want+"\n" {
				t.Fatalf("exit %d, stdout %q, stderr %q; want 2 and %q", res.exit, res.stdout, res.stderr, c.want)
			}
		})
	}
}

func TestTheFileToolsRefuseTheGitDirectory(t *testing.T) {
	files := sampleFiles()
	files[".gitignore"] = "*.log\n"
	files["x.git/f.txt"] = "not git\n"
	dir := newGitRepo(t, files).dir
	if err := os.Symlink(".git", filepath.Join(dir, "meta")); err != nil {
		t.Skipf("symbolic links: %v", err)
	}
	config, err := os.ReadFile(filepath.Join(dir, ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	calls := []string{
		`read_file(path=".git/config")`,
		`read_file(path=".GIT/config")`,
		`read_file(path="./sub/../.git/HEAD")`,
		`read_file(path="` + filepath.ToSlash(filepath.Join(dir, ".git", "HEAD")) + `")`,
		`read_file(path="meta/config")`,
		`write_file(path=".git/hooks/pre-commit", content="exit 1")`,
		`edit_file(path=".git/config", edits=[{"old_string": "[core]", "new_string": "[core]\n\thooksPath = x"}])`,
		`list_files(path=".git")`,
		`find_files(pattern="*", path=".git")`,
		`search_files(pattern="x", path=".git")`,
		`file_outline(path=".git/config")`,
		`find_symbol(name="x", path=".git")`,
		`find_references(name="x", path=".git")`,
	}
	if runtime.GOOS != "windows" {
		calls = append(calls, `code_search(query="x", path=".git")`)
	}
	for _, call := range calls {
		t.Run(call, func(t *testing.T) {
			out := output(t, script(t, dir, `r = `+call+`
print(r.error if is_error(r) else "ok")
print(r.detail if is_error(r) else "")`))
			got := strings.SplitN(out, "\n", 2)
			if len(got) < 2 || got[0] != "blocked_by_policy" || !strings.Contains(got[1], "is inside .git; use the git tools") {
				t.Fatalf("output = %q, want blocked_by_policy and the reason", out)
			}
		})
	}
	if _, err := os.Stat(filepath.Join(dir, ".git", "hooks", "pre-commit")); err == nil {
		t.Fatal("a hook was written")
	}
	if after, err := os.ReadFile(filepath.Join(dir, ".git", "config")); err != nil || !bytes.Equal(after, config) {
		t.Fatalf(".git/config changed: %v\n%s", err, after)
	}
	out := output(t, script(t, dir, `for r in [read_file(path=".gitignore"), list_files(path="x.git")]:
    print("error" if is_error(r) else "ok")`))
	if out != "ok\nok\n" && strings.TrimSpace(out) != "ok\nok" {
		t.Fatalf("reading .gitignore and listing x.git: %q, want ok twice", out)
	}
}
