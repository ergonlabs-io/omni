---
title: Inference gateways
summary: Send omni's own sessions to a company gateway or API from the app or with
  omni gateway, with no config editing, and where your prompts then go.
last_updated: 2026-11-02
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
it. Whoever runs it can read them and decides where they go next. omni says where prompts
go at the top of that page, under the default model, and in `omni gateway`.
:::

Only omni's own sessions use a gateway. Claude Code and Codex keep their own sign-in and
send prompts where they always did.

## Add one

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

While omni is holding real credentials, a gateway that takes a key stays saved and isn't
called, and the test says that's why. See
[API keys and credentials](../configuration/credentials/). A server on your own machine
that takes no key works now.

## If your company runs its own certificates

omni has no setting for a custom certificate authority. Add it to your operating system's
trusted certificates, which omni uses. On Linux `SSL_CERT_FILE` also works. A gateway that
asks for a client certificate can't be reached yet.

## Bedrock, Vertex and Azure

omni has no native sign-in for these, so reach them through a gateway that translates.

## Who can change this

Only you, on your own machine. A repository can't name or change a gateway, a paired phone
can't reach any of this, and a key can't follow a gateway to another server: changing the
address drops the key. A gateway's key is the one you gave it: a variable of that name in the
environment is ignored, so use a backend in `omni.conf` for a key from the environment.
