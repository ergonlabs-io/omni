---
title: Skills
summary: How native sessions use the skills in a project's .claude/skills and
  .agents/skills, what they cost, and what a skill can't do.
last_updated: 2026-11-01
related:
  - ./mcp-servers/
  - ../configuration/configuration-file/
  - ../reference/config-schema/
---

# Skills

Native sessions use the skills a project already has for Claude Code. There's nothing
to import: omni looks in `.claude/skills` and `.agents/skills`, in the workspace and
the directories above it, up to the top of the repository. Each skill is a folder
with a `SKILL.md`:

```markdown
---
name: deploy
description: Ship the service. Use when the user asks to deploy or release.
---

Run the release script, then check the dashboard.
```

A session is told each skill's name, description and path. When one fits, the model
reads its file with the `read` tool, like any other file, so a skill costs one line
until it's used. There is no extra tool, and adding a skill doesn't touch the prompt
cache beyond that line.

The nearest definition of a name wins. In one directory, `.agents/skills` wins over
`.claude/skills`. A link is fine as long as it stays in the project, so `.claude/skills`
can be a link to `.agents/skills`.

| Frontmatter | Means |
|---|---|
| `name` | What it's called. Default: its folder. Letters, digits, `.`, `_` and `-`, up to 128 |
| `description` | When to use it. Default: the first paragraph of the file |
| `when_to_use` | Added to the description |
| `disable-model-invocation` | `true` leaves it out of the list |

## What a skill can't do

A skill is text from a repository. It's guidance for the model, not a setting, so
opening a repository can't change what a session may do.

- `allowed-tools`, `hooks`, `model` and other keys that would change what a session
  can do have no effect. Tools still need whatever approval they needed.
- Nothing in a skill runs by itself. `` !`command` `` isn't run, and `$ARGUMENTS` isn't
  filled in. `${CLAUDE_SKILL_DIR}` isn't filled in either, but the model is told what
  it means.
- A skill's name, description and path are cleaned of line breaks and invisible
  characters, and the model is told they aren't requests from the user.
- A body is read by the `read` tool, so the sandbox and your permission rules apply as
  they do to any read. A skill the session can't read isn't listed.
- A link can't lead out of the project. `~/.claude` is hidden from sessions, so skills
  you keep there don't apply to native sessions, and a project can't link to them.
- Sessions can't change `.claude` or `.agents` at the top of a folder they can write
  to, so a session can't rewrite the skills it was given.

## Limits

The list goes with every request, so it's bounded. Skills are listed by name until
one of these is reached, and the session's log says how many were left out:

```toml
[native]
max_skills = 100         # how many are listed
max_skill_bytes = 8192   # how much the list can take
```

These are global only, so a repository can't raise them. Some sizes are fixed: a
`SKILL.md` over 1 MiB isn't listed, frontmatter has to end in the first 16 KiB, a
description is cut at 1 KiB, and a skills folder of more than 512 entries is passed over.
A skill that can't be used costs only itself, and the log says why.

## What shows in the log

The list is a context block, logged when it changes. A `skills` notice says what was
wrong with any that were left out, and a `skill_loaded` notice marks each read of a
skill's file. A `tool_schema` usage item with the source `skills` records what
the list and the bodies cost, in bytes, next to what the MCP servers cost.
