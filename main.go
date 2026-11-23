// Coda is a code review agent. As a GitHub App it reviews every pull request
// push on the repositories it is installed on with Codex, posts its findings
// on their lines, resolves them once they are fixed, and keeps one summary
// comment on the pull request current.
//
//	coda                      serve GitHub's webhooks
//	coda review <repo> <pr>   review one pull request now, such as coda review demget/nim 1
//
// It reads CODA_APP_ID, CODA_PRIVATE_KEY_FILE and CODA_WEBHOOK_SECRET, keeps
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
	"sync"
	"syscall"
	"time"
)

// Parallel is how many pull requests Coda reviews at once; each runs five
// Codex jobs.
const Parallel = 2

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
		return rv.Review(ctx, os.Args[2], n)
	}
	if len(os.Args) > 1 {
		return errors.New("usage: coda | coda review <owner/repo> <pr>")
	}

	secret := os.Getenv("CODA_WEBHOOK_SECRET")
	if secret == "" {
		return errors.New("CODA_WEBHOOK_SECRET is empty")
	}
	q := &Queue{ctx: ctx, rv: rv, sem: make(chan struct{}, Parallel), runs: map[string]*review{}}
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
	ctx  context.Context
	rv   *Reviewer
	sem  chan struct{}
	mu   sync.Mutex
	runs map[string]*review
}

type review struct{ cancel context.CancelFunc }

func (q *Queue) Push(repo string, number int) {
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
		select {
		case q.sem <- struct{}{}:
			defer func() { <-q.sem }()
		case <-ctx.Done():
			return
		}
		slog.Info("reviewing", "repo", repo, "pr", number)
		if err := q.rv.Review(ctx, repo, number); err != nil && ctx.Err() == nil {
			slog.Error("review failed", "repo", repo, "pr", number, "err", err)
		}
	}()
}

// trusted are the authors whose pull requests Coda reviews. Codex reads a
// pull request's text, so a stranger's could try to steer it.
var trusted = []string{"OWNER", "MEMBER", "COLLABORATOR"}

type pull struct {
	Number            int
	Draft             bool
	AuthorAssociation string `json:"author_association"`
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
		var ev struct {
			Action      string
			PullRequest pull `json:"pull_request"`
			Repository  struct {
				FullName string `json:"full_name"`
			}
			Repositories []struct {
				FullName string `json:"full_name"`
			}
			RepositoriesAdded []struct {
				FullName string `json:"full_name"`
			} `json:"repositories_added"`
		}
		if err := json.Unmarshal(body, &ev); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		switch r.Header.Get("X-GitHub-Event") {
		case "pull_request":
			actions := []string{"opened", "synchronize", "reopened", "ready_for_review"}
			if slices.Contains(actions, ev.Action) && slices.Contains(trusted, ev.PullRequest.AuthorAssociation) {
				q.Push(ev.Repository.FullName, ev.PullRequest.Number)
			}
		// A repository Coda is newly installed on gets its open pull requests reviewed.
		case "installation":
			if ev.Action == "created" {
				for _, repo := range ev.Repositories {
					go q.PushOpen(repo.FullName)
				}
			}
		case "installation_repositories":
			for _, repo := range ev.RepositoriesAdded {
				go q.PushOpen(repo.FullName)
			}
		}
		w.WriteHeader(http.StatusAccepted)
	}
}

func (q *Queue) PushOpen(repo string) {
	c, err := q.rv.App.Repo(q.ctx, repo)
	if err != nil {
		slog.Error("list open pull requests", "repo", repo, "err", err)
		return
	}
	var pulls []pull
	if err := c.All(q.ctx, "/repos/"+repo+"/pulls?state=open&per_page=100", &pulls); err != nil {
		slog.Error("list open pull requests", "repo", repo, "err", err)
		return
	}
	for _, p := range pulls {
		if slices.Contains(trusted, p.AuthorAssociation) {
			q.Push(repo, p.Number)
		}
	}
}
