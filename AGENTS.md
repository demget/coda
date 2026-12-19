# Coda

Coda is a code review agent: a GitHub App whose server reviews pull requests as they are pushed to, with Codex on the owner's ChatGPT plan, posts its findings on their lines, resolves them once fixed, and keeps one summary comment current.

## Rules

- **Code is the source of truth.** There is no `docs/` folder; the package comment in `main.go` documents how to run it, and comments explain only what the code cannot.
- **The standard library only.** Coda has no Go dependencies; keep it that way unless one saves real complexity.
- **Prompts are behaviour.** `prompts/` and `passes/` decide what Coda says on every pull request. Change them with the same care as code, and judge a change by rerunning Coda on a real pull request (`coda review <owner/repo> <pr>`).
- **Coda reviews code, never product.** `passes/` serve every repository the same way, so keep them generic, and keep product decisions (what users see, get or pay) out of what any pass may report.
