package main

import (
	"context"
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
	"github.com/agent-fox-dev/agentkit-go/gittools"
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
	// cloneURL and ref are --clone-url and --ref: the repository to clone into
	// dir at start-up, "" for none, and what to check out, "" for the remote's
	// default branch.
	cloneURL, ref string
	// listen and serveToken are serve's: the address to listen on, and the
	// bearer token its clients must present, "" for none.
	listen     string
	serveToken string
}

// refuse is the one-line refusal of a flag's value.
func (s settings) refuse(name, format string, args ...any) error {
	return refuseValue(s.mode, s.labels[name], format, args...)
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

// writable probes the paths codebox must write, before anything is cloned,
// indexed or served: the temporary directory always, and --dir unless
// --read-only spares it, which it does not with --clone-url, since the clone
// writes --dir. A clone's missing --dir is created first; the directories
// created are returned, so a clone that fails removes them. A path that
// cannot be written is the one line naming it, exit 1.
func (s settings) writable() ([]string, error) {
	tmp := os.TempDir()
	if err := probe(tmp); err != nil {
		return nil, unwritable(tmp, err)
	}
	if s.readOnly && s.cloneURL == "" {
		return nil, nil
	}
	var created []string
	if s.cloneURL != "" {
		var err error
		if created, err = makeDir(s.dir); err != nil {
			removeCreated(created)
			return nil, unwritable(s.dir, err)
		}
	}
	if err := probe(s.dir); err != nil {
		removeCreated(created)
		return nil, unwritable(s.dir, err)
	}
	return created, nil
}

// unwritable is the failure of a path codebox must write and cannot.
func unwritable(path string, err error) error {
	return fmt.Errorf("codebox: %s cannot be written: %v", filepath.Clean(path), unwrapPath(err))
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

// readOnlyGit are the git tools --read-only keeps: those that only read.
var readOnlyGit = []string{"git_status", "git_diff", "git_log", "git_show", "git_blame"}

// keptReadOnly reports whether --read-only keeps the tool name.
func keptReadOnly(name string) bool {
	switch {
	case name == "write_file", name == "edit_file", isShell(name):
		return false
	case strings.HasPrefix(name, "git_"):
		return slices.Contains(readOnlyGit, name)
	}
	return true
}

// choose is the part of names, the tools codebox can bind in serving order,
// that --tools and --read-only both keep. A --tools entry that names no tool
// of names is refused, listing them, and code_mode is accepted and changes
// nothing; a selection that keeps nothing is refused too.
func (s settings) choose(names []string) ([]string, error) {
	for _, n := range s.tools {
		if n != "code_mode" && !slices.Contains(names, n) {
			return nil, s.refuse("tools", "names no tool %s; the tools are %s", n, strings.Join(names, ", "))
		}
	}
	var chosen []string
	for _, n := range names {
		if (s.tools == nil || slices.Contains(s.tools, n)) && (!s.readOnly || keptReadOnly(n)) {
			chosen = append(chosen, n)
		}
	}
	if len(chosen) == 0 {
		return nil, s.noneSelected()
	}
	return chosen, nil
}

// noneSelected is the refusal of a selection that leaves nothing to bind.
func (s settings) noneSelected() error {
	return s.refuse("tools", "no tool is selected: --tools and --read-only leave nothing to bind")
}

// newIndex builds the code_search index of a workspace, kept under indexDir
// when it is not empty. It is a variable so a test can stand in for a
// platform where zoekt does not run.
var newIndex = func(ws *workspace.Workspace, indexDir string) (tools.Index, error) {
	return codesearch.New(ws, codesearch.Options{IndexDir: indexDir})
}

// served is what a command serves: the runner over code_mode, the index it
// holds open, and the audit that records its calls.
type served struct {
	runner *agentkit.Runner
	index  tools.Index
	audit  *audit
}

// close releases the index, which removes its temporary directory.
func (s *served) close() {
	if s.index != nil {
		_ = s.index.Close()
	}
}

// open builds what every command serves: code_mode alone, bound to the tools
// --tools and --read-only choose, in serving order: the tools of tools.For
// (execute and run_command only when --allow names a program), then
// code_search, then the git tools. It runs behind codebox's guard (newGuard),
// which sees the calls a script makes, under the script limits of
// --script-timeout and --script-max-calls. The shell tools run with the
// process's environment as tools.ReducedEnv reduces it, without any CODEBOX_
// variable.
//
// The git tools and the selection are checked before the index directory is
// probed, since a remote the git tools cannot serve and a --tools entry that
// names no tool are refusals; the selection is checked by name, code_search
// counted where the platform may not serve it. A platform without zoekt gets
// code_mode without code_search and one line on stderr. What an operator
// would otherwise have to guess about the git tools is said on stderr last,
// when nothing can be refused any more, followed by the audit's codebox start
// record.
//
// With --clone-url a --dir that already holds a clone of it is served as it
// is, said once nothing can be refused. Otherwise the refusals run first, the
// git tools' against a fresh empty directory and --remotes against origin,
// then the refusal of a --dir that holds something else, then the index
// directory's probe, and only then the clone, until ctx ends, after which the
// git tools open over it.
//
// In every mode the paths codebox writes are probed right before the index
// directory, so a path that cannot be written leaves no index directory and
// nothing cloned or served.
func open(ctx context.Context, s settings, stderr io.Writer) (*served, error) {
	held, cloning := s.cloneState()
	a := newAudit(stderr, sessionOf(s.mode))
	var err error
	late := &lateIndex{}
	var repo *gittools.Repo
	// The tools are named over servedDir; a clone names them over an empty
	// directory, since --dir holds nothing yet and a workspace over a
	// directory that does not exist cannot resolve its path's links.
	servedDir := s.dir
	if cloning {
		var empty string
		if empty, err = os.MkdirTemp("", "codebox-tools-"); err != nil {
			return nil, unwritable(os.TempDir(), err)
		}
		defer func() { _ = os.RemoveAll(empty) }()
		servedDir = empty
		repo, err = s.preCloneGit(empty)
	} else {
		repo, err = s.openGit(late, a.refChange)
	}
	if err != nil {
		return nil, err
	}
	ws, opts, chosen, err := s.selection(servedDir, repo)
	if err != nil {
		return nil, err
	}
	if cloning {
		if err := s.refuseOccupied(); err != nil {
			return nil, err
		}
	}

	created, err := s.writable()
	if err != nil {
		return nil, err
	}
	indexDir, err := s.storeDir(stderr)
	if err != nil {
		removeCreated(created)
		return nil, err
	}
	if held {
		s.sayHeld(stderr)
	}
	if cloning {
		if repo, err = s.cloneAndOpen(ctx, created, late, a.refChange, stderr); err != nil {
			return nil, err
		}
		if ws, err = workspace.Open(s.dir, workspaceOptions); err != nil {
			return nil, fmt.Errorf("codebox: opening %s: %v", s.dir, err)
		}
	}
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
	out := &served{index: opts.Index, audit: a}
	all, err := tools.For(ws, opts)
	if err != nil {
		out.close()
		return nil, fmt.Errorf("codebox: the tools: %v", err)
	}
	all = append(all, repo.Tools()...)
	bound := slices.DeleteFunc(all, func(t core.Tool) bool { return !slices.Contains(chosen, t.Name) })
	if len(bound) == 0 {
		out.close()
		return nil, s.noneSelected()
	}
	cm, _, err := codemode.New(bound, codemode.Options{MaxTimeout: s.scriptTimeout, MaxCalls: s.scriptMaxCalls})
	if err != nil {
		out.close()
		return nil, fmt.Errorf("codebox: code_mode: %v", err)
	}
	out.runner, err = agentkit.NewRunner(a.toolset([]core.Tool{cm}, newGuard(ws, s.allow)))
	if err != nil {
		out.close()
		return nil, fmt.Errorf("codebox: the runner: %v", err)
	}
	s.gitNotices(repo, stderr)
	a.start(versionFrom(buildInfo()), s.mode, s.dir, toolNames(bound), s.allow, repo.Protected(), repo.Remotes())
	return out, nil
}

// selection opens the workspace over dir and checks the --tools and
// --read-only selection, by name, against what codebox serves: the built-in
// tools (the shell tools only with --allow), code_search, counted where the
// platform may not serve it, and repo's git tools. It creates nothing.
func (s settings) selection(dir string, repo *gittools.Repo) (*workspace.Workspace, tools.Options, []string, error) {
	opts := tools.Options{Env: tools.ReducedEnv(os.Environ(), "CODEBOX_")}
	ws, err := workspace.Open(dir, workspaceOptions)
	if err != nil {
		return nil, opts, nil, fmt.Errorf("codebox: opening %s: %v", s.dir, err)
	}
	builtin, err := tools.For(ws, opts)
	if err != nil {
		return nil, opts, nil, fmt.Errorf("codebox: the tools: %v", err)
	}
	if len(s.allow) == 0 {
		builtin = slices.DeleteFunc(builtin, func(t core.Tool) bool { return isShell(t.Name) })
	}
	names := append(toolNames(builtin), "code_search")
	names = append(names, toolNames(repo.Tools())...)
	chosen, err := s.choose(names)
	if err != nil {
		return nil, opts, nil, err
	}
	return ws, opts, chosen, nil
}

// workspaceOptions open the workspace without git's global excludes, so no
// HOME, XDG_CONFIG_HOME or git configuration changes what the tools see: only
// the ignore files in the tree apply, the same for every operator.
var workspaceOptions = workspace.Options{Ignore: workspace.NoGlobalExcludes()}

// toolNames are the names of ts, in order.
func toolNames(ts []core.Tool) []string {
	names := make([]string, 0, len(ts))
	for _, t := range ts {
		names = append(names, t.Name)
	}
	return names
}
