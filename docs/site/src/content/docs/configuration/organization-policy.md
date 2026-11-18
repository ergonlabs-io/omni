---
title: Organization policy
summary: How an organization sets policy for every device it manages, through MDM or
  its relay, so that no user, project or repository can loosen it.
last_updated: 2026-11-17
related:
  - ../configuration/permissions/
  - ../configuration/self-hosted-relay/
---

# Organization policy

An organization can set policy for every device it manages. That policy is applied
last, after `omni.conf`, project settings, `.omni.conf`, `OMNI_*` variables and `-c`,
so none of them can loosen what it sets.

## Where it lives

Everything the organization owns is in `/etc/omni/org`, which only root can write:

| File | What it is |
|---|---|
| `policy.toml` | The policy, installed by MDM or by an administrator |
| `org.pub` | The keys that a policy delivered through the relay has to be signed by |
| `audience` | The groups this device is in, one per line (optional) |

omni trusts these files only if the files, `/etc/omni/org` and every folder above it
belong to root, and nobody else can write to them. Links aren't followed.

A device is **enrolled** when `/etc/omni/org` exists. An enrolled device that has no
policy it can trust (none yet, a file that can't be read, a key that doesn't match,
an expired policy) runs nothing: launches stop, and native sessions don't start.
`omni config check` says why.

## Delivered through the relay

Set `org_policy` in the [relay's settings](../self-hosted-relay/#settings) to a file
holding the signed policy. Enrolled daemons ask for it when they connect and every 15
minutes after that. They keep it, in `~/.omni/org/policy.signed`, only if:

- a key in `org.pub` signed it;
- it says when it expires, and hasn't yet;
- its `audience` includes `"*"` or one of the groups in this device's `audience` file.
  One key signs every group's policy, so a policy for one group can't be handed to a
  device in another;
- it is for the same organization, and its version isn't older than the one the
  device already has. A relay can't roll a device back to an older policy.

omni also remembers the newest version it has used, in the daemon and in
`~/.omni/org/highest`, and refuses to run under an older one. That covers an older
policy written back into `~/.omni/org/policy.signed`, or that file being deleted to fall
back to an older MDM policy. The daemon's own user can still edit both files and restart
the daemon. What then bounds an older policy is its expiry, so keep `expires` short.

The relay doesn't need to be trusted with the policy, and a local process can't forge
one, because it would need the organization's signing key. A device with no
`/etc/omni/org` ignores delivered policies: no key is trusted on first use.

When both an MDM policy and a delivered one are present, the newer version is used.
They have to belong to the same organization.

## What it can set

```toml
org = "acme"
version = 12                     # whole number; a newer policy has a higher one
expires = 2026-12-31T00:00:00Z   # required for a delivered policy
audience = ["*"]                 # required for a delivered policy: "*" or groups

# Permission rules. They decide ahead of yours and the project's, and a repository
# can still only make an answer stricter.
rules = ["tool * class:pay deny", "peer device:* * ask"]

[set]          # the value, whatever any other layer says
bridge = false
"sandbox.network" = false
"sandbox.external" = false       # off under any policy unless the org sets it true
redact = true
"native.real_credentials" = false
"native.mcp_script" = false

[caps]         # upper limits: another layer can only go lower
"budget.day_max_dollars" = 50
"native.max_depth" = 2

[allow]        # only these are allowed; another layer can't add to them
models = ["claude-*"]
hosts = ["*.amazonaws.com"]             # backends and upstreams by host
"sandbox.env.inherit" = ["PATH", "LANG"]
"sandbox.writable" = ["/work/**"]

[require]      # always in the list; another layer can't take them out
"sandbox.env.exclude" = ["*_TOKEN"]
read_only = ["secrets/**"]

[[teams]]      # who spends what, for `omni report --by team`; binds nothing
name = "platform"
projects = ["prj_4f2a", "/work/platform/**"]   # project IDs, or folder patterns
peers = ["SHA256:Qm9v...", "alice-laptop"]     # paired devices, by fingerprint or name
monthly_budget_usd = 500                       # optional; whole dollars, above 0
```

Dotted keys go in quotes. Caps can also be set on every key in `[budget]` and on
`native.tree_max_tokens`, `native.tree_max_minutes`, `native.tree_max_tasks` and
`native.max_steps`. A cap has to be above 0, except `native.max_depth`, where 0 means
no nested sessions. Every cap but the dollar ones is a whole number. A key omni doesn't know makes the whole policy untrusted, so a
setting the device can't enforce never looks enforced.

What each setting binds:

- `sandbox.writable` is where sessions may write at all. Every read-write folder a
  session gets (its project's folders, `sandbox.writable`, folder grants, a child's
  worktree) is read-only if it is outside the list. This is checked again before each
  command. Patterns are absolute paths, matched one folder at a time: `*` stays within
  one name, and `**` matches any number of folders. Paths are resolved first, so
  `/work/../etc` is `/etc`. No command can ask to write anywhere.
- `read_only` holds as a project's `read_only` does, for folder grants too. An absolute
  rule also holds for every folder under it: `read_only = ["/srv/prod"]` makes
  `/srv/prod/app` read-only. A rule omni can't resolve, such as one that goes through a
  file, runs nothing.
- `sandbox.external` runs commands with no sandbox, which would undo every sandbox
  setting here. Under a policy it is off, whatever `omni.conf` says, unless the policy
  sets it to `true`.
- `sandbox.network = false` keeps every command off the network. `session.grantNetwork`
  is refused, and no command can ask for the network.
- `bridge = false` keeps the bridge off. `--bridge` refuses the launch.
- `models` and `hosts` hold for the model API a native session is given, whoever chose
  the model, and are checked again when a session is created or forked. A wrapped
  agent's requests go through omni's proxy, which refuses any other model, even after
  a route rewrites it. A request whose model can't be read, one with no model or two
  of them, and a WebSocket, are refused. A backend on a host that isn't allowed is dropped.
- `native.real_credentials = false` covers keys added with `omni key add` too, and
  listing a provider's models. So does `hosts`.
- `sandbox.env.exclude` drops a variable even if `sandbox.env.set` sets it.
  `sandbox.env.inherit` also limits the variables the sandbox would otherwise keep,
  such as `PATH` and `LANG`.

Recorded skills run under the organization's rules as well, and `omni doc` reads
folders under its policy as commands do.

## Teams and budgets

`[[teams]]` tells `omni report --by team` which spend is whose, and what each team
may spend in a UTC month. It is for reporting: it never stops, slows or refuses a
session, and no other layer reads it.

| Key | Meaning |
|---|---|
| `name` | The team's name: one line, at most 64 bytes, not `unassigned`, and used once (a name differing only in case counts as the same). |
| `projects` | Project IDs, or absolute path patterns written as `sandbox.writable`'s are. A path pattern matches a session whose read-write folders include a matching one. |
| `peers` | Paired devices, by fingerprint (`SHA256:` and 43 characters) or by the name this device gives a live paired device: lower case letters, digits and dashes. A name is this device's own label, so it can mean another peer on another device, and a revoked, replaced or expired pin's name matches nothing. |
| `monthly_budget_usd` | Optional. The team's budget for a UTC calendar month, in whole US dollars, above 0. Leave it out for no budget. |

A team needs at least one project or peer. A project ID, path pattern or peer can
belong to one team only, and a team can't list the same one twice. A path pattern
that holds another team's (`/work/**` and `/work/platform/**`) is refused, and so is a
fingerprint listed twice in different case. Patterns that overlap without one holding
the other (`/work/*/api` and `/work/platform/**`) can't be told apart without the
folders, so there the first team in the policy wins. Folder patterns are matched
against a session's read-write folders as omni spells them: the part before the first
wildcard has its symlinks resolved, so `/tmp/x` is `/private/tmp/x` on macOS.

Work is charged to the first team in the policy, in its order, that claims its
project, whether by ID or by a folder pattern, and only if none does, to the first
that claims the device that asked for it. Spend that no team claims is `unassigned`.
A report refuses to run when one paired device is claimed by two teams, one by
fingerprint and the other by name, and says which.

A key omni doesn't know (a typo in `[[teams]]` included), a negative, zero or
fractional budget, a duplicate team and a project or peer in two teams all make the
whole policy untrusted, like any other mistake in it. `omni report --by team` shows each budget's spend, what is left, and
`ok`, `near` (80% or more) or `over`; see [Costs by team and budgets](../../reference/report/#costs-by-team-and-budgets).

## Signing a policy

A signed policy is one line, then the policy as it is:

```
omni-org-policy-1 <base64 Ed25519 signature>
<the policy's TOML>
```

The signature covers the bytes `omni org policy v1`, a zero byte, and then the TOML.
`org.pub` has one key per line, as `ed25519 <base64 public key>`. Lines starting with
`#` are comments. To rotate a key, list both keys until every device has the new one.

## Seeing it

`omni config show` shows the policy in force first:

```
org.policy  acme v12 (relay), expires 2026-12-31T00:00:00Z  org policy (~/.omni/org/policy.signed)
```

Every value the policy set shows `org policy (acme v12)` as its source.
