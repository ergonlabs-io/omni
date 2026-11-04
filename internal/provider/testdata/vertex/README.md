# Real Claude-on-Vertex fixtures

The tests in `vertex_fixture_test.go` read two files from this folder, and skip with a
message while they are missing. Everything else about the style is tested against mocks
built from Google's and Anthropic's documentation.

- `stream.sse`: one real `:streamRawPredict` response, saved as received. Use a prompt
  long enough to write a prompt cache, so `cache_creation_input_tokens` shows, and
  remove any account or project identifiers.
- `rate_limited.json`: the body of one real 429, with the HTTP status line saved in
  `rate_limited.status` (just the number).

Remove secrets before saving. Neither file may hold a token, a project ID you want
private, or an `Authorization` header.
