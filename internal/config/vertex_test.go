package config

import (
	"strings"
	"testing"
)

const vertexConf = `
[native]
backend = "gcp"
model = "claude-sonnet-5-5"

[backends.gcp]
api_style = "anthropic-vertex"
vertex_project = "demo-project-123"
api_key_helper = ["/opt/bin/token"]
`

func TestVertexBackendDefaultsToGlobal(t *testing.T) {
	e := loadNative(t, vertexConf)
	if e.HasErrors() {
		t.Fatal(e.Check())
	}
	b := e.Backends.V["gcp"]
	if b.APIStyle != APIStyleAnthropicVertex || b.VertexProject.V != "demo-project-123" || b.VertexLocationOf() != "global" {
		t.Fatalf("%+v", b)
	}
	if b.BaseURL != "https://aiplatform.googleapis.com" {
		t.Errorf("base_url = %q", b.BaseURL)
	}
	show := e.Show()
	for _, want := range []string{`backends.gcp.vertex_project`, `"demo-project-123"`, `backends.gcp.vertex_location`, `"global"`, "anthropic-vertex"} {
		if !strings.Contains(show, want) {
			t.Errorf("no %q in\n%s", want, show)
		}
	}
}

func TestVertexHosts(t *testing.T) {
	for location, want := range map[string]string{
		"global":       "https://aiplatform.googleapis.com",
		"us":           "https://aiplatform.us.rep.googleapis.com",
		"eu":           "https://aiplatform.eu.rep.googleapis.com",
		"us-east5":     "https://us-east5-aiplatform.googleapis.com",
		"europe-west1": "https://europe-west1-aiplatform.googleapis.com",
	} {
		if got := VertexHost(location); got != want {
			t.Errorf("%s: %s, want %s", location, got, want)
		}
		e := loadNative(t, vertexConf+"vertex_location = \""+location+"\"\n")
		if e.HasErrors() || e.Backends.V["gcp"].BaseURL != want {
			t.Errorf("%s: %v %+v", location, e.Check(), e.Backends.V["gcp"])
		}
	}
}

func TestVertexValidation(t *testing.T) {
	const head = "[backends.gcp]\napi_style = \"anthropic-vertex\"\napi_key_helper = [\"/opt/bin/token\"]\n"
	for name, tc := range map[string]struct{ conf, path, text string }{
		"no project":                {head, "backends.gcp.vertex_project", "needs vertex_project"},
		"a project that's a path":   {head + "vertex_project = \"a/b/c-123\"\n", "backends.gcp.vertex_project", "isn't a Google Cloud project ID"},
		"an upper case project":     {head + "vertex_project = \"Demo-Project\"\n", "backends.gcp.vertex_project", "project ID"},
		"a location with a slash":   {head + "vertex_project = \"demo-project-123\"\nvertex_location = \"us/x\"\n", "backends.gcp.vertex_location", "isn't"},
		"a location in capitals":    {head + "vertex_project = \"demo-project-123\"\nvertex_location = \"Global\"\n", "backends.gcp.vertex_location", "isn't"},
		"a beta header":             {head + "vertex_project = \"demo-project-123\"\n[backends.gcp.headers]\nanthropic-beta = \"x\"\n", "backends.gcp.headers", "anthropic-beta"},
		"an x-api-key scheme":       {head + "vertex_project = \"demo-project-123\"\nauth_scheme = \"x-api-key\"\n", "backends.gcp.auth_scheme", "bearer"},
		"the keys on another style": {"[backends.gcp]\nbase_url = \"https://g.example.com\"\nvertex_project = \"demo-project-123\"\n", "backends.gcp.vertex_project", "for api_style"},
		"a model on another style":  {head + "vertex_project = \"demo-project-123\"\n[backends.gcp.models.\"gpt-*\"]\napi_style = \"openai\"\n", "backends.gcp.models.gpt-*.api_style", "backend of its own"},
		"vertex among other models": {"[backends.gcp]\nbase_url = \"https://g.example.com\"\n[backends.gcp.models.\"claude-*\"]\napi_style = \"anthropic-vertex\"\n", "backends.gcp.models.claude-*.api_style", "backend of its own"},
	} {
		t.Run(name, func(t *testing.T) {
			e := loadNative(t, tc.conf)
			if !hasIssue(e, tc.path, tc.text) {
				t.Errorf("no issue at %s with %q in %v", tc.path, tc.text, e.Check())
			}
			if _, ok := e.Backends.V["gcp"]; ok {
				t.Error("the backend was kept")
			}
		})
	}
}

func TestVertexBackendNeedsNoBaseURLButOthersDo(t *testing.T) {
	e := loadNative(t, "[backends.x]\napi_key_env = \"K\"\n")
	if !hasIssue(e, "backends.x.base_url", "no base_url") {
		t.Errorf("%v", e.Check())
	}
}

func TestVertexBaseURLCanBeSetForATestOrAProxy(t *testing.T) {
	e := loadNative(t, vertexConf+"base_url = \"http://127.0.0.1:9999\"\n")
	if e.HasErrors() || e.Backends.V["gcp"].BaseURL != "http://127.0.0.1:9999" {
		t.Errorf("%v %+v", e.Check(), e.Backends.V["gcp"])
	}
}

func TestVertexIsNotAGatewayStyle(t *testing.T) {
	if ValidAPIStyle(APIStyleAnthropicVertex) || !ValidAPIStyle("anthropic") || !ValidAPIStyle("openai") {
		t.Error("a gateway has an address and a key, and no project")
	}
}

func TestVertexInvalidStyleMessageNamesIt(t *testing.T) {
	e := loadNative(t, "[backends.x]\nbase_url = \"https://g.example.com\"\napi_style = \"gemini\"\n")
	if !hasIssue(e, "backends.x.api_style", "anthropic-vertex") {
		t.Errorf("%v", e.Check())
	}
}
