package main

import (
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strconv"
	"strings"
	"time"
)

// everyFlag are the flags every command takes, in the order the usage lists
// them; callFlags are call's own and serveFlags serve's.
var (
	everyFlag = []string{"dir", "tools", "read-only", "index-dir", "allow", "protect", "remotes",
		"git-token-file", "git-ca-file", "author-name", "author-email", "script-timeout", "script-max-calls",
		"clone-url", "ref"}
	callFlags  = []string{"request", "timeout"}
	serveFlags = []string{"listen", "token-file"}
)

const (
	// defaultScriptTimeout bounds a script's wall time when --script-timeout
	// is absent.
	defaultScriptTimeout = 10 * time.Minute
	// defaultScriptMaxCalls bounds a script's tool calls when
	// --script-max-calls is absent.
	defaultScriptMaxCalls = 50
)

// textFlag is one flag's value as given, on the command line or by its
// variable. Every flag is a string, so a value flag cannot read is refused by
// codebox in one line rather than by package flag with the usage.
type textFlag struct {
	value   string
	set     bool // given on the command line
	fromEnv bool // given by its variable
	boolean bool // --name alone means true
}

func (f *textFlag) String() string     { return f.value }
func (f *textFlag) Set(v string) error { f.value, f.set = v, true; return nil }
func (f *textFlag) IsBoolFlag() bool   { return f.boolean }

// envName is the variable that gives a flag its value when the command line
// does not: CODEBOX_ and the name upper-cased, - as _.
func envName(name string) string {
	return "CODEBOX_" + strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
}

// commandLine is a command's flags, read from its arguments and then from
// the environment.
type commandLine struct {
	mode  string
	flags map[string]*textFlag
}

// readCommandLine parses args for mode and applies the environment to every
// flag the command line leaves out. A flag the command does not define or a
// stray argument prints the usage and is errUsage.
func readCommandLine(mode string, args []string, stderr io.Writer) (*commandLine, error) {
	names := everyFlag
	switch mode {
	case "call":
		names = append(append([]string(nil), everyFlag...), callFlags...)
	case "serve":
		names = append(append([]string(nil), everyFlag...), serveFlags...)
	}
	c := &commandLine{mode: mode, flags: map[string]*textFlag{}}
	fs := flag.NewFlagSet(mode, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	for _, n := range names {
		f := &textFlag{boolean: n == "read-only"}
		c.flags[n] = f
		fs.Var(f, n, "")
	}
	if err := fs.Parse(args); err != nil {
		fmt.Fprintf(stderr, "codebox %s: %v\n\n%s", mode, err, usage)
		return nil, errUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "codebox %s: unexpected argument %q\n\n%s", mode, strings.Join(fs.Args(), " "), usage)
		return nil, errUsage
	}
	for n, f := range c.flags {
		if f.set {
			continue
		}
		if v, ok := os.LookupEnv(envName(n)); ok {
			f.value, f.fromEnv = v, true
		}
	}
	return c, nil
}

// given reports whether name was given, on the command line or by its
// variable, and its value.
func (c *commandLine) given(name string) (string, bool) {
	f := c.flags[name]
	return f.value, f.set || f.fromEnv
}

// label names where name's value came from, for a refusal: --name, or
// CODEBOX_NAME (--name) for a value from the environment.
func (c *commandLine) label(name string) string {
	if f := c.flags[name]; f != nil && !f.set && f.fromEnv {
		return fmt.Sprintf("%s (--%s)", envName(name), name)
	}
	return "--" + name
}

// refuse is the one-line refusal of name's value.
func (c *commandLine) refuse(name, format string, args ...any) error {
	return refuseValue(c.mode, c.label(name), format, args...)
}

// refuseValue is the one-line refusal of the value of the flag label names,
// in mode.
func refuseValue(mode, label, format string, args ...any) error {
	return &refusal{fmt.Sprintf("codebox %s: %s: %s", mode, label, fmt.Sprintf(format, args...))}
}

// isGit reports whether program names git: its last path segment, either
// separator splitting it, is git ignoring case, with or without .exe, as a
// case-insensitive file system or Windows would run it.
func isGit(program string) bool {
	base := program[strings.LastIndexAny(program, `/\`)+1:]
	return strings.TrimSuffix(strings.ToLower(base), ".exe") == "git"
}

// list is a list flag's value: nil when absent, else its comma-separated
// entries trimmed, empty ones dropped, so a list given as "" is empty and not
// nil.
func (c *commandLine) list(name string) []string {
	v, ok := c.given(name)
	if !ok {
		return nil
	}
	out := []string{}
	for _, e := range strings.Split(v, ",") {
		if e = strings.TrimSpace(e); e != "" {
			out = append(out, e)
		}
	}
	return out
}

// settings checks the command line and returns what it asks for. The checks
// run in one order, and the first that fails is the refusal: the served
// directory, the values, the token and CA files, and for call the request.
// Nothing is built or created here; the index directory is checked by open,
// last.
func (c *commandLine) settings() (settings, error) {
	s := settings{mode: c.mode, labels: map[string]string{}}
	for n := range c.flags {
		s.labels[n] = c.label(n)
	}
	if err := c.checkDir(&s); err != nil {
		return s, err
	}
	if err := c.values(&s); err != nil {
		return s, err
	}
	if err := c.files(&s); err != nil {
		return s, err
	}
	if c.mode == "call" {
		p, _ := c.given("request")
		req, err := readRequest(p)
		if err != nil {
			return s, err
		}
		s.request = req
	}
	return s, nil
}

// checkDir resolves the served directory, the working directory when --dir is
// absent or empty, and refuses one that does not exist or is not a directory;
// with --clone-url one that does not exist is accepted, since the clone
// creates it. workspace.Open accepts a root that does not exist, so this runs
// first.
func (c *commandLine) checkDir(s *settings) error {
	s.dir, _ = c.given("dir")
	if s.dir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return &refusal{fmt.Sprintf("codebox %s: the working directory: %v", c.mode, err)}
		}
		s.dir = wd
	}
	_, cloning := c.given("clone-url")
	fi, err := os.Stat(s.dir)
	switch {
	case errors.Is(err, fs.ErrNotExist) && cloning:
		// The clone creates it, once the refusals have passed.
		return nil
	case errors.Is(err, fs.ErrNotExist):
		return c.refuse("dir", "%s does not exist", s.dir)
	case err != nil:
		return c.refuse("dir", "%s: %v", s.dir, unwrapPath(err))
	case !fi.IsDir():
		return c.refuse("dir", "%s is not a directory", s.dir)
	}
	return nil
}

// values reads the flags whose values have a form: the boolean, the two
// script limits and call's timeout, and the lists.
func (c *commandLine) values(s *settings) error {
	if v, ok := c.given("read-only"); ok {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return c.refuse("read-only", "%q is not true or false", v)
		}
		s.readOnly = b
	}
	s.scriptTimeout = defaultScriptTimeout
	if v, ok := c.given("script-timeout"); ok {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return c.refuse("script-timeout", "must be a positive duration such as 30s or 10m, not %q", v)
		}
		s.scriptTimeout = d
	}
	s.scriptMaxCalls = defaultScriptMaxCalls
	if v, ok := c.given("script-max-calls"); ok {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return c.refuse("script-max-calls", "must be a positive integer, not %q", v)
		}
		s.scriptMaxCalls = n
	}
	if c.mode == "call" {
		s.timeout = defaultTimeout
		if v, ok := c.given("timeout"); ok {
			d, err := time.ParseDuration(v)
			if err != nil || d <= 0 {
				return c.refuse("timeout", "must be a positive duration such as 30s or 10m, not %q", v)
			}
			s.timeout = d
		}
	}
	s.tools = c.list("tools")
	s.allow = c.list("allow")
	for _, a := range s.allow {
		if isGit(a) {
			return c.refuse("allow", "git is served by the git tools")
		}
	}
	s.protect = c.list("protect")
	for _, p := range s.protect {
		if _, err := path.Match(p, ""); err != nil {
			return c.refuse("protect", "%q is not a branch pattern: %v", p, err)
		}
	}
	s.remotes = c.list("remotes")
	if v, ok := c.given("index-dir"); ok {
		s.indexDir = &v
	}
	s.authorName, _ = c.given("author-name")
	s.authorEmail, _ = c.given("author-email")
	if v, ok := c.given("clone-url"); ok {
		if problem := cloneURLProblem(v); problem != "" {
			return c.refuse("clone-url", "%s", problem)
		}
		s.cloneURL = v
	}
	if v, ok := c.given("ref"); ok {
		if _, cloning := c.given("clone-url"); !cloning {
			return c.refuse("ref", "needs --clone-url")
		}
		s.ref = v
	}
	if c.mode == "serve" {
		s.listen = defaultListen
		if v, ok := c.given("listen"); ok {
			s.listen = v
		}
	}
	return nil
}

// files reads the token file and the CA file. The token is the file's content
// with surrounding white space trimmed; the CA file must hold at least one PEM
// certificate. A refusal names the flag and the path, never the content.
func (c *commandLine) files(s *settings) error {
	if p, _ := c.given("git-token-file"); p != "" {
		b, err := os.ReadFile(p)
		if err != nil {
			return c.refuse("git-token-file", "cannot read %s: %v", p, unwrapPath(err))
		}
		if s.token = strings.TrimSpace(string(b)); s.token == "" {
			return c.refuse("git-token-file", "%s is empty", p)
		}
	}
	if p, _ := c.given("git-ca-file"); p != "" {
		b, err := os.ReadFile(p)
		if err != nil {
			return c.refuse("git-ca-file", "cannot read %s: %v", p, unwrapPath(err))
		}
		if !holdsCertificate(b) {
			return c.refuse("git-ca-file", "%s holds no PEM certificate", p)
		}
		s.caBundle = b
	}
	if c.mode == "serve" {
		return c.serveToken(s)
	}
	return nil
}

// serveToken reads the bearer token serve's clients must present: the content
// of --token-file, trimmed, when it is given; else the value of CODEBOX_TOKEN
// when that is set; else none. A token file that cannot be read or is empty,
// and a CODEBOX_TOKEN set to the empty string, are refused: an empty secret is
// a mistake, not a choice to serve without one. A refusal never holds the
// token.
func (c *commandLine) serveToken(s *settings) error {
	if p, ok := c.given("token-file"); ok {
		b, err := os.ReadFile(p)
		if err != nil {
			return c.refuse("token-file", "cannot read %s: %v", p, unwrapPath(err))
		}
		if s.serveToken = strings.TrimSpace(string(b)); s.serveToken == "" {
			return c.refuse("token-file", "%s is empty", p)
		}
		return nil
	}
	if v, ok := os.LookupEnv(tokenVariable); ok {
		if v == "" {
			return &refusal{fmt.Sprintf("codebox %s: %s is set but empty", c.mode, tokenVariable)}
		}
		s.serveToken = v
	}
	return nil
}

// holdsCertificate reports whether b holds a PEM block of type CERTIFICATE.
func holdsCertificate(b []byte) bool {
	for {
		var block *pem.Block
		block, b = pem.Decode(b)
		if block == nil {
			return false
		}
		if block.Type == "CERTIFICATE" {
			return true
		}
	}
}

// unwrapPath is err without the operation and path a *fs.PathError adds, so a
// refusal that names the path does not name it twice.
func unwrapPath(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}
