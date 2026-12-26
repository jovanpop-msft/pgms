package tui

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// A document is deleted once it is done with, and what survives it is the
// pointers. This walks every .md file and every Go comment for a `*.md` path
// and fails on one that does not resolve, so a deletion is caught when it is
// made (gossms's D1).
var (
	docPathRe = regexp.MustCompile(`[A-Za-z0-9_][A-Za-z0-9_./-]*\.md`)
	urlRe     = regexp.MustCompile(`https?://\S+`)

	// siblingRepos are the checkouts beside this one a document may cite, as
	// "~/go/<repo>/<path>".
	siblingRepos = []string{"pgmo", "tuikit", "gokit", "gotuipic", "gossms", "gosmo"}
)

// suffixMatch reports whether any tracked file's path ends in ref — the form a
// document uses when it names another from its package root, such as
// "guide/rules.md" for internal/cli/agent/guide/rules.md.
func suffixMatch(root, ref string) bool {
	found := false
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || found {
			return nil
		}
		if d.IsDir() {
			if name := d.Name(); name == ".git" {
				return fs.SkipDir
			}
			return nil
		}
		if rel, err := filepath.Rel(root, path); err == nil && strings.HasSuffix(filepath.ToSlash(rel), "/"+ref) {
			found = true
		}
		return nil
	})
	return found
}

func TestNoDanglingDocReference(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	// Reported once per (source, target) pair; the same dead path is cited
	// from several files and each citation is its own edit.
	report := func(rel, ref string, line int) {
		t.Errorf("%s:%d: references %s, which does not exist — replace the pointer with the "+
			"fact it was pointing at, in the document that now owns it", rel, line, ref)
	}
	check := func(rel, ref string, line int) {
		// A sibling repo's document ("~/go/pgmo/CLAUDE.md") resolves against
		// the checkout beside this one, when it is there.
		if rest, ok := strings.CutPrefix(ref, "go/"); ok {
			repo, path, _ := strings.Cut(rest, "/")
			if slices.Contains(siblingRepos, repo) {
				sibling := filepath.Join(root, "..", repo)
				if _, err := os.Stat(sibling); err != nil {
					return
				}
				if _, err := os.Stat(filepath.Join(sibling, path)); err != nil {
					report(rel, ref, line)
				}
				return
			}
		}
		if _, err := os.Stat(filepath.Join(root, ref)); err == nil {
			return
		}
		// Also allow a path written relative to the citing file's directory,
		// and one written from a package root ("guide/rules.md").
		if _, err := os.Stat(filepath.Join(root, filepath.Dir(rel), ref)); err == nil {
			return
		}
		if suffixMatch(root, ref) {
			return
		}
		report(rel, ref, line)
	}

	scanText := func(rel, text string) {
		for i, line := range strings.Split(text, "\n") {
			// A URL's own path is the remote repo's business, not this tree's.
			line = urlRe.ReplaceAllString(line, " ")
			for _, ref := range docPathRe.FindAllString(line, -1) {
				check(rel, ref, i+1)
			}
		}
	}

	// Sources whose dead paths are the point, with the reason. Each must still
	// exist, so an entry cannot outlive the file it excuses.
	exemptSource := map[string]string{
		"CHANGELOG.md": "history; the paths it names were real when the entry was written",
	}
	for rel := range exemptSource {
		if _, err := os.Stat(filepath.Join(root, rel)); err != nil {
			t.Errorf("%s is exempt but no longer exists; drop the entry", rel)
		}
	}

	fset := token.NewFileSet()
	checkedMD, checkedGo := 0, 0
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			// todo/ is scratch, not source.
			if name := d.Name(); name == ".git" || name == "todo" {
				return fs.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		switch {
		case strings.HasSuffix(path, ".md"):
			if _, ok := exemptSource[rel]; ok {
				return nil
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			checkedMD++
			scanText(rel, string(src))
		case strings.HasSuffix(path, ".go"):
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			f, err := parser.ParseFile(fset, path, src, parser.ParseComments)
			if err != nil {
				return err
			}
			checkedGo++
			for _, group := range f.Comments {
				for _, c := range group.List {
					line := fset.Position(c.Pos()).Line
					text := urlRe.ReplaceAllString(c.Text, " ")
					for _, ref := range docPathRe.FindAllString(text, -1) {
						// In Go comments only a path counts: a bare
						// "readme.md" in a file-dialog test is a fixture
						// name, not a citation.
						if strings.Contains(ref, "/") {
							check(rel, ref, line)
						}
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checkedMD == 0 || checkedGo == 0 {
		t.Fatalf("walked %d .md and %d .go files; the root is wrong and this test proves nothing",
			checkedMD, checkedGo)
	}
}
