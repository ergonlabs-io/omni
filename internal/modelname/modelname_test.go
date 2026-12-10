package modelname

import "testing"

func TestParse(t *testing.T) {
	const a, o = Anthropic, OpenAI
	for _, c := range []struct {
		name string
		want Identity
	}{
		// First-party names.
		{"claude-opus-4-6", Identity{Provider: a, Family: a, Base: "claude-opus-4-6"}},
		{"  ClAuDe-SoNnEt-5-5  ", Identity{Provider: a, Family: a, Base: "claude-sonnet-5-5"}},
		{"gpt-5.5", Identity{Provider: o, Family: o, Base: "gpt-5.5"}},
		{"o3", Identity{Provider: o, Family: o, Base: "o3"}},
		{"codex-mini-latest", Identity{Provider: o, Family: o, Base: "codex-mini-latest"}},
		{"gpt-6.1:free", Identity{Provider: o, Family: o, Base: "gpt-6.1", Variant: "free"}},
		// Dated names.
		{"claude-haiku-4-5-20251001", Identity{Provider: a, Family: a, Base: "claude-haiku-4-5", Date: "20251001"}},
		{"claude-opus-4-20250514", Identity{Provider: a, Family: a, Base: "claude-opus-4", Date: "20250514"}},
		{"claude-3-7-sonnet-20250219", Identity{Provider: a, Family: a, Base: "claude-3-7-sonnet", Date: "20250219"}},
		{"gpt-5-2025-08-07", Identity{Provider: o, Family: o, Base: "gpt-5", Date: "2025-08-07"}},
		{"o3-mini-2025-01-31", Identity{Provider: o, Family: o, Base: "o3-mini", Date: "2025-01-31"}},
		// A gateway's vendor/model, in its own spelling.
		{"anthropic/claude-opus-4.6", Identity{Provider: a, Family: a, Base: "claude-opus-4-6", Route: RouteGateway}},
		{"anthropic/claude-3.5-sonnet", Identity{Provider: a, Family: a, Base: "claude-3-5-sonnet", Route: RouteGateway}},
		{"Anthropic/Claude-Haiku-4.5", Identity{Provider: a, Family: a, Base: "claude-haiku-4-5", Route: RouteGateway}},
		{"openai/gpt-5.5", Identity{Provider: o, Family: o, Base: "gpt-5.5", Route: RouteGateway}},
		{"openai/gpt-4o-2024-08-06", Identity{Provider: o, Family: o, Base: "gpt-4o", Date: "2024-08-06", Route: RouteGateway}},
		{"gw/anthropic/claude-sonnet-5", Identity{Provider: a, Family: a, Base: "claude-sonnet-5", Route: RouteGateway}},
		{"openrouter/nvidia/nemotron-3-ultra-550b-a55b:free", Identity{Provider: "nvidia", Base: "nemotron-3-ultra-550b-a55b", Variant: "free", Route: RouteGateway}},
		{"qwen/qwen3-coder", Identity{Provider: "qwen", Base: "qwen3-coder", Route: RouteGateway}},
		{"vendor/", Identity{Provider: "vendor", Route: RouteGateway}},
		// Vertex's @date.
		{"claude-haiku-4-5@20251001", Identity{Provider: a, Family: a, Base: "claude-haiku-4-5", Date: "20251001", Route: RouteVertex}},
		{"claude-opus-4-6@20260205", Identity{Provider: a, Family: a, Base: "claude-opus-4-6", Date: "20260205", Route: RouteVertex}},
		// Bedrock IDs, with and without a region.
		{"anthropic.claude-sonnet-4-5-20250929-v1:0", Identity{Provider: a, Family: a, Base: "claude-sonnet-4-5", Date: "20250929", Variant: "v1:0", Route: RouteBedrock}},
		{"us.anthropic.claude-opus-5-5-v1:0", Identity{Provider: a, Family: a, Base: "claude-opus-5-5", Variant: "v1:0", Route: RouteBedrock}},
		{"global.anthropic.claude-haiku-4-5-20251001-v1:0", Identity{Provider: a, Family: a, Base: "claude-haiku-4-5", Date: "20251001", Variant: "v1:0", Route: RouteBedrock}},
		{"openai.gpt-oss-120b-1:0", Identity{Provider: o, Family: o, Base: "gpt-oss-120b", Variant: "1:0", Route: RouteBedrock}},
		{"us.meta.llama3-1-70b-instruct-v1:0", Identity{Provider: "meta", Base: "llama3-1-70b-instruct", Variant: "v1:0", Route: RouteBedrock}},
		{"apac.amazon.nova-pro-v1:0", Identity{Provider: "amazon", Base: "nova-pro", Variant: "v1:0", Route: RouteBedrock}},
		{"  ROUTER/US.ANTHROPIC.CLAUDE-OPUS-5-5-V1:0@20261101\n", Identity{Provider: a, Family: a, Base: "claude-opus-5-5", Date: "20261101", Variant: "v1:0", Route: RouteBedrock}},
		// Names it can't place, and words that aren't models.
		{"", Identity{}},
		{" \t\n", Identity{}},
		{"anthropic", Identity{Base: "anthropic"}},
		{"openai", Identity{Base: "openai"}},
		{"my-claude-opus-5", Identity{Base: "my-claude-opus-5"}},
		{"unknown.claude-opus-5-5", Identity{Base: "unknown.claude-opus-5-5"}},
		{"ca.anthropic.claude-opus-5-5", Identity{Provider: a, Family: a, Base: "claude-opus-5-5", Route: RouteBedrock}},
		{"custom-model.v1-beta_2", Identity{Base: "custom-model.v1-beta_2"}},
		{"llama3:latest", Identity{Base: "llama3", Variant: "latest"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := Parse(c.name); got != c.want {
				t.Errorf("Parse(%q) =\n %+v, want\n %+v", c.name, got, c.want)
			}
		})
	}
}

func TestDirectAndDated(t *testing.T) {
	for name, want := range map[string]struct {
		direct bool
		dated  string
	}{
		"claude-opus-4-6":                           {true, ""},
		"claude-haiku-4-5@20251001":                 {true, "claude-haiku-4-5-20251001"},
		"gpt-5-2025-08-07":                          {true, "gpt-5-2025-08-07"},
		"anthropic/claude-opus-4.6":                 {false, ""},
		"anthropic.claude-sonnet-4-5-20250929-v1:0": {false, "claude-sonnet-4-5-20250929"},
	} {
		id := Parse(name)
		if id.Direct() != want.direct || id.Dated() != want.dated {
			t.Errorf("%s: Direct %v, Dated %q; want %v, %q", name, id.Direct(), id.Dated(), want.direct, want.dated)
		}
	}
}
