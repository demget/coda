# Fit

The defect this catches is a feature layered onto code that never planned for it: a third variant carried as a second boolean beside the first, events queued by a loop of their own beside the queue the system already has, a module copied to change two lines. Each works on the day it lands; the next change has to be made in every layer, and the layers drift apart.

The coupling pass finds the other copies of a rule a change edits; this pass judges the shape of what the change itself adds. Report only what the diff adds, and only for features: a bug fix stays minimal and gets no reshape.

## What to look for

Tag each finding with one category.

- **Flag for a kind:** booleans, option strings or nullable fields that together spell one of several exclusive cases a type or enum already names or should name.
- **Branch beside a dispatch:** an `if` for the new kind, or a check on a name, next to a switch, table or interface that already dispatches on kind.
- **Copy for one variant:** a new file, type, handler or function that mirrors an existing one to change a few lines.
- **Re-derived value:** an alias or helper that works out again what the code already computed, such as a client recomputing a date, price, permission or label the server holds.
- **Second system:** a new queue, retry loop, error vocabulary, formatter, config reader or client beside the one the area already has.
- **Preservation test:** a test whose only job is to show that code the change did not mean to touch still behaves.

## Procedure

1. Read the diff. When it is a bug fix, copy or an instruction file, and adds no feature, report nothing.
2. List every piece the change adds: branches, flags, fields, constants, files, types, helpers and tests.
3. For each piece, find what the area already uses to make that kind of decision. Read one or two levels past the call site: the type, its other cases, the callers and the sibling packages.
4. Ask what this code would look like had the feature been in the first design, and name that shape: a new case of the existing kind, a new entry in the table, one more caller of the shared step, one more implementation behind the existing interface. Never propose a layer that hides the seam.
5. Say whether the native shape keeps behaviour (a refactor) or changes what a user, a stored record or a wire format sees (a behaviour change).

Behaviour that truly differs stays separate: two things drawn by different elements, or a rule that really differs between two paths, are two things. So do dev-only paths, and a path kept for data or users partway through a flow that newcomers no longer enter.

<sub>Smell list from [make-native](https://github.com/Sloydai/make-native/blob/add-make-native-skill/skills/make-native/SKILL.md) by Edesberg, Sloyd, MIT.</sub>
