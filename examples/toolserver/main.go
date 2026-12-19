// Command toolserver shows codebox, the command that serves one directory
// through code_mode alone, as another harness or a relay uses it:
//
//	cd examples/toolserver && go run .
//
// It builds the command, writes a sample project to a temporary directory,
// lists what is served (code_mode, whose description declares every tool a
// script can call), works through an MCP session on the command's stdin and
// stdout with one script that searches, edits and searches again, then makes
// single calls from request files, as a relay that cannot hold a session
// does. It runs offline, with no API key, and removes what it wrote.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	agentmcp "github.com/agent-fox-dev/agentkit-go/mcp"
	"github.com/agent-fox-dev/agentkit-go/wire"
)

func main() {
	if err := run(os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "toolserver:", err)
		os.Exit(1)
	}
}

func run(out io.Writer) error {
	tmp, err := os.MkdirTemp("", "codebox-toolserver-example-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)

	// The command is a tool of this module (the `tool` line of go.mod), so
	// the go command builds it at the version this module requires.
	bin := filepath.Join(tmp, "codebox")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if b, err := exec.Command("go", "build", "-o", bin, "github.com/agent-fox-dev/agentkit-go/cmd/codebox").CombinedOutput(); err != nil {
		return fmt.Errorf("building codebox: %v\n%s", err, b)
	}
	dir := filepath.Join(tmp, "sample")
	for name, body := range sample {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			return err
		}
	}

	// 1. The served tools, as a relay answers tools/list: code_mode alone,
	// its description declaring the functions a script can call.
	names, desc, err := listTools(bin, dir)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "codebox serves %s\n", strings.Join(names, ", "))
	search := strings.Contains(desc, "def code_search(")
	if !search {
		fmt.Fprintln(out, "code_search is not served on this platform; the searches are left out")
	}

	// 2. A session, as a harness beside the directory holds one.
	if err := session(out, bin, dir, search); err != nil {
		return err
	}

	// 3. Single calls, one process each, as a relay that can only start a
	// process and read its output makes them.
	script := `files = parallel([call(read_file, path=p) for p in ["a.go", "b.go", "c.go"]])
print("read", len(files), "files")
result = len(files)`
	res, err := call(bin, dir, map[string]any{"name": "code_mode", "input": map[string]any{"script": script}})
	if err != nil {
		return err
	}
	if !res.OK {
		return fmt.Errorf("code_mode: %s: %s", res.Error, res.Detail)
	}
	fmt.Fprintf(out, "call: code_mode %s\n", firstLine(res.Text))
	res, err = call(bin, dir, map[string]any{"name": "no_such_tool"})
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "call: an unknown tool is a result too: ok=%v error=%s\n", res.OK, res.Error)

	fmt.Fprintln(out, "toolserver example completed successfully")
	return nil
}

// listTools runs `codebox tools` and returns the names it lists, and the
// description of code_mode.
func listTools(bin, dir string) ([]string, string, error) {
	b, err := exec.Command(bin, "tools", "--dir", dir).Output()
	if err != nil {
		return nil, "", fmt.Errorf("codebox tools: %v", err)
	}
	var defs []struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	if err := json.Unmarshal(b, &defs); err != nil {
		return nil, "", err
	}
	var names []string
	var desc string
	for _, d := range defs {
		names = append(names, d.Name)
		if d.Name == "code_mode" {
			desc = d.Description
		}
	}
	return names, desc, nil
}

// session starts `codebox mcp`, connects AgentKit's MCP client to its
// stdin and stdout, and runs one code_mode script that searches, edits a file
// and searches again, then closes the session and waits for the command to
// exit.
func session(out io.Writer, bin, dir string, search bool) error {
	cmd := exec.Command(bin, "mcp", "--dir", dir)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _, _ = io.Copy(io.Discard, bufio.NewReader(stderr)) }() // the command's logs
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	conn, err := agentmcp.Connect(ctx, agentmcp.ServerConfig{Name: "codebox", Timeout: time.Minute},
		agentmcp.NewPipeTransport(stdout, stdin, wire.Defaults()), agentmcp.ConnectionOptions{})
	if err != nil {
		_ = cmd.Process.Kill()
		return fmt.Errorf("connecting to codebox mcp: %v", err)
	}
	// The script prints the first file each search finds, one line each.
	script := `r = edit_file(path="b.go", edits=[{"old_string": "func Other() int { return 2 }", "new_string": "func Other() int { return 2 } // fresh_marker"}])
if is_error(r):
    fail(r.error + ": " + r.detail)
print("edited b.go")`
	if search {
		script = `def first(query):
    r = code_search(query=query)
    if is_error(r):
        fail(r.error + ": " + r.detail)
    hits = r["files"]
    return hits[0]["path"] if hits else "nothing"
print(first("needle"))
` + script + `
print(first("fresh_marker"))`
	}
	text, err := callText(ctx, conn, "code_mode", map[string]any{"script": script})
	if err != nil {
		return err
	}
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if search && len(lines) >= 3 {
		fmt.Fprintf(out, "session: code_search for needle found %s\n", lines[0])
		fmt.Fprintf(out, "session: after edit_file, code_search for fresh_marker found %s\n", lines[2])
	} else {
		fmt.Fprintf(out, "session: %s\n", lines[0])
	}
	_ = conn.Close()
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("codebox mcp: %v", err)
	}
	fmt.Fprintln(out, "session: closed; codebox exited 0")
	return nil
}

// callText is the text of one tools/call, or an error for a failed call.
func callText(ctx context.Context, conn *agentmcp.ServerConnection, name string, args map[string]any) (string, error) {
	res, err := conn.Call(ctx, name, args)
	if err != nil {
		return "", fmt.Errorf("%s: %v", name, err)
	}
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*agentmcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	if res.IsError {
		return "", fmt.Errorf("%s failed: %s", name, b.String())
	}
	return b.String(), nil
}

// result is what `codebox call` writes.
type result struct {
	OK     bool   `json:"ok"`
	Error  string `json:"error"`
	Detail string `json:"detail"`
	Text   string `json:"text"`
}

// call writes req to a request file and runs `codebox call` on it.
func call(bin, dir string, req map[string]any) (result, error) {
	f, err := os.CreateTemp("", "codebox-toolserver-example-request-*.json")
	if err != nil {
		return result{}, err
	}
	defer os.Remove(f.Name())
	if err := json.NewEncoder(f).Encode(req); err != nil {
		_ = f.Close()
		return result{}, err
	}
	if err := f.Close(); err != nil {
		return result{}, err
	}
	b, err := exec.Command(bin, "call", "--dir", dir, "--request", f.Name()).Output()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return result{}, fmt.Errorf("codebox call: exit %d: %s", ee.ExitCode(), ee.Stderr)
	}
	if err != nil {
		return result{}, err
	}
	var res result
	return res, json.Unmarshal(b, &res)
}

// firstLine is the first line of s.
func firstLine(s string) string {
	l, _, _ := strings.Cut(s, "\n")
	return l
}
