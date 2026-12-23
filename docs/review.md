# Review guidelines

For people and for AI agents. The machine checks style, types, races, known vulnerabilities and coverage; a review is for what it can't see.

## How

1. Read the change, then the code around it, then [the architecture](architecture.md).
2. Look from one angle at a time, in the order below. An AI reviewer gets one angle per run.
3. **Try to disprove every finding** before you report it: find the line, the input and the wrong result. Without those three it is a question, not a finding.
4. Report the worst first: `file:line`, what goes wrong, with which input. Nothing found is a good result.

## Angles

**Data.** Can this delete, stop or overwrite something that somebody still uses?
- What happens with a value that is missing, empty or unreadable?
- Is everything read again right before a deletion?

**Halfway.** What does another process see between two steps?
- What if it stops here, by `kill -9` or a laptop that closes?
- What if two people do this at the same time?
- Can two versions of a service run at once?

**Permissions.** Can a developer or the controller do more than before?
- Does text from a repository, a header or a cluster object reach a shell, a path or HTML?
- Can a secret end up in a log, an error or a file that others can read?

**Load.** What does this do with fifty environments at nine in the morning?
- Is there a limit on what starts, waits or repeats?

**Behaviour.** Does it do what the guide says, and does the message tell the user what to do?
- Does the guide change along with it?

**Simplicity.** Could this be less?
- Is there code, a setting or an abstraction that nothing uses?
- Does a name say what it is? Does a comment say why, not what?

**Tests.** Does a test fail without this change?
- Try it: undo the change and run the test.
- Does it test the behaviour, or only that a mock was called?
- Is there a fixed waiting time that a slow machine breaks?

## Not a finding

Style the linter accepts, a personal preference, a risk without an input that causes it, or a problem that was there before. The last one is a new issue.
