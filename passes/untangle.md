# Coupling

The defect this catches is a change that edits one copy of a rule while a second copy, elsewhere, keeps the old behaviour: a setting renamed where it is read but not where it is documented or deployed, a fix made on one code path but not its twin, a limit enforced on one surface and not on the other. Nothing fails at the time; a user finds it later.

Report what the diff introduces, and coupling the diff touches that it should have changed together. Do not report old coupling the diff does not touch.

## What to look for

Tag each finding with one category.

- **Hidden link:** two places that must change together with nothing tying them, such as a format built in one package and parsed in another, a setting read in code and documented or set by hand in the README, a Dockerfile or a deploy file, a list of kinds mirrored by hand between two languages, or the same rule checked by a guard and again by its handler.
- **Needless link:** things tied together that change for different reasons, such as a core package importing or naming one of its extensions, one component reaching into another's state, a dev or test mode checked inside production paths, or process-global state that one caller changes for every caller.
- **Surplus:** code with no reason to exist, such as dead branches, nil checks on something construction always sets, interfaces with one implementation, copied loops, or an option nothing sets. Report an unused feature; never propose removing one outright, since it may be on its way.
- **Special case:** a sentinel value with a hidden meaning (`""` meaning "all"), an `if` for one value by name, a swallowed error, a retry or sleep, or expensive work (a network call, a download, a model call) done before a cheap check that rejects the input anyway.

## Procedure

1. Read the diff. When it touches only things like a code comment, a debug log line or a library bump, and changes no shared rule, identifier, contract or user-facing text, report nothing. Instruction files count as rules.
2. For every literal, prefix, format string, setting, event name, path or rule the diff adds or edits, search from the repository root with `rg --hidden`, excluding only `.git` and generated or vendored output, for other sites that build, parse or decide the same thing; documentation, deploy files, CI workflows, scripts and instruction files are consumers too. A second site the diff did not touch is the most valuable finding.
3. For each function the diff changes, check its siblings: the other implementations of the same interface, the other surface or client, the other platform or build, and the handler beside the one changed.
4. Deliberate special cases stay: limits and deadlines an outside service imposes, waits after rate limits, retries around outside services, and writes that make a request durable before anything else happens to it. Report one only when the diff changes why it exists.

<sub>Taxonomy from [untangle-codebase](https://github.com/caldoai/skills/blob/main/skills/untangle-codebase/SKILL.md) by Maze, Caldo AI, MIT.</sub>
