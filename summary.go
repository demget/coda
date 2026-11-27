package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var severities = []string{"critical", "major", "minor"}

var findingsSchema = object(map[string]any{
	"summary": str,
	"findings": array(object(map[string]any{
		"path":       str,
		"line":       map[string]any{"type": "integer"},
		"end_line":   map[string]any{"type": []string{"integer", "null"}},
		"severity":   map[string]any{"type": "string", "enum": severities},
		"tag":        str,
		"title":      str,
		"body":       str,
		"suggestion": map[string]any{"type": []string{"string", "null"}},
	})),
})

var checkSchema = object(map[string]any{
	"fixed": array(object(map[string]any{"id": str, "evidence": str})),
})

var dedupeSchema = object(map[string]any{"duplicates": array(str)})

var walkSchema = object(map[string]any{
	"groups":  array(object(map[string]any{"files": array(str), "change": str})),
	"diagram": map[string]any{"type": []string{"string", "null"}},
})

var str = map[string]any{"type": "string"}

func array(items any) map[string]any { return map[string]any{"type": "array", "items": items} }

// object is a strict schema: every property is required and no other is
// allowed, as Codex's structured output demands.
func object(props map[string]any) map[string]any {
	var keys []string
	for k := range props {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return map[string]any{"type": "object", "additionalProperties": false, "required": keys, "properties": props}
}

var statusLine = regexp.MustCompile(`(?m)^### .*$`)

// status is the summary with a new status line, or a first summary that
// holds only that.
func status(pr *PR, word string) string {
	if pr.Summary != nil {
		return statusLine.ReplaceAllLiteralString(pr.Summary.Body, "### "+word)
	}
	return render(pr, word)
}

func render(pr *PR, word string) string {

	var open []Item
	for _, t := range pr.Threads {
		if !t.Resolved {
			open = append(open, t)
		}
	}
	notes, fixed := pr.State.Notes, pr.State.Fixed
	var b strings.Builder
	line := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	line("%s\n### %s\n<sub>Correctness, coupling and fit on GPT-6.2 Sol · 👍 or 👎 its comments to teach it</sub>\n", summaryMark, word)

	line("| Pass | 🔴 | 🟠 | 🟡 | ✅ fixed |")
	line("|:--|:-:|:-:|:-:|:-:|")
	for _, p := range Passes {
		cells := []string{p.Title}
		for _, s := range severities {
			n := 0
			for _, it := range append(slices.Clone(open), notes...) {
				if it.Pass == p.Key && it.Severity == s {
					n++
				}
			}
			cells = append(cells, count(n))
		}
		n := 0
		for _, f := range fixed {
			if f.Pass == p.Key {
				n++
			}
		}
		line("| %s |", strings.Join(append(cells, count(n)), " | "))
	}

	if w := pr.State.Walkthrough; w != nil {
		line("\n<details><summary><b>Walkthrough</b></summary>\n\n| Files | Change |\n|:--|:--|")
		for _, g := range w.Groups {
			var files []string
			for _, f := range g.Files {
				files = append(files, "`"+f+"`")
			}
			line("| %s | %s |", strings.Join(files, "<br>"), g.Change)
		}
		if w.Diagram != nil && strings.TrimSpace(*w.Diagram) != "" {
			d := strings.TrimSpace(*w.Diagram)
			d = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(d, "```mermaid"), "```"))
			line("\n```mermaid\n%s\n```", d)
		}
		line("\n</details>")
	}

	for _, p := range Passes {
		var mine []Item
		for _, t := range open {
			if t.Pass == p.Key {
				mine = append(mine, t)
			}
		}
		if len(mine) == 0 {
			continue
		}
		slices.SortStableFunc(mine, func(a, b Item) int {
			return slices.Index(severities, a.Severity) - slices.Index(severities, b.Severity)
		})
		line("\n<details><summary><b>%s</b> · %d open</summary>\n", p.Title, len(mine))
		for _, t := range mine {
			line("- %s [%s](%s) · `%s:%d`", icons[t.Severity], t.Title, t.URL, t.Path, t.Line)
		}
		line("\n</details>")
	}
	if len(notes) > 0 {
		line("\n<details><summary><b>Minor, outside the diff or on lines already commented</b> · %d</summary>\n", len(notes))
		for _, n := range notes {
			line("<details><summary>%s %s · <code>%s:%d</code> · %s</summary>\n\n%s\n\n</details>",
				icons[n.Severity], n.Title, n.Path, n.Line, passTitle(n.Pass), n.Body)
		}
		line("\n</details>")
	}
	if len(fixed) > 0 {
		line("\n<details><summary><b>Fixed</b> · %d</summary>\n", len(fixed))
		for _, f := range fixed {
			line("- ✅ %s · `%s`", f.Title, f.SHA)
		}
		line("\n</details>")
	}

	state, _ := json.Marshal(pr.State)
	line("\n<!-- coda:state %s -->", base64.StdEncoding.EncodeToString(state))
	return b.String()
}

func count(n int) string {
	if n == 0 {
		return "·"
	}
	return fmt.Sprint(n)
}
