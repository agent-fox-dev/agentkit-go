package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	agentkit "github.com/agent-fox-dev/agentkit-go"
	"github.com/agent-fox-dev/agentkit-go/codemode"
	"github.com/agent-fox-dev/agentkit-go/codesearch"
	"github.com/agent-fox-dev/agentkit-go/core"
	"github.com/agent-fox-dev/agentkit-go/internal/pathutil"
	"github.com/agent-fox-dev/agentkit-go/tools"
	"github.com/agent-fox-dev/agentkit-go/workspace"
)

// settings are what a command's flags ask for, checked.
type settings struct {
	mode string
	// labels name, for each flag, where its value came from: --name, or
	// CODEBOX_NAME (--name) for a value from the environment.
	labels map[string]string
	dir    string
	// tools is --tools as a list, nil when the flag is absent.
	tools    []string
	readOnly bool
	// indexDir is --index-dir as given, nil when the flag is absent.
	indexDir *string
	// allow, protect and remotes are lists, nil when their flag is absent.
	allow, protect, remotes []string
	// token is the content of --git-token-file, trimmed; caBundle the
	// content of --git-ca-file.
	token                   string
	caBundle                []byte
	authorName, authorEmail string
	scriptTimeout           time.Duration
	scriptMaxCalls          int
	// request and timeout are call's.
	request request
	timeout time.Duration
}

// refuse is the one-line refusal of a flag's value.
func (s settings) refuse(name, format string, args ...any) error {
	return &refusal{fmt.Sprintf("codebox %s: %s: %s", s.mode, s.labels[name], fmt.Sprintf(format, args...))}
}

// storeDir is the index directory --index-dir (or CODEBOX_INDEX_DIR) names,
// absolute, or "" when it names none: then the index lives in a temporary
// directory removed when the process ends. One that is the served directory
// or lies inside it, after resolving symbolic links, is a refusal, so an index
// is never checkpointed or committed with the work; nothing is created then.
// One that cannot be created or written is said once on stderr, and the
// process keeps a temporary index.
func (s settings) storeDir(stderr io.Writer) (string, error) {
	if s.indexDir == nil || *s.indexDir == "" {
		return "", nil
	}
	v := *s.indexDir
	abs, err := filepath.Abs(v)
	if err != nil {
		return "", s.refuse("index-dir", "%s: %v", v, err)
	}
	served, err := filepath.EvalSymlinks(s.dir)
	if err != nil {
		served = s.dir
	}
	if pathutil.Within(served, pathutil.ResolveExisting(abs)) {
		return "", s.refuse("index-dir", "the index directory %s must be outside the served directory %s", v, s.dir)
	}
	if err := probe(abs); err != nil {
		fmt.Fprintf(stderr, "codebox: the index directory %s cannot be written, so the index is temporary for this process: %v\n", abs, err)
		return "", nil
	}
	return abs, nil
}

// probe creates dir when it is missing and writes and removes a file in it.
func probe(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".codebox-probe-*")
	if err != nil {
		return err
	}
	_ = f.Close()
	return os.Remove(f.Name())
}

// refusal is a command line the command will not serve: a flag value it
// cannot read, a file it cannot use, a tool selection that names no tool or
// leaves none. It exits 2.
type refusal struct{ msg string }

func (r *refusal) Error() string { return r.msg }

// exitCode is the status for an error from open: 2 for a refusal, 1 for a
// failure to build what was asked for.
func exitCode(err error) int {
	var r *refusal
	if errors.As(err, &r) {
		return 2
	}
	return 1
}

// writes are the tools --read-only leaves out.
var writes = []string{"write_file", "edit_file", "execute", "run_command"}

// choose is the part of all, in its order, that --tools and --read-only both
// allow, and whether code_mode is served over it: when --tools is absent or
// names it, and at least one other tool is served.
func (s settings) choose(all []core.Tool) ([]core.Tool, bool, error) {
	var names []string
	for _, t := range all {
		names = append(names, t.Name)
	}
	known := append(slices.Clone(names), "code_mode")
	var named []string
	if s.tools != nil {
		for _, n := range s.tools {
			if !slices.Contains(known, n) {
				return nil, false, s.refuse("tools", "names no tool %q; the tools are %s", n, strings.Join(known, ", "))
			}
			named = append(named, n)
		}
	}
	var chosen []core.Tool
	for _, t := range all {
		if s.tools != nil && !slices.Contains(named, t.Name) {
			continue
		}
		if s.readOnly && slices.Contains(writes, t.Name) {
			continue
		}
		chosen = append(chosen, t)
	}
	codeMode := (s.tools == nil || slices.Contains(named, "code_mode")) && len(chosen) > 0
	if len(chosen) == 0 {
		return nil, false, s.refuse("tools", "no tool is selected: --tools and --read-only leave nothing to serve")
	}
	return chosen, codeMode, nil
}

// newIndex builds the code_search index of a workspace, kept under indexDir
// when it is not empty. It is a variable so a test can stand in for a
// platform where zoekt does not run.
var newIndex = func(ws *workspace.Workspace, indexDir string) (tools.Index, error) {
	return codesearch.New(ws, codesearch.Options{IndexDir: indexDir})
}

// served is what a command serves: the runner over the tool set, and the index
// it holds open.
type served struct {
	runner *agentkit.Runner
	index  tools.Index
}

// close releases the index, which removes its temporary directory.
func (s *served) close() {
	if s.index != nil {
		_ = s.index.Close()
	}
}

// open builds the tool set every command serves, in serving order: the tools
// of tools.For, then code_search, then the git tools, then code_mode bound to
// exactly the others that are served, behind a runner that allows every call.
// --tools and --read-only choose from the set. The shell tools are served
// only when --allow names a program, and run with the process's environment
// as tools.ReducedEnv reduces it, without any CODEBOX_ variable. A platform without zoekt gets the set without code_search and
// one line on stderr. The git tools are built before the index directory is
// checked, since a remote they cannot serve is a refusal, and see the index
// once it is built; what they would otherwise leave an operator to guess is
// said on stderr last, when nothing can be refused any more.
func open(s settings, stderr io.Writer) (*served, error) {
	late := &lateIndex{}
	repo, err := s.openGit(late)
	if err != nil {
		return nil, err
	}
	indexDir, err := s.storeDir(stderr)
	if err != nil {
		return nil, err
	}
	ws, err := workspace.Open(s.dir, workspace.Options{})
	if err != nil {
		return nil, fmt.Errorf("codebox: opening %s: %v", s.dir, err)
	}
	opts := tools.Options{Env: tools.ReducedEnv(os.Environ(), "CODEBOX_")}
	idx, err := newIndex(ws, indexDir)
	switch {
	case errors.Is(err, codesearch.ErrUnsupported):
		fmt.Fprintln(stderr, "codebox: code_search is not served: zoekt does not run on this platform")
	case err != nil:
		return nil, fmt.Errorf("codebox: the code_search index: %v", err)
	default:
		opts.Index = idx
		late.set(idx)
	}
	out := &served{index: opts.Index}
	ts, err := tools.For(ws, opts)
	if err != nil {
		out.close()
		return nil, fmt.Errorf("codebox: the tools: %v", err)
	}
	if len(s.allow) == 0 {
		ts = slices.DeleteFunc(ts, func(t core.Tool) bool { return isShell(t.Name) })
	}
	ts = append(ts, repo.Tools()...)
	ts, codeMode, err := s.choose(ts)
	if err != nil {
		out.close()
		return nil, err
	}
	if codeMode {
		cm, _, err := codemode.New(ts, codemode.Options{})
		if err != nil {
			out.close()
			return nil, fmt.Errorf("codebox: code_mode: %v", err)
		}
		ts = append(ts, cm)
	}
	out.runner, err = agentkit.NewRunner(agentkit.Toolset{Tools: ts, Guard: newGuard(ws, s.allow)})
	if err != nil {
		out.close()
		return nil, fmt.Errorf("codebox: the runner: %v", err)
	}
	s.gitNotices(repo, stderr)
	return out, nil
}
