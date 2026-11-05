// Package acp serves ACP v1 over newline-delimited JSON-RPC on stdio as an
// ordinary daemon client. It never launches a model or reads credentials.
//
// Projection is a function of the durable log and its seq cursor. Ephemeral
// deltas are deliberately ignored: ACP chunks contain committed messages only.
// Live cursors and outstanding RPCs exist only for the lifetime of a connection;
// there is no adapter database. Load's optional _meta.omniCursor is the last seq
// received, inclusive. The last chunk of an entry carries it in _meta; reconnect starts at
// cursor+1. Without it, load replays the log. Tool introductions and turn stop
// reasons are recovered from the log prefix, never an adapter cache.
//
// All non-native sessions, including headless wrapped Claude Code and Codex,
// are listed and readable but cannot be prompted, cancelled or answered here.
// Their own agent interface owns interaction. MCP servers supplied by an editor
// are refused: ACP v1 cannot represent omni's server trust and sign-in policy.
// Structured elicitation questions cannot be answered by ACP's option-only
// permission response; only a plain rejection is offered, with CLI instructions.
// Permission answers use approval.authenticate then approval.decide, exactly as
// the CLI does. Authentication refusal is not bypassed: a daemon requiring a
// terminal token refuses the answer and the editor receives an explanatory chunk.
//
// ACP v2 is not implemented or advertised. Even an explicit higher-version
// request is checked against supported capabilities and negotiates down to v1;
// v2 must not be inferred from a client's filesystem or terminal capabilities.
// Native patches lack complete old/new file text, so they are shown as patch
// content, never fabricated ACP diffs. See testdata/losses.golden for all losses.
package acp
