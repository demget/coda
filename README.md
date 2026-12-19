<p align="center"><img src="assets/icon.png" alt="Coda" width="128"></p>

# Coda

Coda is a code review agent. Install its GitHub App on a repository and every pull request gets reviewed by Codex on your own ChatGPT plan as it is pushed to, with the whole codebase in reach.

## What it does on a pull request

- **Two passes:** Correctness (bugs, security, broken contracts, tests that cannot fail) and Coupling (a rule changed in one place while its other copies keep the old behaviour). Both read a pull request on its first review; later reviews get Correctness alone, so fixing findings ends a review instead of feeding it.
- **One review per burst of pushes:** it waits until five minutes pass without a push, then reviews the head.
- **Only what must be fixed:** critical and major findings, where the code does something wrong in normal use, go on their lines, with a suggested change when the fix is a few lines. Minor ones, such as a rare race or a duplicate that only makes a later change harder, are never shown: an author, or an agent working for one, treats every listed finding as work, and the change grows to please the reviewer.
- **A check to merge on:** a `Coda` check stays pending on the head from the push until its review is posted, then passes, or turns neutral when a pass failed; its Re-run button reviews again. Require it on the branch, together with conversation resolution, and nothing merges before Coda has read it and every finding on a line is fixed or answered.
- **Settles fixed findings:** on each later review it checks its open findings against the new code, then replies "✅ Fixed in abc1234" and resolves each fixed thread.
- **One summary comment, rewritten in place:** counts per pass and severity, and collapsed lists of open and fixed findings.
- **Reviews only what's new:** after the first review, only new commits are reviewed, and Coda never repeats a finding it already raised. A rebase is not a new change: Coda reviews only what the change itself gained on the way, and nothing when it gained nothing.
- **Learns from your reactions:** a 👎 on one of its comments keeps findings of that kind out of later reviews in that repository; a 👍 asks for more like it.
- **Reviews code, not product:** what users see, get or pay is the owner's call, so Coda takes it as decided and reports only where the code fails at what it already does. A choice the pull request says was made on purpose is never a finding. It reads the repository's `AGENTS.md` for its conventions.

To keep Coda off files you review yourself, such as release notes or copy, list them in `.coda/ignore` on the default branch, one per line: `version/changelog/` skips a folder, `*.md` a pattern. A pull request that changes only those files gets a green check and no comments, and findings on them are dropped from any other review.

It reviews pull requests whose branch is in the repository itself, so their author can push to it, and skips forks, because Codex reads a pull request's text and a stranger's could try to steer it. It serves only the GitHub accounts named in `CODA_ACCOUNTS`, so a public app that anyone can install still spends your plan only on your repositories.

## Run it

1. Create a GitHub App with Checks, Contents and Pull requests set to read and write, subscribed to Check run and Pull request events, with its webhook pointing at `https://<host>/webhook`. Make it public if an organisation will install it. Save its private key as `secrets/app.pem`, and write `secrets/webhook.env`:

   ```sh
   CODA_APP_ID=<app id>
   CODA_WEBHOOK_SECRET=<the webhook secret>
   CODA_ACCOUNTS=<your user>,<an organisation>
   ```

2. Start it and sign Codex in. Use a sign-in of Coda's own: two machines sharing one would invalidate each other's tokens.

   ```sh
   docker compose up -d --build
   docker compose exec coda codex login --device-auth
   ```

3. Install the app on a repository. Every pull request pushed to from then on gets reviewed. To review one now, such as a pull request opened before the install, run `docker compose exec coda coda review <owner/repo> <pr>`.

Each Codex job's output is in `data/logs/<owner>/<repo>/`.
