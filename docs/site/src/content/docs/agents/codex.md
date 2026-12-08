---
title: Codex
summary: Running Codex through omni on your own sign-in, and what it takes for
  omni to see its model calls.
last_updated: 2026-12-07
related:
  - ../agents/claude-code/
  - ../agents/wrapped-protection/
  - ../interception/model-routing/
---

# Codex

```sh
omni codex
```

omni runs the Codex you already have, on your own sign-in, with the
[bridge and taint gate](../wrapped-protection/) on. The session is on omni's
list and can message your other sessions. One thing doesn't happen by itself:
**omni doesn't see Codex's model calls** until you set that up
([below](#model-calls)). Until then there is nothing to record or route.

## Profile

| | |
|---|---|
| Names | `codex` |
| Binary | `codex`, resolved on `PATH` |
| Steering variable | `OPENAI_BASE_URL`, which Codex doesn't use for model calls |
| Upstream | `https://api.openai.com` (a ChatGPT login with `chatgpt_routing`: `https://chatgpt.com/backend-api/codex`) |
| Wire format | OpenAI |
| Model rewriting | supported, once model calls go through omni |
| All-traffic trust | none |

## Bridge, gate and browser

While the bridge is on, omni won't start Codex with full access or `--search`,
and turns interactive shells and web search off. `omni --no-bridge codex` starts
a session without the bridge and the gate. `omni --browser codex` also lets it
use [omni's browser](../../sessions/browser/), signed out; it needs
`"omni.browser"` in `native.first_party_servers`, `omni setup browser`, and
recording off.

If omni can't tell which sandbox mode Codex would use, it starts Codex in
`workspace-write`.

## Model calls

How to get them through omni depends on how Codex is signed in.

**Signed in with ChatGPT.** Codex sends model calls straight to `chatgpt.com`.
Opt in to send them through omni:

```toml
# ~/.omni/omni.conf
[agents.codex]
chatgpt_routing = true
```

omni then passes overrides for that run which switch Codex to HTTP through omni,
on a backend path Codex does not document, so a Codex update could break it. Your
`~/.codex/config.toml` is not changed.

**Signed in with an API key.** Pin omni's port, and point a Codex provider at it:

```toml
# ~/.omni/omni.conf
[agents.codex]
listen_port = 8787
```

```toml
# ~/.codex/config.toml
model_provider = "omni"

[model_providers.omni]
name     = "omni"
base_url = "http://127.0.0.1:8787/v1"
env_key  = "OPENAI_API_KEY"
wire_api = "responses"
```

With that provider in your Codex config, plain `codex` also looks for omni at that
port, and fails when omni isn't running there. One `omni codex` at a time can
hold the port.

To check, run `omni --record codex`. omni warns at exit if nothing reached it.
See [Recorded sessions](../../sessions/recorded-sessions/).

## Model rewriting

`[[agents.codex.route]]` and `--model-map` work on the model calls that reach
omni. A backend must speak the OpenAI format. See
[Model routing](../../interception/model-routing/).

## All-traffic is refused

Codex is a Rust program that carries its own root certificates, so it ignores
the CA environment variables an
[all-traffic mode](../../interception/all-traffic/) would rely on.
