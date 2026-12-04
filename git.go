package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// Repos keeps one bare clone per repository under its directory, shared by
// every review of that repository.
type Repos struct {
	Dir   string
	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

func (rs *Repos) lock(repo string) *sync.Mutex {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if rs.locks == nil {
		rs.locks = map[string]*sync.Mutex{}
	}
	if rs.locks[repo] == nil {
		rs.locks[repo] = &sync.Mutex{}
	}
	return rs.locks[repo]
}

// Checkout fetches head and base and adds a worktree at head. Fetching a
// commit a force-push dropped would fail, so callers check others with has.
// The returned function removes the worktree.
func (rs *Repos) Checkout(ctx context.Context, c *Client, head, base string) (dir string, done func(), err error) {
	l := rs.lock(c.Repo)
	l.Lock()
	defer l.Unlock()
	bare := filepath.Join(rs.Dir, "repos", c.Repo+".git")
	if _, err := os.Stat(bare); err != nil {
		if _, err := git(ctx, "", "init", "--quiet", "--bare", bare); err != nil {
			return "", nil, err
		}
	}
	url := "https://x-access-token:" + c.Token + "@github.com/" + c.Repo + ".git"
	var missing []string
	for _, sha := range []string{head, base} {
		if !has(ctx, bare, sha) {
			missing = append(missing, sha)
		}
	}
	if len(missing) > 0 {
		if _, err := git(ctx, bare, append([]string{"fetch", "--quiet", url}, missing...)...); err != nil {
			return "", nil, err
		}
	}
	if err := os.MkdirAll(filepath.Join(rs.Dir, "work"), 0o755); err != nil {
		return "", nil, err
	}
	dir, err = os.MkdirTemp(filepath.Join(rs.Dir, "work"), "coda-")
	if err != nil {
		return "", nil, err
	}
	if _, err := git(ctx, bare, "worktree", "add", "--quiet", "--detach", dir, head); err != nil {
		return "", nil, err
	}
	return dir, func() {
		l.Lock()
		defer l.Unlock()
		git(context.Background(), bare, "worktree", "remove", "--force", dir)
	}, nil
}

func has(ctx context.Context, dir, sha string) bool {
	_, err := git(ctx, dir, "cat-file", "-e", sha+"^{commit}")
	return err == nil
}

func isAncestor(ctx context.Context, dir, a, b string) bool {
	if !has(ctx, dir, a) {
		return false
	}
	_, err := git(ctx, dir, "merge-base", "--is-ancestor", a, b)
	return err == nil
}

// sameChange reports whether heads a and b change the same thing against
// base, as a rebase that touched nothing of the change's own leaves them.
func sameChange(ctx context.Context, dir, base, a, b string) bool {
	id := func(head string) string {
		diff, err := git(ctx, dir, "diff", base+"..."+head)
		if err != nil {
			return ""
		}
		cmd := exec.CommandContext(ctx, "git", "patch-id", "--stable")
		cmd.Dir, cmd.Stdin = dir, strings.NewReader(diff)
		out, _ := cmd.Output()
		return string(out)
	}
	ida := id(a)
	return ida != "" && ida == id(b)
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		if e, ok := err.(*exec.ExitError); ok {
			return "", fmt.Errorf("git %s: %w: %s", args[0], err, e.Stderr)
		}
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return string(out), nil
}

var hunk = regexp.MustCompile(`^@@ -\d+(?:,\d+)? \+(\d+)(?:,(\d+))?`)

// Commentable returns, per file, the head-side lines GitHub's diff of the
// pull request shows, which are the only lines a review comment can anchor on.
func Commentable(ctx context.Context, dir, base, head string) (map[string]map[int]bool, error) {
	// Pin what a user's git config could change about the rows parsed below.
	diff, err := git(ctx, dir, "-c", "diff.suppressBlankEmpty=false", "diff", "--unified=3",
		"--no-color", "--src-prefix=a/", "--dst-prefix=b/", base+"..."+head)
	if err != nil {
		return nil, err
	}
	lines := map[string]map[int]bool{}
	path, n, left := "", 0, 0
	sc := bufio.NewScanner(strings.NewReader(diff))
	sc.Buffer(make([]byte, 1<<20), 1<<26)
	for sc.Scan() {
		row := sc.Text()
		switch {
		// Inside a hunk every row is content, even one that reads like a header.
		case left > 0 && (strings.HasPrefix(row, " ") || strings.HasPrefix(row, "+")):
			if lines[path] == nil {
				lines[path] = map[int]bool{}
			}
			lines[path][n] = true
			n, left = n+1, left-1
		case strings.HasPrefix(row, "+++ "):
			path = ""
			if p, ok := strings.CutPrefix(row, "+++ b/"); ok {
				path = strings.TrimRight(p, "\t")
			}
		case strings.HasPrefix(row, "@@") && path != "":
			m := hunk.FindStringSubmatch(row)
			n, _ = strconv.Atoi(m[1])
			left = 1
			if m[2] != "" {
				left, _ = strconv.Atoi(m[2])
			}
		}
	}
	return lines, sc.Err()
}
