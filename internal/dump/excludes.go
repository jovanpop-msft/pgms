package dump

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/radix29/pgmo"
)

// excludes.go is the check pg_dump lacks: its --strict-names covers the
// included patterns alone, so an exclude pattern matching nothing leaves in
// the dump what it was to keep out, without a word.

// HasExcludes reports whether o has an exclude pattern for UnmatchedExcludes
// to check.
func (o DumpOptions) HasExcludes() bool {
	return hasPattern(o.ExcludeSchemas) || hasPattern(o.ExcludeTables) || hasPattern(o.ExcludeTableData)
}

// excludePattern is one pattern checked: its flag as an included one, and
// what it matches ("schema", "table").
type excludePattern struct{ flag, kind, pattern string }

// excludePatterns are o's exclude patterns, each once.
func (o DumpOptions) excludePatterns() []excludePattern {
	var out []excludePattern
	add := func(flag, kind string, patterns []string) {
		for _, p := range patterns {
			e := excludePattern{flag, kind, strings.TrimSpace(p)}
			if e.pattern != "" && !slices.Contains(out, e) {
				out = append(out, e)
			}
		}
	}
	add("--schema=", "schema", o.ExcludeSchemas)
	add("--table=", "table", o.ExcludeTables)
	add("--table=", "table", o.ExcludeTableData)
	return out
}

// UnmatchedExcludes is a sentence for each of o's exclude patterns that
// matches nothing in dbName of the cluster co connects to. pg_dump itself
// matches them, by its own rules: run with them as included ones under
// --strict-names it fails naming the first that matches nothing, and is run
// again without that one; once it goes on to read the catalog they all match,
// and it is stopped, before it has locked a table. Nothing is written.
func (c *Client) UnmatchedExcludes(ctx context.Context, co pgmo.ConnectionOptions, dbName string, o DumpOptions) ([]string, error) {
	cur := *c
	c = &cur
	c.Tool = PgDump
	co.Database = dbName
	var unmatched []string
	for left := o.excludePatterns(); len(left) > 0; {
		i, err := c.firstUnmatched(ctx, co, left, o.encodingArgs())
		if err != nil {
			return nil, err
		}
		if i < 0 {
			break
		}
		unmatched = append(unmatched, fmt.Sprintf("No %s matches the exclude pattern %s.", left[i].kind, left[i].pattern))
		left = slices.Delete(left, i, i+1)
	}
	return unmatched, nil
}

// firstUnmatched is the index of the pattern pg_dump says matches nothing, -1
// when each matches something. encoding is the dump's encodingArgs.
func (c *Client) firstUnmatched(ctx context.Context, co pgmo.ConnectionOptions, patterns []excludePattern, encoding []string) (int, error) {
	args := append([]string{"--schema-only", "--strict-names", "--verbose"}, encoding...)
	for _, p := range patterns {
		args = append(args, p.flag+p.pattern)
	}
	run, stop := context.WithCancel(ctx)
	defer stop()
	cmd, files, err := c.command(run, co, args)
	if err != nil {
		return -1, err
	}
	defer files.remove()
	matched := false
	var warnings []string
	msgs, err := c.runVerbose(cmd, files, func(line string) {
		// "reading extensions", the first step after the patterns.
		if strings.HasPrefix(line, "reading ") {
			matched = true
			stop()
		}
	}, &warnings)
	switch {
	case ctx.Err() != nil:
		return -1, ctx.Err()
	case matched || err == nil:
		return -1, nil
	}
	for i, p := range patterns {
		want := fmt.Sprintf(`no matching %ss were found for pattern "%s"`, p.kind, p.pattern)
		if slices.Contains(msgs.errs, want) {
			return i, nil
		}
	}
	if msg := msgs.failure(); msg != "" {
		return -1, fmt.Errorf("%s: %s", c, msg)
	}
	return -1, fmt.Errorf("%s: %w", c, err)
}
