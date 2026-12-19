package gittools

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-git/v5/plumbing"

	"github.com/agent-fox-dev/agentkit-go/tools"
)

type statusFile struct {
	Path     string `json:"path"`
	Staged   string `json:"staged"`
	Worktree string `json:"worktree"`
}

type statusData struct {
	Branch   string       `json:"branch"`
	Head     string       `json:"head"`
	Detached bool         `json:"detached"`
	Files    []statusFile `json:"files"`
}

type filePatch struct {
	Path    string `json:"path"`
	OldPath string `json:"old_path"`
	Status  string `json:"status"`
	Patch   string `json:"patch"`
}

type diffData struct {
	Files     []filePatch `json:"files"`
	Truncated bool        `json:"truncated"`
}

func TestStatus_ReportsEachChangedPath(t *testing.T) {
	f := newFixture(t)
	f.commit("c1", map[string]string{".gitignore": "build/\n", "a.txt": "a\n", "b.txt": "b\n"})
	f.write("a.txt", "a2\n")
	f.stage("a.txt")
	f.write("b.txt", "b2\n")
	f.write("c.txt", "c\n")
	f.write("build/x", "x\n")
	r := f.open(testOptions())

	res := ok(t, call(t, r, "git_status", nil))
	got := data[statusData](t, res)
	want := []statusFile{{"a.txt", "M", " "}, {"b.txt", " ", "M"}, {"c.txt", "?", "?"}}
	if !slices.Equal(got.Files, want) {
		t.Errorf("files = %q, want %q", got.Files, want)
	}
	if got.Branch != "main" || got.Detached || got.Head != f.head() {
		t.Errorf("branch %q detached %v head %s; want main, attached, %s", got.Branch, got.Detached, got.Head, f.head())
	}
	if lines := strings.Split(res.Text, "\n"); !slices.Equal(lines, []string{"M  a.txt", " M b.txt", "?? c.txt"}) {
		t.Errorf("Text lines = %q", lines)
	}

	f.detach(plumbing.NewHash(f.head()))
	got = data[statusData](t, ok(t, call(t, r, "git_status", nil)))
	if got.Branch != "" || !got.Detached || got.Head != f.head() {
		t.Errorf("detached: branch %q detached %v head %s", got.Branch, got.Detached, got.Head)
	}

	g := newFixture(t)
	g.commit("c1", map[string]string{"e.txt": "e\n"})
	g.write("d.txt", "d\n")
	g.stage("d.txt")
	g.remove("e.txt")
	got = data[statusData](t, ok(t, call(t, g.open(testOptions()), "git_status", nil)))
	if want := []statusFile{{"d.txt", "A", " "}, {"e.txt", " ", "D"}}; !slices.Equal(got.Files, want) {
		t.Errorf("files = %q, want %q", got.Files, want)
	}
}

// tenLines is a file of the lines l1 to l10 with line 5 replaced by five.
func tenLines(five string) string {
	var b strings.Builder
	for i := 1; i <= 10; i++ {
		if i == 5 {
			fmt.Fprintf(&b, "%s\n", five)
			continue
		}
		fmt.Fprintf(&b, "l%d\n", i)
	}
	return b.String()
}

// changedLines are the lines of a patch that begin with - or + and are not
// its --- or +++ header.
func changedLines(patch string) []string {
	var out []string
	for _, l := range strings.Split(patch, "\n") {
		if strings.HasPrefix(l, "---") || strings.HasPrefix(l, "+++") {
			continue
		}
		if strings.HasPrefix(l, "-") || strings.HasPrefix(l, "+") {
			out = append(out, l)
		}
	}
	return out
}

func TestDiff_BetweenTwoSides(t *testing.T) {
	f := newFixture(t)
	c1 := f.commit("c1", map[string]string{"a.txt": tenLines("old")})
	c2 := f.commit("c2", map[string]string{"a.txt": tenLines("mid")})
	f.write("a.txt", tenLines("idx"))
	f.stage("a.txt")
	f.write("a.txt", tenLines("wt"))
	r := f.open(testOptions())

	for _, tc := range []struct {
		name string
		in   map[string]any
		want []string
	}{
		{"no input", nil, []string{"-mid", "+wt"}},
		{"head to index", map[string]any{"from": "HEAD", "to": "index"}, []string{"-mid", "+idx"}},
		{"index to worktree", map[string]any{"from": "index", "to": "worktree"}, []string{"-idx", "+wt"}},
		{"two commits", map[string]any{"from": c1.String(), "to": c2.String()}, []string{"-old", "+mid"}},
		{"worktree to head", map[string]any{"from": "worktree", "to": "HEAD"}, []string{"-wt", "+mid"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := ok(t, call(t, r, "git_diff", tc.in))
			d := data[diffData](t, res)
			if len(d.Files) != 1 || d.Files[0].Path != "a.txt" || d.Files[0].Status != "M" || d.Files[0].OldPath != "" {
				t.Fatalf("files = %+v, want a.txt modified", d.Files)
			}
			p := d.Files[0].Patch
			for _, s := range []string{"--- a/a.txt\n", "+++ b/a.txt\n", "@@ -2,7 +2,7 @@",
				" l2\n l3\n l4\n", " l6\n l7\n l8\n"} {
				if !strings.Contains(p, s) {
					t.Errorf("patch lacks %q:\n%s", s, p)
				}
			}
			if got := changedLines(p); !slices.Equal(got, tc.want) {
				t.Errorf("changed lines = %q, want %q", got, tc.want)
			}
			if d.Truncated || res.Text != p {
				t.Errorf("truncated %v, Text == patch %v", d.Truncated, res.Text == p)
			}
		})
	}

	g := newFixture(t)
	g1 := g.commit("c1", map[string]string{"keep.txt": "k\n", "gone.txt": "g\n", "old.txt": "one\ntwo\nthree\nfour\n"})
	g2 := g.commit("c2", map[string]string{"old.txt": deleted, "new.txt": "one\ntwo\nthree\nfour\n"})
	g.write("added.txt", "a\n")
	g.stage("added.txt")
	g.remove("gone.txt")
	g.write("untracked.txt", "u\n")
	rg := g.open(testOptions())
	for _, tc := range []struct {
		name string
		in   map[string]any
		want []filePatch // path, old path and status only
	}{
		{"a staged new file", map[string]any{"from": "HEAD", "to": "index"}, []filePatch{{Path: "added.txt", Status: "A"}}},
		{"a deleted file, no untracked", map[string]any{"from": "HEAD", "to": "worktree"},
			[]filePatch{{Path: "added.txt", Status: "A"}, {Path: "gone.txt", Status: "D"}}},
		{"a rename between commits", map[string]any{"from": g1.String(), "to": g2.String()},
			[]filePatch{{Path: "new.txt", OldPath: "old.txt", Status: "R"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := data[diffData](t, ok(t, call(t, rg, "git_diff", tc.in)))
			var got []filePatch
			for _, fp := range d.Files {
				if fp.Patch == "" && fp.Status != "R" {
					t.Errorf("%s has no patch", fp.Path)
				}
				got = append(got, filePatch{Path: fp.Path, OldPath: fp.OldPath, Status: fp.Status})
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("files = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// xLines is n lines of 63 x and a newline.
func xLines(n int) string {
	return strings.Repeat(strings.Repeat("x", 63)+"\n", n)
}

func TestDiff_TruncatesAtTheByteLimit(t *testing.T) {
	limit := tools.DefaultByteLimit
	marker := fmt.Sprintf("[diff truncated at %d bytes]", limit)
	f := newFixture(t)
	f.commit("empty", map[string]string{"a.txt": "", "b.txt": "", "c.txt": ""})
	r := f.open(testOptions())
	diff := func() (diffData, string) {
		t.Helper()
		res := ok(t, call(t, r, "git_diff", nil))
		return data[diffData](t, res), res.Text
	}
	// full is the patch of one file filled with content while the others
	// are empty, which is never truncated.
	full := func(name, content string) int {
		t.Helper()
		for _, n := range []string{"a.txt", "b.txt", "c.txt"} {
			f.write(n, "")
		}
		f.write(name, content)
		d, _ := diff()
		if len(d.Files) != 1 || d.Truncated {
			t.Fatalf("one file alone: %+v", d)
		}
		return len(d.Files[0].Patch)
	}
	fill := func(a, b, c string) {
		f.write("a.txt", a)
		f.write("b.txt", b)
		f.write("c.txt", c)
	}

	la, lb, lc := full("a.txt", xLines(400)), full("b.txt", xLines(360)), full("c.txt", xLines(80))
	if la+lb > limit || la+lb+lc <= limit {
		t.Fatalf("fixture sizes %d %d %d against %d", la, lb, lc, limit)
	}
	fill(xLines(400), xLines(360), xLines(80))
	d, text := diff()
	if len(d.Files) != 3 || d.Files[0].Patch == "" || d.Files[1].Patch == "" || d.Files[2].Patch != "" || !d.Truncated {
		t.Fatalf("want a and b kept, c emptied, truncated: %+v", d.Truncated)
	}
	if d.Files[2].Path != "c.txt" || d.Files[2].Status != "M" {
		t.Errorf("c.txt is still listed with its status: %+v", d.Files[2])
	}
	if kept := len(d.Files[0].Patch) + len(d.Files[1].Patch); kept > limit {
		t.Errorf("kept %d bytes, over %d", kept, limit)
	}
	if !strings.HasSuffix(text, "\n"+marker) || !strings.HasPrefix(text, d.Files[0].Patch+d.Files[1].Patch) {
		t.Errorf("Text does not end with the marker line after the kept patches: ...%q", text[max(0, len(text)-80):])
	}

	fill(xLines(400), xLines(360), "")
	if d, text := diff(); len(d.Files) != 2 || d.Truncated || d.Files[0].Patch == "" || d.Files[1].Patch == "" || strings.Contains(text, marker) {
		t.Errorf("two files within the limit: truncated %v", d.Truncated)
	}

	fill(xLines(400), xLines(480), xLines(80))
	if d, _ := diff(); !d.Truncated || d.Files[0].Patch == "" || d.Files[1].Patch != "" || d.Files[2].Patch != "" {
		t.Errorf("no file after the first emptied one is kept: truncated %v", d.Truncated)
	}

	// The boundary: b's patch is a fixed header plus its one line.
	base := full("b.txt", "y\n") - len("y\n")
	line := strings.Repeat("y", limit-la-base-1) + "\n"
	fill(xLines(400), line, "")
	if d, _ := diff(); d.Truncated || len(d.Files[0].Patch)+len(d.Files[1].Patch) != limit {
		t.Errorf("exactly at the limit: truncated %v, total %d", d.Truncated, len(d.Files[0].Patch)+len(d.Files[1].Patch))
	}
	fill(xLines(400), "y"+line, "")
	if d, _ := diff(); !d.Truncated || d.Files[1].Patch != "" {
		t.Errorf("one byte over the limit: truncated %v", d.Truncated)
	}
}

type logCommit struct {
	SHA     string `json:"sha"`
	Author  string `json:"author"`
	Email   string `json:"email"`
	Date    string `json:"date"`
	Subject string `json:"subject"`
}

type logData struct {
	Commits   []logCommit `json:"commits"`
	Truncated bool        `json:"truncated"`
}

func TestLog_ListsCommitsNewestFirst(t *testing.T) {
	f := newFixture(t)
	times := map[string]time.Time{}
	for i := 1; i <= 600; i++ {
		file := "f.txt"
		if i%10 == 0 {
			file = "docs/x.md"
		}
		when := t0.Add(time.Duration(i) * time.Minute)
		h := f.commitAt(fmt.Sprintf("commit %d", i), map[string]string{file: fmt.Sprintf("%d\n", i)}, when)
		times[h.String()] = when
	}
	r := f.open(testOptions())
	for _, tc := range []struct {
		name      string
		in        map[string]any
		want      int
		truncated bool
	}{
		{"default", nil, 20, true},
		{"5", map[string]any{"max_count": 5}, 5, true},
		{"1", map[string]any{"max_count": 1}, 1, true},
		{"0", map[string]any{"max_count": 0}, 20, true},
		{"-1", map[string]any{"max_count": -1}, 20, true},
		{"501", map[string]any{"max_count": 501}, 500, true},
		{"500", map[string]any{"max_count": 500}, 500, true},
		{"path 100", map[string]any{"path": "docs/x.md", "max_count": 100}, 60, false},
		{"path 60", map[string]any{"path": "docs/x.md", "max_count": 60}, 60, false},
		{"path 59", map[string]any{"path": "docs/x.md", "max_count": 59}, 59, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := ok(t, call(t, r, "git_log", tc.in))
			d := data[logData](t, res)
			if len(d.Commits) != tc.want || d.Truncated != tc.truncated {
				t.Fatalf("%d commits, truncated %v; want %d, %v", len(d.Commits), d.Truncated, tc.want, tc.truncated)
			}
			if tc.in["path"] == nil && d.Commits[0].SHA != f.head() {
				t.Errorf("first commit %s, want HEAD %s", d.Commits[0].SHA, f.head())
			}
			var lines []string
			for i, c := range d.Commits {
				when := times[c.SHA]
				if i > 0 && !when.Before(times[d.Commits[i-1].SHA]) {
					t.Fatalf("commit %d is not older than the one before", i)
				}
				if c.Author != fixtureName || c.Email != fixtureEmail || c.Date != when.Format(time.RFC3339) || !strings.HasPrefix(c.Subject, "commit ") {
					t.Fatalf("commit %d = %+v", i, c)
				}
				lines = append(lines, c.SHA[:8]+" "+c.Subject)
			}
			if res.Text != strings.Join(lines, "\n") {
				t.Errorf("Text = %q", res.Text)
			}
		})
	}

	g := newFixture(t)
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	// Author times run backwards, so only the commit time gives the order.
	authored := func(m int) time.Time { return at(9 - m) }
	c0 := g.commitTimes("C0", map[string]string{"c.txt": "0\n"}, authored(0), at(0))
	g.branch("b", c0)
	g.checkout("b")
	g.commitTimes("B1", map[string]string{"b.txt": "1\n"}, authored(1), at(1))
	b3 := g.commitTimes("B3", map[string]string{"b.txt": "3\n"}, authored(3), at(3))
	g.checkout("main")
	g.commitTimes("M2", map[string]string{"m.txt": "2\n"}, authored(2), at(2))
	m4 := g.commitTimes("M4", map[string]string{"m.txt": "4\n"}, authored(4), at(4))
	g.write("b.txt", "3\n")
	g.stage("b.txt")
	g.commitMerge("M5", at(5), m4, b3)
	d := data[logData](t, ok(t, call(t, g.open(testOptions()), "git_log", nil)))
	var subjects []string
	for _, c := range d.Commits {
		subjects = append(subjects, c.Subject)
	}
	if want := []string{"M5", "M4", "B3", "M2", "B1", "C0"}; !slices.Equal(subjects, want) {
		t.Errorf("subjects = %v, want %v", subjects, want)
	}
	if len(d.Commits) > 2 && d.Commits[2].Date != authored(3).Format(time.RFC3339) {
		t.Errorf("B3's date = %s, want its author date %s", d.Commits[2].Date, authored(3).Format(time.RFC3339))
	}
}

type showData struct {
	SHA       string      `json:"sha"`
	Author    string      `json:"author"`
	Email     string      `json:"email"`
	Date      string      `json:"date"`
	Message   string      `json:"message"`
	Parents   []string    `json:"parents"`
	Files     []filePatch `json:"files"`
	Truncated bool        `json:"truncated"`
	Ref       string      `json:"ref"`
	Path      string      `json:"path"`
	Content   string      `json:"content"`
}

func TestShow_ACommitOrAFile(t *testing.T) {
	f := newFixture(t)
	c1 := f.commit("c1: add a", map[string]string{"a.txt": "one\n"})
	c2 := f.commit("c2: change a\n\nwith a body", map[string]string{"a.txt": "two\n"})
	when2 := t0.Add(2 * time.Minute).Format(time.RFC3339)
	r := f.open(testOptions())

	res := ok(t, call(t, r, "git_show", map[string]any{"ref": c2.String()}))
	d := data[showData](t, res)
	if d.SHA != c2.String() || !slices.Equal(d.Parents, []string{c1.String()}) ||
		d.Author != fixtureName || d.Email != fixtureEmail || d.Date != when2 || d.Message != "c2: change a\n\nwith a body" {
		t.Errorf("commit = %+v", d)
	}
	if len(d.Files) != 1 || d.Files[0].Path != "a.txt" || d.Files[0].Status != "M" ||
		!slices.Equal(changedLines(d.Files[0].Patch), []string{"-one", "+two"}) || d.Truncated {
		t.Fatalf("files = %+v", d.Files)
	}
	head := "commit " + c2.String() + "\nAuthor: " + fixtureName + " <" + fixtureEmail + ">\nDate: " + when2 +
		"\n\nc2: change a\n\nwith a body\n\n"
	if res.Text != head+d.Files[0].Patch {
		t.Errorf("Text = %q, want %q", res.Text, head+d.Files[0].Patch)
	}

	res = ok(t, call(t, r, "git_show", map[string]any{"ref": c1.String(), "path": "a.txt"}))
	if d := data[showData](t, res); d.Content != "one\n" || d.Path != "a.txt" || d.Ref != c1.String() || res.Text != "one\n" {
		t.Errorf("file = %+v, Text %q", d, res.Text)
	}

	d = data[showData](t, ok(t, call(t, r, "git_show", map[string]any{"ref": c1.String()})))
	if len(d.Parents) != 0 || len(d.Files) != 1 || d.Files[0].Status != "A" || !slices.Equal(changedLines(d.Files[0].Patch), []string{"+one"}) {
		t.Errorf("root commit = %+v", d)
	}

	c3 := f.commit("c3: big", map[string]string{"a.txt": xLines(400), "b.txt": xLines(360), "c.txt": xLines(80)})
	res = ok(t, call(t, r, "git_show", map[string]any{"ref": c3.String()}))
	d = data[showData](t, res)
	if len(d.Files) != 3 || d.Files[0].Patch == "" || d.Files[1].Patch == "" || d.Files[2].Patch != "" || !d.Truncated {
		t.Errorf("a big commit is truncated as a diff is: truncated %v", d.Truncated)
	}
	if marker := fmt.Sprintf("[diff truncated at %d bytes]", tools.DefaultByteLimit); !strings.HasSuffix(res.Text, marker) {
		t.Errorf("git_show Text ends %q, want the marker %q", res.Text[max(0, len(res.Text)-60):], marker)
	}
}

type blameLine struct {
	Line   int    `json:"line"`
	SHA    string `json:"sha"`
	Author string `json:"author"`
	Date   string `json:"date"`
	Text   string `json:"text"`
}

func TestBlame_AttributesEachLine(t *testing.T) {
	f := newFixture(t)
	c1 := f.commit("c1", map[string]string{"a.txt": "x\ny\nz\n"}).String()
	c2 := f.commit("c2", map[string]string{"a.txt": "x\nY\nz\n"}).String()
	r := f.open(testOptions())
	date := func(sha string) string {
		if sha == c1 {
			return t0.Add(time.Minute).Format(time.RFC3339)
		}
		return t0.Add(2 * time.Minute).Format(time.RFC3339)
	}

	res := ok(t, call(t, r, "git_blame", map[string]any{"path": "a.txt"}))
	d := data[struct {
		Path  string      `json:"path"`
		Ref   string      `json:"ref"`
		Lines []blameLine `json:"lines"`
	}](t, res)
	want := []blameLine{{1, c1, fixtureName, date(c1), "x"}, {2, c2, fixtureName, date(c2), "Y"}, {3, c1, fixtureName, date(c1), "z"}}
	if !slices.Equal(d.Lines, want) || d.Path != "a.txt" {
		t.Errorf("lines = %+v, want %+v", d.Lines, want)
	}
	if want := c1[:8] + " 1\tx\n" + c2[:8] + " 2\tY\n" + c1[:8] + " 3\tz"; res.Text != want {
		t.Errorf("Text = %q, want %q", res.Text, want)
	}

	d2 := data[struct {
		Lines []blameLine `json:"lines"`
	}](t, ok(t, call(t, r, "git_blame", map[string]any{"path": "a.txt", "start": 2, "end": 9})))
	if !slices.Equal(d2.Lines, want[1:]) {
		t.Errorf("lines 2 to 9 = %+v, want %+v", d2.Lines, want[1:])
	}
}

func TestShowAndBlame_RefuseAMissingPath(t *testing.T) {
	f := newFixture(t)
	before := f.commit("c1", map[string]string{"b.txt": "b\n"}).String()
	f.commit("c2", map[string]string{"a.txt": "a\n"})
	r := f.open(testOptions())
	for _, tc := range []struct {
		tool, path, ref string
		in              map[string]any
	}{
		{"git_show", "nope.txt", "HEAD", map[string]any{"ref": "HEAD", "path": "nope.txt"}},
		{"git_blame", "nope.txt", "HEAD", map[string]any{"path": "nope.txt"}},
		{"git_blame", "a.txt", before, map[string]any{"path": "a.txt", "ref": before}},
	} {
		res := call(t, r, tc.tool, tc.in)
		if res.OK || res.Error != "not_found" || !strings.Contains(res.Detail, tc.path) || !strings.Contains(res.Detail, tc.ref) {
			t.Errorf("%s %v = %+v, want not_found naming %s and %s", tc.tool, tc.in, res, tc.path, tc.ref)
		}
	}
	ok(t, call(t, r, "git_blame", map[string]any{"path": "a.txt"}))
}

func TestReads_RefuseAnUnknownRef(t *testing.T) {
	f := newFixture(t)
	f.commit("c1", map[string]string{"a.txt": "a\n"})
	f.commit("c2", map[string]string{"a.txt": "b\n"})
	r := f.open(testOptions())
	for _, tc := range []struct {
		tool string
		in   func(ref string) map[string]any
	}{
		{"git_diff", func(ref string) map[string]any { return map[string]any{"from": ref} }},
		{"git_diff", func(ref string) map[string]any { return map[string]any{"to": ref} }},
		{"git_log", func(ref string) map[string]any { return map[string]any{"ref": ref} }},
		{"git_show", func(ref string) map[string]any { return map[string]any{"ref": ref} }},
		{"git_blame", func(ref string) map[string]any { return map[string]any{"path": "a.txt", "ref": ref} }},
	} {
		res := call(t, r, tc.tool, tc.in("nope"))
		if res.OK || res.Error != "unknown_ref" || !strings.Contains(res.Detail, "nope") {
			t.Errorf("%s %v = %+v, want unknown_ref naming nope", tc.tool, tc.in("nope"), res)
		}
		ok(t, call(t, r, tc.tool, tc.in("HEAD~1")))
	}
}

func TestReads_KeepARemoteURLInTheirContent(t *testing.T) {
	f := newFixture(t)
	content := "clone it with: git clone " + offline + "\n"
	f.commit("docs: how to clone "+offline, map[string]string{"README.md": content})
	f.addRemote("origin", offline)
	r := f.open(testOptions())
	if res := ok(t, call(t, r, "git_show", map[string]any{"path": "README.md"})); res.Text != content {
		t.Errorf("git_show Text = %q, want the file's content %q", res.Text, content)
	}
	if res := ok(t, call(t, r, "git_log", nil)); !strings.Contains(res.Text, offline) {
		t.Errorf("git_log Text = %q, want the subject with its URL", res.Text)
	}
}
