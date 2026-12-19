package main

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"strings"
)

// CheckName is the check run Coda keeps on a pull request's head. It stays
// queued or in progress until the review is posted, so a branch that requires
// it merges nothing before Coda has read it.
const CheckName = "Coda"

type CheckRun struct {
	Name       string      `json:"name,omitempty"`
	HeadSHA    string      `json:"head_sha,omitempty"`
	Status     string      `json:"status"`
	Conclusion string      `json:"conclusion,omitempty"`
	DetailsURL string      `json:"details_url,omitempty"`
	Output     CheckOutput `json:"output"`
}

type CheckOutput struct {
	Title   string `json:"title"`
	Summary string `json:"summary"`
}

// check creates run on head when id is 0, or updates run id, and returns the
// run's id. GitHub refuses it on an installation that has not granted Checks
// access; that is logged and the review goes on without its check.
func check(ctx context.Context, c *Client, id int64, head string, run CheckRun) int64 {
	var out struct{ ID int64 }
	var err error
	if id == 0 {
		run.Name, run.HeadSHA = CheckName, head
		err = c.Do(ctx, "POST", "/repos/"+c.Repo+"/check-runs", run, &out)
	} else {
		err = c.Do(ctx, "PATCH", fmt.Sprintf("/repos/%s/check-runs/%d", c.Repo, id), run, &out)
	}
	if err != nil {
		slog.Warn("check run", "repo", c.Repo, "head", head[:7], "err", err)
		return id
	}
	return out.ID
}

// finished is the check run of a posted review. Open findings do not fail it:
// they are review threads, and the branch's conversation-resolution rule holds
// the merge until each is fixed or answered. A pass that failed makes it
// neutral, so an outage of Coda never blocks a merge.
func finished(pr *PR, head string, failed []string) CheckRun {
	run := CheckRun{Status: "completed", Conclusion: "success"}
	if pr.Summary != nil {
		run.DetailsURL = pr.Summary.HTMLURL
	}
	var open []string
	for _, t := range pr.Threads {
		if !t.Resolved {
			open = append(open, fmt.Sprintf("- %s [%s](%s) · `%s:%d`", icons[t.Severity], t.Title, t.URL, t.Path, t.Line))
		}
	}
	run.Output.Title = fmt.Sprintf("Reviewed %s · %d open on the lines, %d in the summary", head[:7], len(open), len(pr.State.Notes))
	if len(failed) > 0 {
		run.Conclusion = "neutral"
		run.Output.Title = fmt.Sprintf("Reviewed %s, but %s failed", head[:7], strings.Join(failed, " and "))
	}
	if run.DetailsURL != "" {
		open = append([]string{fmt.Sprintf("[Coda's summary](%s)\n", run.DetailsURL)}, open...)
	}
	run.Output.Summary = cmp.Or(strings.Join(open, "\n"), "Nothing open on the lines.")
	return run
}
