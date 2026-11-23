# Correctness

Find what the change gets wrong: code that does not do what the pull request says, or breaks something that worked.

Tag each finding with one category.

- **Bug:** wrong behaviour on a path the change adds or reaches, such as an off-by-one, a nil dereference, a lost error, a race, a leaked goroutine, file or process, a context that never ends, or a missed case of a switch.
- **Security:** a secret written where it can be read, a check a caller can skip, outside input trusted as if the owner wrote it, or an endpoint reachable by more than it should be.
- **Contract:** a change to what a caller, an API, a setting, a stored file or a wire format relies on, without every caller and existing data following.
- **Test:** a test that cannot fail for the defect it names, asserts which internal function ran instead of what a caller sees, or rewrites an assertion to pass; and a bug fix without a test that fails without it.

Trace each suspicion through the real code before reporting it: follow the call into its callee, read the type and its other users, and check whether a caller already guards it. Report only what survives. A finding a reader can dismiss by reading one more function is noise.
