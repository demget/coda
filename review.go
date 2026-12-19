package main

import (
	"cmp"
	"context"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"text/template"
	"time"
)

const Model = "gpt-6.2-sol"

// Reasoning effort by job. Replayed on ten past reviews, medium cost a third
// less than high and found about two thirds as much, so high is kept for the
// first review, which reads the whole change. Whether a finding is fixed came
// out the same at low, medium and high.
const (
	FirstEffort = "high"
	LaterEffort = "medium"
	CheckEffort = "low"
)

//go:embed passes prompts
var files embed.FS

var prompts = template.Must(template.ParseFS(files, "prompts/*.md"))

// Pass is one of Coda's two reviews.
type Pass struct {
	Key, Title string
	File       string // its instructions, in passes/
}

var Passes = []Pass{
	{"correctness", "Correctness", "passes/correctness.md"},
	{"coupling", "Coupling", "passes/untangle.md"},
}

func passTitle(key string) string {
	for _, p := range Passes {
		if p.Key == key {
			return p.Title
		}
	}
	return key
}

// Finding is one defect a pass reports.
type Finding struct {
	Path       string  `json:"path"`
	Line       int     `json:"line"`
	EndLine    *int    `json:"end_line"`
	Severity   string  `json:"severity"`
	Tag        string  `json:"tag"`
	Title      string  `json:"title"`
	Body       string  `json:"body"`
	Suggestion *string `json:"suggestion"`
}

// PassResult is what one pass returns.
type PassResult struct {
	Summary  string    `json:"summary"`
	Findings []Finding `json:"findings"`
}

// Item is a finding Coda already raised: a review thread, or a note kept in
// the summary.
type Item struct {
	ID       string `json:"id"`
	Pass     string `json:"pass"`
	Severity string `json:"severity"`
	Tag      string `json:"tag"`
	Title    string `json:"title"`
	Body     string `json:"body"`
	Path     string `json:"path"`
	Line     int    `json:"line"`

	// Set only on threads.
	Comment  int64  `json:"-"`
	URL      string `json:"-"`
	Resolved bool   `json:"-"`
}

type Fixed struct {
	Pass  string `json:"pass"`
	Title string `json:"title"`
	SHA   string `json:"sha"`
}

// State is what Coda remembers about a pull request, kept hidden in its
// summary comment.
type State struct {
	Reviewed string  `json:"reviewed,omitempty"`
	Notes    []Item  `json:"notes,omitempty"`
	Fixed    []Fixed `json:"fixed,omitempty"`
	Next     int     `json:"next,omitempty"`
}

// Comment is an issue comment, which is where the summary lives.
type Comment struct {
	ID      int64
	HTMLURL string `json:"html_url"`
	Body    string
	User    struct{ Login string }
}

// PR is a pull request as Coda left it.
type PR struct {
	Number int
	Data   struct {
		Title             string
		Body              string
		AuthorAssociation string `json:"author_association"`
		Head              struct{ SHA string }
		Base              struct {
			SHA string
			Ref string
		}
	}
	Summary *Comment
	State   State
	Threads []Item
}

const summaryMark = "<!-- coda:summary -->"

var (
	stateMark = regexp.MustCompile(`<!-- coda:state (\S+) -->`)
	headline  = regexp.MustCompile(`^\*\*(\S+) (\w+)\*\* · (.+?) · \*\*(.+)\*\*`)
	passMark  = regexp.MustCompile(`<!-- coda:(\w+) -->\s*$`)
)

func passMarker(key string) string { return "<!-- coda:" + key + " -->" }

// parse reads the pass, severity, tag and title back from a finding Coda
// posted as a comment; ok is false for any other comment.
func parse(body string) (it Item, ok bool) {
	m, p := headline.FindStringSubmatch(body), passMark.FindStringSubmatch(body)
	if m == nil || p == nil {
		return it, false
	}
	return Item{Pass: p[1], Severity: strings.ToLower(m[2]), Tag: m[3], Title: m[4], Body: body}, true
}

const threadsQuery = `query($owner: String!, $name: String!, $number: Int!) {
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) {
      reviewThreads(first: 100) {
        nodes {
          id isResolved path line originalLine
          comments(first: 1) { nodes { databaseId url body author { login } } }
        }
      }
    }
  }
}`

func LoadPR(ctx context.Context, c *Client, bot string, number int) (*PR, error) {
	pr := &PR{Number: number}
	if err := c.Do(ctx, "GET", fmt.Sprintf("/repos/%s/pulls/%d", c.Repo, number), nil, &pr.Data); err != nil {
		return nil, err
	}
	var comments []Comment
	if err := c.All(ctx, fmt.Sprintf("/repos/%s/issues/%d/comments?per_page=100", c.Repo, number), &comments); err != nil {
		return nil, err
	}
	for _, cm := range comments {
		if cm.User.Login == bot && strings.Contains(cm.Body, summaryMark) {
			pr.Summary = &cm
			if m := stateMark.FindStringSubmatch(cm.Body); m != nil {
				raw, err := base64.StdEncoding.DecodeString(m[1])
				if err == nil {
					err = json.Unmarshal(raw, &pr.State)
				}
				if err != nil {
					return nil, fmt.Errorf("summary state: %w", err)
				}
			}
			break
		}
	}
	return pr, pr.LoadThreads(ctx, c, bot)
}

func (pr *PR) LoadThreads(ctx context.Context, c *Client, bot string) error {
	owner, name, _ := strings.Cut(c.Repo, "/")
	var res struct {
		Repository struct {
			PullRequest struct {
				ReviewThreads struct {
					Nodes []struct {
						ID                 string
						IsResolved         bool
						Path               string
						Line, OriginalLine *int
						Comments           struct {
							Nodes []struct {
								DatabaseID int64
								URL        string
								Body       string
								Author     *struct{ Login string }
							}
						}
					}
				}
			}
		}
	}
	vars := map[string]any{"owner": owner, "name": name, "number": pr.Number}
	if err := c.GraphQL(ctx, threadsQuery, vars, &res); err != nil {
		return err
	}
	pr.Threads = nil
	for _, t := range res.Repository.PullRequest.ReviewThreads.Nodes {
		first := t.Comments.Nodes[0]
		it, ok := parse(first.Body)
		if !ok || first.Author == nil || first.Author.Login != strings.TrimSuffix(bot, "[bot]") {
			continue
		}
		it.ID, it.Comment, it.URL, it.Resolved, it.Path = t.ID, first.DatabaseID, first.URL, t.IsResolved, t.Path
		for _, l := range []*int{t.Line, t.OriginalLine} {
			if l != nil {
				it.Line = *l
				break
			}
		}
		pr.Threads = append(pr.Threads, it)
	}
	return nil
}

// LastReviewed is the head Coda last finished reviewing.
func (pr *PR) LastReviewed() string { return pr.State.Reviewed }

func (pr *PR) Open() []Item {
	var open []Item
	for _, t := range pr.Threads {
		if !t.Resolved {
			open = append(open, t)
		}
	}
	return append(open, pr.State.Notes...)
}

func (pr *PR) WriteSummary(ctx context.Context, c *Client, body string) error {
	var out Comment
	var err error
	if pr.Summary != nil {
		err = c.Do(ctx, "PATCH", fmt.Sprintf("/repos/%s/issues/comments/%d", c.Repo, pr.Summary.ID), map[string]string{"body": body}, &out)
	} else {
		err = c.Do(ctx, "POST", fmt.Sprintf("/repos/%s/issues/%d/comments", c.Repo, pr.Number), map[string]string{"body": body}, &out)
	}
	if err == nil {
		pr.Summary = &out
	}
	return err
}

// Reviewer runs reviews: it owns the repositories' clones and the Codex logs.
type Reviewer struct {
	App   *App
	Repos *Repos
	Logs  string
}

// Held is a pushed head and the check that holds it until Coda reviews it.
type Held struct {
	Head  string
	Check int64
}

// Hold puts a queued check on a head Coda will review later. A branch that
// requires the check cannot merge meanwhile, and a restart finds it and
// reviews the head.
func (rv *Reviewer) Hold(ctx context.Context, repo string, number int, head string) Held {
	c, err := rv.App.Repo(ctx, repo)
	if err != nil {
		slog.Warn("hold a pushed head", "repo", repo, "pr", number, "head", head[:7], "err", err)
		return Held{}
	}
	return Held{head, check(ctx, c, 0, head, CheckRun{Status: "queued", DetailsURL: prURL(repo, number), Output: CheckOutput{
		Title: "Waiting for the pushes to stop", Summary: fmt.Sprintf("Coda reviews this head once %d minutes pass without another push.", int(Quiet.Minutes())),
	}})}
}

// prURL is a pull request's page. Without a link of its own, a check links to
// the app's homepage.
func prURL(repo string, number int) string {
	return fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)
}

// Review brings one pull request up to date: it settles the findings the
// new commits fixed, posts the new ones, and rewrites the summary. held is the
// check its head has been waiting on, if any.
func (rv *Reviewer) Review(ctx context.Context, repo string, number int, held Held) (err error) {
	c, err := rv.App.Repo(ctx, repo)
	if err != nil {
		return err
	}
	head, run := held.Head, held.Check
	defer func() {
		// A review cancelled by a newer push leaves its old head's check alone.
		if err != nil && ctx.Err() == nil && head != "" {
			check(ctx, c, run, head, CheckRun{Status: "completed", Conclusion: "neutral", Output: CheckOutput{
				Title: fmt.Sprintf("Could not review %s", head[:7]), Summary: "Coda's review failed; its logs say why. Re-run this check to try again.",
			}})
		}
	}()
	pr, err := LoadPR(ctx, c, rv.App.Bot, number)
	if err != nil {
		return err
	}
	if pr.Data.Head.SHA != head {
		head, run = pr.Data.Head.SHA, 0
	}
	base, last := pr.Data.Base.SHA, pr.LastReviewed()
	if last == head {
		// A re-requested check, or a head reviewed before Coda kept one.
		slog.Info("already reviewed", "repo", repo, "pr", number, "head", head[:7])
		check(ctx, c, run, head, finished(pr, head, nil))
		return nil
	}
	run = check(ctx, c, run, head, CheckRun{Status: "in_progress", DetailsURL: prURL(repo, number), Output: CheckOutput{
		Title: fmt.Sprintf("Reviewing %s", head[:7]), Summary: "Coda is reviewing this head.",
	}})
	dir, done, err := rv.Repos.Checkout(ctx, c, head, base)
	if err != nil {
		return err
	}
	defer done()
	ignore := readIgnore(ctx, dir, base)
	changed, err := git(ctx, dir, "diff", "--name-only", base+"..."+head)
	if err != nil {
		return err
	}
	var skipped []string
	reviewed := 0
	for file := range strings.Lines(changed) {
		if file = strings.TrimSpace(file); ignore.Match(file) {
			skipped = append(skipped, file)
		} else if file != "" {
			reviewed++
		}
	}
	if reviewed == 0 {
		slog.Info("only ignored files changed", "repo", repo, "pr", number, "head", head[:7])
		check(ctx, c, run, head, CheckRun{Status: "completed", Conclusion: "success", Output: CheckOutput{
			Title: "Nothing for Coda to review", Summary: "Every file this pull request changes is in `.coda/ignore`.",
		}})
		return nil
	}
	if err := pr.WriteSummary(ctx, c, status(pr, fmt.Sprintf("⏳ Reviewing `%s`…", head[:7]))); err != nil {
		return err
	}
	// Coupling judges the whole change, so it reads a pull request once. Later
	// pushes mostly fix findings, and judging their links again keeps a review
	// from ever ending.
	passes, effort, since, rebased := Passes, FirstEffort, "", ""
	if last != "" {
		passes, effort = Passes[:1], LaterEffort
		switch {
		case isAncestor(ctx, dir, last, head):
			since = last
		// A rebase carries a change Coda has read: nothing new when it is the
		// same change, and otherwise only what the change gained on the way.
		case sameChange(ctx, dir, base, last, head):
			passes = nil
		case has(ctx, dir, last):
			rebased = last
		}
	}
	learned, err := reactions(ctx, c, rv.App.Bot)
	if err != nil {
		return err
	}

	jobs := map[string]job{}
	var prior []string
	for _, t := range pr.Threads {
		prior = append(prior, fmt.Sprintf("- %s · %s · %s", t.Pass, t.Tag, t.Title))
	}
	for _, n := range pr.State.Notes {
		prior = append(prior, fmt.Sprintf("- %s · %s · %s", n.Pass, n.Tag, n.Title))
	}
	for _, f := range pr.State.Fixed {
		prior = append(prior, fmt.Sprintf("- %s · %s (fixed)", f.Pass, f.Title))
	}
	for _, p := range passes {
		instructions, _ := files.ReadFile(p.File)
		body := pr.Data.Body
		if body == "" {
			body = "(empty)"
		}
		jobs[p.Key] = job{"review.md", map[string]any{
			"Title": p.Title, "Number": number, "PRTitle": pr.Data.Title, "Head": head, "Base": base,
			"BaseRef": pr.Data.Base.Ref, "Since": since, "Rebased": rebased, "Prior": strings.Join(prior, "\n"),
			"Learned": learned, "Instructions": string(instructions), "Body": body,
			"Ignored": strings.Join(skipped, ", "), "Alone": len(passes) == 1,
		}, findingsSchema, effort}
	}
	if open := pr.Open(); last != "" && len(open) > 0 {
		var items []string
		for _, it := range open {
			items = append(items, fmt.Sprintf("### %s\n\n%s · `%s:%d`\n\n%s", it.ID, it.Pass, it.Path, it.Line, it.Body))
		}
		jobs["check"] = job{"check.md", map[string]any{
			"Number": number, "Head": head, "Items": strings.Join(items, "\n\n"),
		}, checkSchema, CheckEffort}
	}

	results := map[string]json.RawMessage{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for name, j := range jobs {
		wg.Go(func() {
			log := filepath.Join(rv.Logs, repo, fmt.Sprintf("%d-%s-%s.log", number, head[:7], name))
			out, err := j.run(ctx, dir, log)
			if err != nil {
				slog.Error("codex job failed", "repo", repo, "pr", number, "job", name, "err", err, "log", log)
				return
			}
			mu.Lock()
			results[name] = out
			mu.Unlock()
		})
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return err
	}
	dropped, err := dropMinor(results)
	if err != nil {
		return err
	}
	slog.Info("dropped minor findings", "repo", repo, "pr", number, "head", head[:7], "dropped", dropped)
	if err := dedupe(ctx, dir, filepath.Join(rv.Logs, repo, fmt.Sprintf("%d-%s-dedupe.log", number, head[:7])), number, head, results); err != nil {
		return err
	}

	// A review can outlast the token that started it.
	if c, err = rv.App.Repo(ctx, repo); err != nil {
		return err
	}
	failed, err := post(ctx, c, rv.App.Bot, pr, dir, base, head, passes, results, ignore)
	if err != nil {
		return err
	}
	check(ctx, c, run, head, finished(pr, head, failed))
	return nil
}

// dropMinor removes the passes' minor findings and returns how many there
// were. They never reach the author: whatever a reviewer shows, an author or
// the agent working for one takes as work to do, and fixing those grows the
// change and brings on another review.
func dropMinor(results map[string]json.RawMessage) (int, error) {
	dropped := 0
	for _, p := range Passes {
		raw, ok := results[p.Key]
		if !ok {
			continue
		}
		var r PassResult
		if err := json.Unmarshal(raw, &r); err != nil {
			return 0, err
		}
		n := len(r.Findings)
		r.Findings = slices.DeleteFunc(r.Findings, func(f Finding) bool { return f.Severity == "minor" })
		dropped += n - len(r.Findings)
		out, err := json.Marshal(r)
		if err != nil {
			return 0, err
		}
		results[p.Key] = out
	}
	return dropped, nil
}

// dedupe drops, from the passes' results, findings that report a defect
// another pass's finding already reports. A failed dedupe keeps them all.
func dedupe(ctx context.Context, dir, log string, number int, head string, results map[string]json.RawMessage) error {
	parsed := map[string]*PassResult{}
	var items []string
	for _, p := range Passes {
		raw, ok := results[p.Key]
		if !ok {
			continue
		}
		parsed[p.Key] = &PassResult{}
		if err := json.Unmarshal(raw, parsed[p.Key]); err != nil {
			return err
		}
		for i, f := range parsed[p.Key].Findings {
			items = append(items, fmt.Sprintf("### %s-%d\n\n%s · %s · `%s:%d` · **%s**\n\n%s", p.Key, i, f.Severity, f.Tag, f.Path, f.Line, f.Title, f.Body))
		}
	}
	if len(items) < 2 {
		return nil
	}
	out, err := job{"dedupe.md", map[string]any{
		"Number": number, "Head": head, "Items": strings.Join(items, "\n\n"),
	}, dedupeSchema, FirstEffort}.run(ctx, dir, log)
	if err != nil {
		slog.Error("dedupe failed, posting every finding", "err", err, "log", log)
		return nil
	}
	var res struct{ Duplicates []string }
	if err := json.Unmarshal(out, &res); err != nil {
		return err
	}
	for key, r := range parsed {
		var kept []Finding
		for i, f := range r.Findings {
			if !slices.Contains(res.Duplicates, fmt.Sprintf("%s-%d", key, i)) {
				kept = append(kept, f)
			}
		}
		if len(kept) == len(r.Findings) {
			continue
		}
		r.Findings = kept
		raw, err := json.Marshal(r)
		if err != nil {
			return err
		}
		results[key] = raw
	}
	return nil
}

// lean turns off what Codex loads into every session and a review never uses:
// apps, plugins, goals, image tools, web search, subagents, the skill list and
// the collaboration mode. It is half of what a job reads before its first
// command. --strict-config fails a job when a Codex upgrade renames one.
var lean = []string{
	"--strict-config",
	"--disable", "apps",
	"--disable", "plugins",
	"--disable", "goals",
	"--disable", "image_generation",
	"-c", `web_search="disabled"`,
	"-c", "agents.enabled=false",
	"-c", "skills.include_instructions=false",
	"-c", "include_collaboration_mode_instructions=false",
}

type job struct {
	prompt string
	data   map[string]any
	schema map[string]any
	effort string
}

func (j job) run(ctx context.Context, dir, logPath string) (json.RawMessage, error) {
	var prompt strings.Builder
	if err := prompts.ExecuteTemplate(&prompt, j.prompt, j.data); err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp("", "coda-job-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	schema, _ := json.Marshal(j.schema)
	if err := os.WriteFile(filepath.Join(tmp, "schema.json"), schema, 0o644); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		return nil, err
	}
	logf, err := os.Create(logPath)
	if err != nil {
		return nil, err
	}
	defer logf.Close()
	cmd := exec.CommandContext(ctx, "codex", append([]string{"exec",
		"-C", dir,
		"-m", Model,
		"-c", "model_reasoning_effort=" + j.effort,
		"--sandbox", "read-only",
		"--color", "never",
		"--output-schema", filepath.Join(tmp, "schema.json"),
		"-o", filepath.Join(tmp, "out.json"),
	}, append(lean, "-")...)...)
	// The model reads text from the pull request, so it gets nothing of
	// Coda's environment but what Codex itself needs.
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "CODEX_HOME=" + os.Getenv("CODEX_HOME"), "LANG=C.UTF-8"}
	cmd.Stdin = strings.NewReader(prompt.String())
	cmd.Stdout, cmd.Stderr = logf, logf
	start := time.Now()
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("codex: %w", err)
	}
	slog.Info("codex job done", "log", logPath, "took", time.Since(start).Round(time.Second))
	return os.ReadFile(filepath.Join(tmp, "out.json"))
}

// reactions lists Coda's recent findings in the repository that the owner
// reacted to, so later reviews follow their taste.
func reactions(ctx context.Context, c *Client, bot string) (string, error) {
	var comments []struct {
		Body      string
		User      struct{ Login string }
		Reactions struct {
			Up   int `json:"+1"`
			Down int `json:"-1"`
		}
	}
	if err := c.Do(ctx, "GET", "/repos/"+c.Repo+"/pulls/comments?sort=created&direction=desc&per_page=100", nil, &comments); err != nil {
		return "", err
	}
	var lines []string
	for _, cm := range comments {
		it, ok := parse(cm.Body)
		if !ok || cm.User.Login != bot || cm.Reactions.Up+cm.Reactions.Down == 0 {
			continue
		}
		vote := "👍 upvoted"
		if cm.Reactions.Down > 0 {
			vote = "👎 downvoted"
		}
		lines = append(lines, fmt.Sprintf("- %s: %s · %s", vote, it.Tag, it.Title))
	}
	return strings.Join(lines[:min(len(lines), 40)], "\n"), nil
}

var icons = map[string]string{"critical": "🔴", "major": "🟠", "minor": "🟡"}

func commentBody(key string, f Finding) string {
	severity := strings.ToUpper(f.Severity[:1]) + f.Severity[1:]
	body := fmt.Sprintf("**%s %s** · %s · **%s**\n\n%s", icons[f.Severity], severity, f.Tag, f.Title, f.Body)
	if f.Suggestion != nil {
		body += "\n\n```suggestion\n" + strings.TrimRight(*f.Suggestion, "\n") + "\n```"
	}
	return body + "\n\n" + passMarker(key)
}

type reviewComment struct {
	Path      string `json:"path"`
	Line      int    `json:"line"`
	Side      string `json:"side"`
	StartLine int    `json:"start_line,omitempty"`
	StartSide string `json:"start_side,omitempty"`
	Body      string `json:"body"`
}

// post settles fixed findings, posts the new ones and rewrites the summary. It
// returns which of the passes that ran failed.
func post(ctx context.Context, c *Client, bot string, pr *PR, dir, base, head string, passes []Pass, results map[string]json.RawMessage, ignore Ignore) ([]string, error) {
	state := pr.State
	// A summary an older Coda wrote may still hold minor notes.
	state.Notes = slices.DeleteFunc(slices.Clone(state.Notes), func(n Item) bool { return n.Severity == "minor" })

	// Settle what the new commits fixed: a thread gets a reply and is
	// resolved, a note is dropped.
	if raw, ok := results["check"]; ok {
		var check struct {
			Fixed []struct{ ID, Evidence string }
		}
		if err := json.Unmarshal(raw, &check); err != nil {
			return nil, err
		}
		for _, f := range check.Fixed {
			var settled *Item
			if i := slices.IndexFunc(pr.Threads, func(t Item) bool { return t.ID == f.ID && !t.Resolved }); i >= 0 {
				t := pr.Threads[i]
				// Resolving needs Contents write; a thread GitHub keeps open
				// stays open here too, and is checked again next push.
				resolve := `mutation($id: ID!) { resolveReviewThread(input: {threadId: $id}) { thread { id } } }`
				if err := c.GraphQL(ctx, resolve, map[string]any{"id": t.ID}, nil); err != nil {
					slog.Warn("resolve fixed thread", "repo", c.Repo, "pr", pr.Number, "thread", t.URL, "err", err)
					continue
				}
				reply := map[string]string{"body": fmt.Sprintf("✅ Fixed in %s: %s", head[:7], f.Evidence)}
				if err := c.Do(ctx, "POST", fmt.Sprintf("/repos/%s/pulls/%d/comments/%d/replies", c.Repo, pr.Number, t.Comment), reply, nil); err != nil {
					return nil, err
				}
				settled = &t
			} else if i := slices.IndexFunc(state.Notes, func(n Item) bool { return n.ID == f.ID }); i >= 0 {
				n := state.Notes[i]
				state.Notes = slices.Delete(slices.Clone(state.Notes), i, i+1)
				settled = &n
			}
			if settled != nil {
				state.Fixed = append(state.Fixed, Fixed{settled.Pass, settled.Title, head[:7]})
			}
		}
	}

	// Findings go on their lines; any without a line in the diff, and any on
	// lines a more severe finding of this push already takes, are kept as
	// notes in the summary. Passes run blind to each other, so two on the
	// same lines are usually one defect.
	lines, err := Commentable(ctx, dir, base, head)
	if err != nil {
		return nil, err
	}
	note := func(key string, f Finding) {
		state.Next++
		state.Notes = append(state.Notes, Item{
			ID: fmt.Sprintf("note-%d", state.Next), Pass: key, Severity: f.Severity, Tag: f.Tag,
			Title: f.Title, Body: f.Body, Path: f.Path, Line: f.Line,
		})
	}
	type found struct {
		key string
		f   Finding
	}
	var all []found
	var failed []string
	for _, p := range passes {
		raw, ok := results[p.Key]
		if !ok {
			failed = append(failed, p.Title)
			continue
		}
		var res struct{ Findings []Finding }
		if err := json.Unmarshal(raw, &res); err != nil {
			return nil, err
		}
		for _, f := range res.Findings {
			if !ignore.Match(f.Path) {
				all = append(all, found{p.Key, f})
			}
		}
	}
	slices.SortStableFunc(all, func(a, b found) int {
		return slices.Index(severities, a.f.Severity) - slices.Index(severities, b.f.Severity)
	})
	var inline []reviewComment
	var inlineFindings []Finding
	var inlineKeys []string
	for _, fd := range all {
		f := fd.f
		end := f.Line
		if f.EndLine != nil {
			end = *f.EndLine
		}
		shown := lines[f.Path]
		taken := slices.ContainsFunc(inline, func(rc reviewComment) bool {
			return rc.Path == f.Path && cmp.Or(rc.StartLine, rc.Line) <= end && f.Line <= rc.Line
		})
		if !shown[f.Line] || !shown[end] || end < f.Line || taken {
			note(fd.key, f)
			continue
		}
		rc := reviewComment{Path: f.Path, Line: end, Side: "RIGHT", Body: commentBody(fd.key, f)}
		if end > f.Line {
			rc.StartLine, rc.StartSide = f.Line, "RIGHT"
		}
		inline, inlineFindings, inlineKeys = append(inline, rc), append(inlineFindings, f), append(inlineKeys, fd.key)
	}
	if len(inline) > 0 {
		review := map[string]any{
			"commit_id": head,
			"event":     "COMMENT",
			"body":      fmt.Sprintf("Coda · %d new on `%s` · [summary](%s)", len(inline), head[:7], pr.Summary.HTMLURL),
			"comments":  inline,
		}
		err := c.Do(ctx, "POST", fmt.Sprintf("/repos/%s/pulls/%d/reviews", c.Repo, pr.Number), review, nil)
		var he *HTTPError
		if errors.As(err, &he) && he.Status == 422 {
			// GitHub refuses the whole review when one anchor is off its diff.
			slog.Warn("inline review refused, keeping its findings as notes", "err", err)
			for i, f := range inlineFindings {
				note(inlineKeys[i], f)
			}
		} else if err != nil {
			return nil, err
		}
	}

	if len(state.Fixed) > 100 {
		state.Fixed = state.Fixed[len(state.Fixed)-100:]
	}
	word := fmt.Sprintf("Reviewed `%s`", head[:7])
	if len(failed) > 0 {
		// The failed passes review these commits again on the next push.
		word = fmt.Sprintf("⚠️ Reviewed `%s`, but %s failed", head[:7], strings.Join(failed, " and "))
	} else {
		state.Reviewed = head
	}
	pr.State = state
	if err := pr.LoadThreads(ctx, c, bot); err != nil {
		return nil, err
	}
	slog.Info("reviewed", "repo", c.Repo, "pr", pr.Number, "head", head[:7], "inline", len(inline), "notes", len(state.Notes), "fixed", len(state.Fixed))
	return failed, pr.WriteSummary(ctx, c, render(pr, word))
}
