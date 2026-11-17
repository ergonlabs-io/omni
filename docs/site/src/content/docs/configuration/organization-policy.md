---
title: Organization policy
summary: How an organization sets policy for every device it manages, through MDM or
  its relay, so that no user, project or repository can loosen it.
last_updated: 2026-11-16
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
- it is for the same organization, and its version isn't older than the one the
  device already has. A relay can't roll a device back to an older policy.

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

# Permission rules. They decide ahead of yours and the project's, and a repository
# can still only make an answer stricter.
rules = ["tool * class:pay deny", "peer device:* * ask"]

[set]          # the value, whatever any other layer says
bridge = false
"sandbox.network" = false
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
```

Dotted keys go in quotes. Caps can also be set on every key in `[budget]` and on
`native.tree_max_tokens`, `native.tree_max_minutes`, `native.tree_max_tasks` and
`native.max_steps`. A key omni doesn't know makes the whole policy untrusted, so a
setting the device can't enforce never looks enforced.

A backend on a host that isn't allowed is dropped. A model that isn't allowed, or an
upstream on a host that isn't allowed, is an error that stops a launch.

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
