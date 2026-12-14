---
title: Inference gateways
summary: Send omni's own sessions to a company gateway or API from the app or with
  omni gateway, with no config editing, and where your prompts then go.
last_updated: 2026-12-07
related:
  - ../configuration/credentials/
  - ../reference/cli/
  - ../reference/config-schema/
---

# Inference gateways

A gateway is somewhere omni's own sessions can send prompts: your company's inference
gateway, a hosted API, or a server on your machine. You set one up in the app, under
**Settings, Inference gateways**, or with `omni gateway`. You don't need to edit a file.

:::caution[Your prompts go there]
With a gateway selected, prompts, the files sessions read and what commands print go to
it. Whoever runs that service can see them and decides where they go next. omni says where prompts
go at the top of that page, under the default model, and in `omni gateway`.
:::

Only omni's own sessions use a gateway. Claude Code and Codex keep their own sign-in and
send prompts where they always did.

## Add one

In the app, open Settings, then API providers. For OpenRouter, paste your key under
**Connect OpenRouter**. omni saves it and lists OpenRouter's models that can use tools,
with a few cheap ones and their prices at the top.
Pick one: omni makes one test call to it and uses it for new sessions until you choose
another under **Default model** in **Models & accounts**. A default you set for one
project still applies in that project.
For any other gateway choose **Add a gateway**, or use the command line:

```sh
omni gateway add acme --url https://gateway.example.com --auth bearer
omni gateway test acme
omni gateway use acme
```

`add` asks for the key, or reads it from stdin. It's never an argument, which other
programs can see. It goes in `~/.omni/credentials`, and can't be read back.

- **URL** is the address before `/v1`, as omni adds the API's own path.
- **Default API style** is `anthropic`, for the Messages API, or `openai`, for the Responses
  API. A gateway with only `/v1/chat/completions` won't work.
- **Auth** is how an Anthropic-style gateway wants its key: `x-api-key`, the default, or
  `bearer`.
- **Key helper:** `--key-helper /path/to/program` runs a program that prints a short-lived
  key, as you and outside the sandbox.
- **Routing headers:** `--header "X-Tenant: acme"`. Never a credential: headers are kept
  in config, and omni refuses one that looks like a credential. A gateway that takes its
  key in a header of its own can't be set up this way.
- **Models:** omni lists them from `GET /v1/models` when it can. If the gateway can't list
  them, add them with `--model`.

Saving sends nothing and selects nothing. Selecting applies to new sessions, and an open
session moves the next time it starts up. What `omni.conf` sets wins over all of this.

## Stop using one

`omni gateway remove`, `omni gateway use --none` and moving a gateway to another address all
stop open sessions too. Nothing more goes to it: a session's next message is refused, with
the reason, and the one after that goes wherever omni is set to go then. A gateway a route in
`omni.conf` names can't be removed until you change the route.

## Test one

`omni gateway test` makes one small call and says what happened: the URL is wrong, the key
was refused, the API style is wrong, it has no models, or something else, in plain words.

A key you save for a gateway is used as it is. A gateway that gets its key from a helper
program, or has a client certificate, stays saved and isn't called unless
`native.allow_real_credentials` is on, and the test says that's why. See
[API keys and credentials](../credentials/).

## If your company runs its own certificates

omni trusts your operating system's certificates. On macOS that's the keychain; on
Linux it's the system bundle, or `SSL_CERT_FILE` and `SSL_CERT_DIR` if you set them. A
gateway whose certificate one of those vouches for needs nothing more.

For a gateway behind your company's own certificate authority, give that gateway the
CA bundle. For one that wants a client certificate (mutual TLS), give it the certificate
and its key:

```sh
omni gateway certs acme --ca company-ca.pem
omni gateway certs acme --cert me.pem --cert-key me.key
omni gateway test acme
```

- The CA is trusted for that gateway alone, never for other gateways, MCP servers or
  anything else omni connects to, as a CA can vouch for any site. It adds to the system's
  certificates rather than replacing them.
- `omni gateway certs` reads the files and sends what's in them. omni keeps a copy in
  `~/.omni`, which no session can read, and never shows the key again.
- A key with a passphrase isn't taken. Save a copy without one first, such as with
  `openssl pkey -in me.key -out plain.key`.
- To rotate, run `omni gateway certs` again with the new files. Open sessions present the
  new certificate on their next connection. Nothing restarts.
- `--no-ca` and `--no-cert` take them away. Moving the gateway to another address drops
  them, as it drops the key.
- A client certificate counts as a real credential that omni holds back, so the gateway
  isn't called unless `native.allow_real_credentials` is on, and the test says so.
- A gateway that takes only a client certificate: add it with a key, give it the
  certificate, then `omni gateway change acme --url ... --no-key`.

In `omni.conf`, a backend names its files with `ca_file`, `client_cert_file` and
`client_key_file`: see the [config schema](../../reference/config-schema/). The key file
has to be in `~/.omni` and readable by you alone, and edits to any of the three are
picked up without a restart. These are for omni's own sessions: an agent routed to such
a backend through `[[route]]` uses the system's certificates and presents none.

## Bedrock, Vertex and Azure

omni has no native sign-in for these, so reach them through a gateway that translates.

## Who can change this

Only you, on your own machine. A repository can't name or change a gateway, a paired device
(an experimental feature) can't reach any of this, and a key can't follow a gateway to another server: changing the
address drops the key. A gateway's key is the one you gave it: a variable of that name in the
environment is ignored, so use a backend in `omni.conf` for a key from the environment.
