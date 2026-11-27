package main

import (
	"context"
	"path"
	"strings"
)

// Ignore is a repository's .coda/ignore: paths the owner reviews, which Coda
// never comments on. A line ending in / covers everything under that folder;
// any other line is a pattern matched against the path or its file name.
type Ignore []string

// readIgnore reads .coda/ignore from the base, so a pull request cannot
// exempt its own files.
func readIgnore(ctx context.Context, dir, base string) Ignore {
	out, err := git(ctx, dir, "show", base+":.coda/ignore")
	if err != nil {
		return nil
	}
	var ig Ignore
	for line := range strings.Lines(out) {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			ig = append(ig, line)
		}
	}
	return ig
}

func (ig Ignore) Match(file string) bool {
	for _, p := range ig {
		if folder, ok := strings.CutSuffix(p, "/"); ok {
			if strings.HasPrefix(file, folder+"/") {
				return true
			}
			continue
		}
		if ok, _ := path.Match(p, file); ok {
			return true
		}
		if ok, _ := path.Match(p, path.Base(file)); ok {
			return true
		}
	}
	return false
}
