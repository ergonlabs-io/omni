---
title: Model routing
summary: How [[route]] rules and backends work, why routing must be
  deterministic, and where the credential boundary sits.
last_updated: 2026-12-07
related:
  - ../interception/how-it-works/
  - ../configuration/configuration-file/
  - ../sessions/recorded-sessions/
---

# Model routing

Routing rewrites the model name on the wire, and can send the request to a
different provider entirely: the agent asks for one model, omni forwards a
request for another, somewhere else.

Routing applies to Claude Code and Codex sessions, whose traffic goes through
omni's proxy. A [native session](../../sessions/native-sessions/) names its model
directly. For Codex, first [get its model calls through
omni](../../agents/codex/).

```toml
# ~/.omni/omni.conf
[agents.claude]

[[agents.claude.route]]
match = "claude-opus-*"
model = "claude-sonnet-5"
```

```sh
omni --model-map 'claude-opus-*=claude-sonnet-5' claude
```

## Rules

Rules are an **ordered list, first match wins**, in the order written.
`match` is a glob against the model the agent asked for, and nothing else.

```toml
[[agents.claude.route]]
match   = "claude-haiku-4-5*"    # the alias and the dated id, in one rule
backend = "openrouter"

[[agents.claude.route]]
match = "claude-opus-*"
model = "claude-sonnet-5"        # same provider, cheaper model
```

A rule sends the request to a `backend`, renames the model in place with
`model`, or both. When a rule names a backend but no model, the backend's own
`model` is used. Anything no rule matches goes to the agent's own upstream,
byte for byte, exactly as if routing were off.

A rule needs a model to match, and a compressed body doesn't show one. Such a
request also goes to the agent's own upstream, with a warning, unless a
`match = "*"` rule names a backend, because that rule says nothing leaves for
the upstream. If it is your first rule and names no model, the request goes to
its backend as it came. Otherwise omni can't tell which rule was meant, or can't
make the rewrite, so it refuses with a 415 and `X-Omni-Error: unroutable-request`.

A `match = "*"` rule that names a backend covers every request the agent makes
through omni, not only the model requests it can read a model from. A `GET`, a
WebSocket upgrade or `/v1/embeddings` has no model to match, but it goes where
the catch-all says, never to the agent's own upstream with the agent's own
credential. As with an unreadable body, that holds when it is your first rule
and names no model; otherwise omni has no model to rewrite or can't tell which
rule was meant, and refuses with the same 415 and `X-Omni-Error:
unroutable-request`. A catch-all that only renames the model names no backend,
so it promises nothing about where other requests go: they reach the agent's
own upstream, as they would with routing off.

The list is ordered rather than a table because globs overlap and TOML tables
have no defined iteration order — a map of patterns would resolve differently
from run to run. `omni config check` warns about a rule an earlier rule
already covers, since it can never fire.

The glob syntax is the small one: `*` matches any run of characters
(including `/` and `:`), `?` matches one, everything else is literal.

## Backends

A backend is a destination a rule can target. Backends are global — an
endpoint is an endpoint — while rules are per-agent, because `claude-opus-5`
is meaningless to Codex.

```toml
[backends.openrouter]
base_url    = "https://openrouter.ai/api"   # serves /v1/messages natively
api_key_env = "OPENROUTER_API_KEY"          # the name; never the key itself
api_style   = "anthropic"
model       = "minimax/minimax-m3:free"

[backends.openrouter.headers]
X-Title = "omni"
```

The credential is **named, never written**. At launch omni resolves
`api_key_env` from its own environment, and failing that from
`~/.omni/credentials`; a config file containing a credential-shaped value is
refused outright. Which of the two you use decides whether the agent can also
see the key — see [API keys and
credentials](../../configuration/credentials/). `api_key_env` may be omitted
only for a loopback endpoint that wants no auth.

### omni routes; it does not translate

`api_style` must match the agent's own wire format. A mismatch is rejected at
load rather than forwarded and hoped over — omni will not send an
Anthropic-shaped body to an OpenAI-shaped endpoint. Point `base_url` at a
translating gateway if you need one.

### The credential boundary

Before a request leaves for a backend, the agent's credential headers —
`Authorization` and `x-api-key` — are replaced with the backend's own. Claude
Code authenticates with an Anthropic OAuth bearer token; forwarding that to an
arbitrary `base_url` would hand a live credential to whatever host that is,
and `Authorization` has to be rewritten regardless, since that is where the
backend's key goes.

The set is exactly what the recorder redacts to disk — see
[Redaction](../../sessions/redaction/) for the families — from one shared
predicate, so the headers omni refuses to forward can never drift from the ones
it treats as secret. Credentials in the query string go the same way, and the
rest of the query is left as it was.

Those are the **only** things omni removes. `anthropic-version`,
`anthropic-beta` and its feature gates, the `x-stainless-*` client telemetry
and everything else are forwarded verbatim — omni does not decide on the
agent's behalf which headers a backend wants. A backend that rejects one says
so, and a rejection you can see beats a header omni silently ate.

That decision is made **by host, not by name**. Credentials are forwarded only
when the backend resolves to the same host the agent would have reached
anyway — which is what makes an explicitly declared `[backends.anthropic]`
targetable, and what stops a backend *called* `anthropic` but pointed
elsewhere from talking omni into leaking a token there.

## Why it belongs in a proxy

Agents pin their model names. They validate them client-side, gate features
on them, and ship new ones on their own schedule. There is usually a
configuration knob, and it usually does not reach the case you care about.

A proxy does not have this problem. The agent sends a name it approves of;
the substitution happens on the wire, after every client-side check has
already passed.

## The rules routing has to obey

### Deterministic given the request

The mapping from a request to a model must be a pure function of that
request and your configuration. Never of the world — not load, not latency,
not a random split, not the time of day.

This is not a stylistic preference. Providers cache prompt prefixes, and the
cache is keyed on the model. A request that lands on a different model than
the previous one in the same conversation invalidates every cache tier for
that conversation: tools, system prompt, and message history. The next
request re-pays for the entire prefix.

A "smart" router that sends 20% of requests to a cheaper model can therefore
cost more than no router at all, and will do so unpredictably enough that
you will not immediately know why.

### Sticky for a session

For the same reason, a model chosen for a conversation stays chosen. Because
`match` runs against the requested model and nothing else, the same request
always resolves to the same rule — there is no state, no clock, and no
counter for a decision to drift on.

### Loud when it cannot apply

Rewriting a model means reading it from the request body. omni does that for the
Anthropic and OpenAI wire formats, which name the model in the same top-level
field, and changes that value only. A backend must speak the agent's own format,
and a rule that points Codex at an Anthropic backend, or Claude Code at an OpenAI
one, is refused at config-check time and again before launch.

Silently ignoring the rules would be the worst outcome: you would believe you
were routing, and you would not be. The same applies to a missing credential
— a rule targeting a backend whose `api_key_env` is unset refuses the launch
rather than failing on the first matching request.

## When a routed request fails

A backend that rejects your request answers your *agent*, and the agent has no
idea a rule sent it somewhere else. What you see is the agent's own retry
loop, which names neither the backend nor the reason:

```
401 User not found. · Retrying in 1s · attempt 4/10
```

omni is the only component that knows both halves, so `-v` makes it say so:

```console
$ omni -v claude
omni: route: claude-haiku-4-5 -> minimax/minimax-m3:free via openrouter
omni: route: backend "openrouter" returned 401 for minimax/minimax-m3:free
  (routed from claude-haiku-4-5): {"error":{"message":"User not found.","code":401}}
```

The line names the backend, both model names, the status, and a short excerpt
of what the backend actually said. Read the status first:

| Status | Usually means |
|---|---|
| `401`, `403` | The backend rejected the key. Most often it is dead or revoked rather than absent — a *missing* key is caught before launch. |
| `404` | The backend does not have that model. Check the `model` in your rule against the backend's own catalogue. |
| `400` | The request is valid for the model your agent chose but not for the one you routed it to. This is the gap the [adapter](#the-adapter) will close. |
| `429` | Rate limited by the backend, not by your provider. |

Only requests a rule actually claimed are reported; traffic omni forwarded
untouched stays silent, and so does a request that succeeds. Nothing is
printed without `-v`, and the excerpt never contains your credential — if a
backend echoes the key back in its error, omni redacts it before printing.

## Watching the cost

Every recorded session's `recording.json` totals four token counters, and
`cache_read_input_tokens_total` is the one that answers "is this costing me
money I did not expect?" You need a recording to read them, so run the
comparison with `omni --record <agent>` at both ends of it.

```json
"summary": {
  "input_tokens_total": 41233,
  "output_tokens_total": 8890,
  "cache_creation_input_tokens_total": 21044,
  "cache_read_input_tokens_total": 388102
}
```

Cache reads should dominate in a long session. If they collapse between a
recorded baseline and a routed session, something in the request prefix is
changing — that is the canary, and it is captured whether or not routing is
on, precisely so the comparison is available.

## The adapter

Models differ in what they accept: context windows, tool-use shapes,
extended-thinking parameters, image support. A request that is valid for the
model the agent chose is not automatically valid for the model you routed it
to.

The planned answer is a capability adapter that runs after routing, with a
configured policy for what to do when a request cannot be faithfully
represented on the target model — refuse the request, or warn and send a
degraded one. Refusing is the right default: a silently downgraded request
produces a worse answer with no indication that anything happened.

There is no config for this yet, deliberately: a policy key for an adapter
that does not exist would only promise behaviour omni cannot deliver. The
keys arrive with the adapter.
