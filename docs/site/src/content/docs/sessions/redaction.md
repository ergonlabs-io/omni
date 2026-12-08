---
title: Redaction
summary: Which headers, query parameters and login exchanges are kept off disk,
  what is deliberately not scrubbed, and how to turn redaction off if you must.
last_updated: 2026-12-07
related:
  - ../sessions/recorded-sessions/
  - ../configuration/configuration-file/
---

# Redaction

omni sits between an agent and its API, which means every request it records
carries live credentials. Those credentials never reach disk.

## What is redacted

Before a header set is written, any header carrying a credential has its
value replaced:

| Header | Matched |
|---|---|
| `Authorization`, `Proxy-Authorization`, `Authentication` | any header with `authorization`, `authentication` or `auth` as a word |
| `x-api-key`, `api-key`, `x_api_key` | any header ending in `api-key`, or with `apikey` as a word |
| `X-Auth-Token`, `X-Access-Token`, `X-Amz-Security-Token` | any header ending in `-token` |
| `x-client-secret`, `x-api-password` | any header with `secret`, `password`, `credential` or `credentials` as a word |
| `Cookie`, `Set-Cookie`, `ChatGPT-Account-Id` | exact |

Matching ignores case and treats `_` and `-` alike. The rule goes by family
because a provider's next header won't be on a list. It stops short of the
words that merely look like credentials: `anthropic-ratelimit-tokens-remaining`
and `idempotency-key` are kept as they are.

```json
{
  "method": "POST",
  "url": "/v1/messages",
  "header": {
    "Content-Type": ["application/json"],
    "X-Api-Key": ["[REDACTED]"],
    "Anthropic-Version": ["2023-06-01"]
  }
}
```

The header **name** is kept. Which authentication shape an agent used —
`x-api-key` versus `Authorization: Bearer` — is exactly the kind of thing you
record a session to learn, and keeping the name costs nothing while keeping
the value costs everything.

Request and response headers are both redacted, on the same rules.

**Query strings** get the same treatment. A parameter the header rule would
match, or one named `key`, `sig`, `signature` or `code`, keeps its name and loses
its value, and every other byte of the URL is recorded as it arrived:

```
/v1/messages?beta=true&key=[REDACTED]
```

**Login exchanges** aren't stored at all, because there the body is the
credential. A request or response is withheld when it isn't a model call and
either its path looks like an OAuth endpoint (a segment containing `oauth`, or
one that is exactly `token`) or its body is JSON or a form with a top-level
`grant_type`, `refresh_token`, `access_token`, `id_token`, `client_secret` or
`code_verifier`. The index still lists the exchange, with its status and
headers, and says `"body_withheld": true` in place of a body reference.

Recording itself is off by default, so the first decision is yours: nothing
reaches `~/.omni/sessions` until `--record` or `record.enabled` says so. What
follows describes what happens to a session once you have asked for one.

## Redaction is a positive opt-out

A recorder is redacting unless something explicitly turned it off. There is no
path through the code where forgetting a flag produces an unredacted capture;
the tests assert both the default and the opt-out, and one of them scans a
full captured corpus for credential-shaped strings.

The setting is recorded in each session's `recording.json` as `"redacted": true`
or `false`, so a capture always states what was done to it. `true` means the
three things above: headers, query strings and login exchanges. It doesn't mean
the session is free of secrets.

## What is not redacted

**Bodies are stored verbatim**, apart from the login exchanges above. Prompts,
model output, file contents, diffs, command output, error messages — all of it,
exactly as it crossed the wire. That includes a token in a response from an
endpoint omni doesn't recognise as a login, when the request gave nothing away.

This is deliberate. A recorded session exists to answer "what was actually
sent?", and a body that has been pattern-matched and partially rewritten
answers a different, less useful question — while still not being safe to
share, because no pattern catches everything.

So the honest posture is: bodies are unfiltered, and a session directory is
as sensitive as the repository it was recorded in. omni protects it with
permissions (`0700` directories, `0600` files) rather than with a filter that
would give you false confidence.

If a credential is pasted into a prompt, it is in the recording. Treat
sessions accordingly, and do not attach one to a bug report without reading
it first. `omni session scrub <session> --yes` reads a secret from stdin and
removes it from everything omni keeps of that session.

## Turning it off

```toml
# ~/.omni/omni.conf
[defaults]
redact = false
```

There are real reasons to want this — reproducing a signing bug, or
diagnosing an auth failure that depends on the exact token. It writes live
API keys to disk in plaintext, so do it in a scratch home and delete it after:

```sh
OMNI_HOME=/tmp/omni-debug omni init
OMNI_HOME=/tmp/omni-debug OMNI_REDACT=false omni --record claude
# ... reproduce ...
OMNI_HOME=/tmp/omni-debug omni daemon stop
rm -rf /tmp/omni-debug
```

A project's `.omni.conf` can set neither `redact` nor `record.enabled`. A
repository you cloned must never be able to turn off credential redaction on
your machine, nor turn recording on — see
[Per-project config](../../configuration/per-project-config/).
