package main

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"time"
)

const api = "https://api.github.com"

// App is the Coda GitHub App, authenticated as itself.
type App struct {
	ID  string
	Bot string // its login on comments, such as coda[bot]
	key *rsa.PrivateKey
}

func NewApp(ctx context.Context, id string, keyPEM []byte) (*App, error) {
	block, _ := pem.Decode(keyPEM)
	if block == nil {
		return nil, errors.New("app key: no PEM block")
	}
	key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("app key: %w", err)
	}
	a := &App{ID: id, key: key}
	var app struct{ Slug string }
	if err := a.as(ctx, "GET", "/app", nil, &app); err != nil {
		return nil, err
	}
	a.Bot = app.Slug + "[bot]"
	return a, nil
}

func (a *App) jwt() string {
	enc := base64.RawURLEncoding
	now := time.Now()
	claims := fmt.Sprintf(`{"iat":%d,"exp":%d,"iss":%q}`, now.Add(-time.Minute).Unix(), now.Add(9*time.Minute).Unix(), a.ID)
	unsigned := enc.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + enc.EncodeToString([]byte(claims))
	sum := sha256.Sum256([]byte(unsigned))
	sig, err := rsa.SignPKCS1v15(rand.Reader, a.key, crypto.SHA256, sum[:])
	if err != nil {
		panic(err) // only a broken key fails, and NewApp parsed it
	}
	return unsigned + "." + enc.EncodeToString(sig)
}

// as calls the API as the app itself.
func (a *App) as(ctx context.Context, method, path string, body, out any) error {
	_, err := call(ctx, "Bearer "+a.jwt(), method, api+path, body, out)
	return err
}

// Repo returns a client for one repository the app is installed on, with a
// fresh installation token that lasts an hour.
func (a *App) Repo(ctx context.Context, repo string) (*Client, error) {
	var inst struct{ ID int64 }
	if err := a.as(ctx, "GET", "/repos/"+repo+"/installation", nil, &inst); err != nil {
		return nil, err
	}
	c, err := a.Installation(ctx, inst.ID)
	if err != nil {
		return nil, err
	}
	c.Repo = repo
	return c, nil
}

// Installation returns a client for every repository of one installation.
func (a *App) Installation(ctx context.Context, id int64) (*Client, error) {
	var tok struct{ Token string }
	if err := a.as(ctx, "POST", fmt.Sprintf("/app/installations/%d/access_tokens", id), nil, &tok); err != nil {
		return nil, err
	}
	return &Client{Token: tok.Token}, nil
}

// Client calls the API for one repository as the app's installation.
type Client struct {
	Repo  string
	Token string
}

func (c *Client) Do(ctx context.Context, method, path string, body, out any) error {
	_, err := call(ctx, "token "+c.Token, method, api+path, body, out)
	return err
}

var nextLink = regexp.MustCompile(`<([^>]+)>;\s*rel="next"`)

// All follows a list endpoint's pages and decodes every item into out, a
// pointer to a slice.
func (c *Client) All(ctx context.Context, path string, out any) error {
	var all []json.RawMessage
	url := api + path
	for url != "" {
		var page []json.RawMessage
		h, err := call(ctx, "token "+c.Token, "GET", url, nil, &page)
		if err != nil {
			return err
		}
		all = append(all, page...)
		url = ""
		if m := nextLink.FindStringSubmatch(h.Get("Link")); m != nil {
			url = m[1]
		}
	}
	raw, _ := json.Marshal(all)
	return json.Unmarshal(raw, out)
}

func (c *Client) GraphQL(ctx context.Context, query string, vars map[string]any, out any) error {
	var res struct {
		Data   json.RawMessage
		Errors []struct{ Message string }
	}
	body := map[string]any{"query": query, "variables": vars}
	if _, err := call(ctx, "token "+c.Token, "POST", api+"/graphql", body, &res); err != nil {
		return err
	}
	if len(res.Errors) > 0 {
		return fmt.Errorf("graphql: %s", res.Errors[0].Message)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(res.Data, out)
}

// HTTPError is a response GitHub refused.
type HTTPError struct {
	Status int
	Body   string
}

func (e *HTTPError) Error() string { return "github: " + strconv.Itoa(e.Status) + ": " + e.Body }

func call(ctx context.Context, auth, method, url string, body, out any) (http.Header, error) {
	var r io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		r = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, r)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", auth)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return nil, &HTTPError{Status: resp.StatusCode, Body: string(raw)}
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return nil, fmt.Errorf("%s %s: %w", method, url, err)
		}
	}
	return resp.Header, nil
}
