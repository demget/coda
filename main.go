// Coda is a code review agent. As a GitHub App it reviews pull requests as they
// are pushed to on the repositories it is installed on, with Codex, posts its
// findings on their lines, resolves them once they are fixed, and keeps one
// summary comment on the pull request current.
//
//	coda                      serve GitHub's webhooks
//	coda review <repo> <pr>   review one pull request now, such as coda review owner/repo 1
//
// It reads CODA_APP_ID, CODA_PRIVATE_KEY_FILE, CODA_WEBHOOK_SECRET and
// CODA_ACCOUNTS, the comma-separated GitHub accounts it serves; keeps
// its clones and Codex logs in CODA_DATA (default /data), and listens on
// CODA_ADDR (default :7475). Codex must be signed in for CODEX_HOME.
package main

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Parallel is how many pull requests Coda reviews at once; each runs up to
// three Codex jobs.
const Parallel = 2

// Quiet is how long a pull request goes without a push before Coda reviews it,
// so a burst of pushes gets one review instead of one each.
const Quiet = 5 * time.Minute

func main() {
	if err := run(); err != nil {
		slog.Error("coda", "err", err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	key, err := os.ReadFile(os.Getenv("CODA_PRIVATE_KEY_FILE"))
	if err != nil {
		return fmt.Errorf("CODA_PRIVATE_KEY_FILE: %w", err)
	}
	app, err := NewApp(ctx, os.Getenv("CODA_APP_ID"), key)
	if err != nil {
		return err
	}
	data := cmp.Or(os.Getenv("CODA_DATA"), "/data")
	rv := &Reviewer{App: app, Repos: &Repos{Dir: data}, Logs: filepath.Join(data, "logs")}

	if len(os.Args) == 4 && os.Args[1] == "review" {
		n, err := strconv.Atoi(os.Args[3])
		if err != nil {
			return fmt.Errorf("pull request number: %w", err)
		}
		return rv.Review(ctx, os.Args[2], n, Held{})
	}
	if len(os.Args) > 1 {
		return errors.New("usage: coda | coda review <owner/repo> <pr>")
	}

	secret := os.Getenv("CODA_WEBHOOK_SECRET")
	if secret == "" {
		return errors.New("CODA_WEBHOOK_SECRET is empty")
	}
	accounts := strings.FieldsFunc(os.Getenv("CODA_ACCOUNTS"), func(r rune) bool { return r == ',' || r == ' ' })
	if len(accounts) == 0 {
		return errors.New("CODA_ACCOUNTS is empty: name the GitHub accounts Coda serves")
	}
	q := &Queue{ctx: ctx, rv: rv, accounts: accounts, sem: make(chan struct{}, Parallel), runs: map[string]*review{}}
	go func() {
		if err := q.sweep(); err != nil {
			slog.Error("startup sweep", "err", err)
		}
	}()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /webhook", q.Webhook(secret))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok\n") })
	srv := &http.Server{Addr: cmp.Or(os.Getenv("CODA_ADDR"), ":7475"), Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		srv.Shutdown(shutdown)
	}()
	slog.Info("coda serving", "addr", srv.Addr, "bot", app.Bot)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// Queue runs reviews in the background, at most Parallel at once and one
// per pull request: a push cancels the review of the push before it.
type Queue struct {
	ctx      context.Context
	rv       *Reviewer
	accounts []string // the GitHub accounts whose repositories Coda serves
	sem      chan struct{}
	mu       sync.Mutex
	runs     map[string]*review
}

type review struct{ cancel context.CancelFunc }

// Push reviews a pull request, in place of any review of it still waiting or
// running. pushed is the head a push has just made, which is reviewed once it
// has been the head for Quiet; when empty, the review starts at once.
func (q *Queue) Push(repo string, number int, pushed string) {
	key := fmt.Sprintf("%s#%d", repo, number)
	ctx, cancel := context.WithCancel(q.ctx)
	r := &review{cancel}
	q.mu.Lock()
	if old := q.runs[key]; old != nil {
		old.cancel()
	}
	q.runs[key] = r
	q.mu.Unlock()

	go func() {
		defer func() {
			cancel()
			q.mu.Lock()
			if q.runs[key] == r {
				delete(q.runs, key)
			}
			q.mu.Unlock()
		}()
		var held Held
		if pushed != "" {
			held = q.rv.Hold(ctx, repo, number, pushed)
			select {
			case <-time.After(Quiet):
			case <-ctx.Done():
				return
			}
		}
		select {
		case q.sem <- struct{}{}:
			defer func() { <-q.sem }()
		case <-ctx.Done():
			return
		}
		slog.Info("reviewing", "repo", repo, "pr", number)
		if err := q.rv.Review(ctx, repo, number, held); err != nil && ctx.Err() == nil {
			slog.Error("review failed", "repo", repo, "pr", number, "err", err)
		}
	}()
}

func (q *Queue) Webhook(secret string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, 25<<20))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(body)
		if !hmac.Equal([]byte("sha256="+hex.EncodeToString(mac.Sum(nil))), []byte(r.Header.Get("X-Hub-Signature-256"))) {
			http.Error(w, "bad signature", http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusAccepted)
		var ev struct {
			Action       string
			Installation struct {
				ID      int64
				Account struct{ Login string }
			}
			PullRequest struct {
				Number int
				Head   struct {
					SHA  string
					Repo *struct {
						FullName string `json:"full_name"`
					}
				}
			} `json:"pull_request"`
			CheckRun struct {
				Name         string
				PullRequests []struct{ Number int } `json:"pull_requests"`
			} `json:"check_run"`
			Repository struct {
				FullName string `json:"full_name"`
				Owner    struct{ Login string }
			}
		}
		if err := json.Unmarshal(body, &ev); err != nil {
			slog.Error("webhook", "err", err)
			return
		}
		if r.Header.Get("X-GitHub-Event") == "installation" && ev.Action == "created" {
			q.evict(ev.Installation.ID, ev.Installation.Account.Login)
			return
		}
		// The Re-run button on Coda's check, such as after a review that
		// failed or a restart cut short. GitHub sends it only to the app that
		// made the check, and Coda makes one only on a PR it reviews.
		if r.Header.Get("X-GitHub-Event") == "check_run" && ev.Action == "rerequested" &&
			ev.CheckRun.Name == CheckName && slices.Contains(q.accounts, ev.Repository.Owner.Login) {
			for _, pr := range ev.CheckRun.PullRequests {
				q.Push(ev.Repository.FullName, pr.Number, "")
			}
			return
		}
		if r.Header.Get("X-GitHub-Event") != "pull_request" {
			return
		}
		// Only these two bring a new head; the others may find one already
		// reviewed, whose finished check must not go back to waiting.
		pushed := ""
		if ev.Action == "opened" || ev.Action == "synchronize" {
			pushed = ev.PullRequest.Head.SHA
		}
		actions := []string{"opened", "synchronize", "reopened", "ready_for_review"}
		head := ev.PullRequest.Head.Repo
		switch {
		case !slices.Contains(actions, ev.Action):
		case !slices.Contains(q.accounts, ev.Repository.Owner.Login):
			slog.Warn("ignoring an account not in CODA_ACCOUNTS", "repo", ev.Repository.FullName)
		// Codex reads a pull request's text, so only branches pushed to the
		// repository itself, by someone who can write to it, get reviewed.
		case head == nil || head.FullName != ev.Repository.FullName:
			slog.Info("ignoring a pull request from a fork", "repo", ev.Repository.FullName, "pr", ev.PullRequest.Number)
		default:
			q.Push(ev.Repository.FullName, ev.PullRequest.Number, pushed)
		}
	}
}

// evict uninstalls the app from an account not in CODA_ACCOUNTS. The app is
// public so the owner's organisations can install it, and GitHub lets anyone
// install a public app, so Coda removes itself from everyone else.
func (q *Queue) evict(id int64, account string) {
	if slices.Contains(q.accounts, account) {
		return
	}
	if err := q.rv.App.as(q.ctx, "DELETE", fmt.Sprintf("/app/installations/%d", id), nil, nil); err != nil {
		slog.Error("uninstall from an account not in CODA_ACCOUNTS", "account", account, "err", err)
		return
	}
	slog.Warn("uninstalled from an account not in CODA_ACCOUNTS", "account", account)
}

// sweep catches up on what happened while Coda was down: it uninstalls from
// accounts it does not serve, and re-runs the reviews a restart cut short,
// whose Coda check is still waiting or in progress on an open pull request's
// head.
func (q *Queue) sweep() error {
	var installs []struct {
		ID      int64
		Account struct{ Login string }
	}
	if err := q.rv.App.as(q.ctx, "GET", "/app/installations?per_page=100", nil, &installs); err != nil {
		return err
	}
	for _, in := range installs {
		if !slices.Contains(q.accounts, in.Account.Login) {
			q.evict(in.ID, in.Account.Login)
			continue
		}
		c, err := q.rv.App.Installation(q.ctx, in.ID)
		if err != nil {
			return err
		}
		var repos struct {
			Repositories []struct {
				FullName string `json:"full_name"`
			}
		}
		if err := c.Do(q.ctx, "GET", "/installation/repositories?per_page=100", nil, &repos); err != nil {
			return err
		}
		for _, r := range repos.Repositories {
			var pulls []struct {
				Number int
				Head   struct{ SHA string }
			}
			if err := c.All(q.ctx, "/repos/"+r.FullName+"/pulls?state=open&per_page=100", &pulls); err != nil {
				return err
			}
			for _, p := range pulls {
				var runs struct {
					CheckRuns []struct {
						Status string
						App    struct{ ID int64 }
					} `json:"check_runs"`
				}
				path := fmt.Sprintf("/repos/%s/commits/%s/check-runs?check_name=%s&filter=latest", r.FullName, p.Head.SHA, CheckName)
				if err := c.Do(q.ctx, "GET", path, nil, &runs); err != nil {
					return err
				}
				for _, run := range runs.CheckRuns {
					if fmt.Sprint(run.App.ID) == q.rv.App.ID && run.Status != "completed" {
						slog.Info("resuming a review a restart cut short", "repo", r.FullName, "pr", p.Number)
						q.Push(r.FullName, p.Number, "")
						break
					}
				}
			}
		}
	}
	return nil
}
