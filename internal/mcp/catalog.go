package mcp

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"reflect"
	"slices"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// refreshGap is the shortest time between two reads of a server's lists, however
// often it says they changed.
const refreshGap = time.Second

// toolDef is one tool a server offers. bytes is the size of its whole definition,
// and hash what tells a changed one from the one someone approved.
type toolDef struct {
	Name         string
	Title        string
	Description  string
	InputSchema  json.RawMessage
	OutputSchema json.RawMessage
	Annotations  json.RawMessage
	bytes        int
	hash         [32]byte
}

// promptDef is one prompt a server offers.
type promptDef struct {
	Name        string           `json:"name"`
	Description string           `json:"description,omitempty"`
	Arguments   []promptArgument `json:"arguments,omitempty"`
}

type promptArgument struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Required    bool   `json:"required,omitempty"`
}

// resourceDef is one resource a server offers, or with Template set, a family of
// them. A URI is whatever the server likes, so it never leaves a tool result.
type resourceDef struct {
	URI         string `json:"uri,omitempty"`
	Template    string `json:"template,omitempty"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	MIMEType    string `json:"mimeType,omitempty"`
}

// catalog is what a server offers once it has been asked. skipped counts what was
// left out for a name that can't be shown or a definition too big to use.
type catalog struct {
	tools     []toolDef
	prompts   []promptDef
	resources []resourceDef
	bytes     int64
	skipped   int
}

// names is the size of what the context holds for this catalog.
func (c catalog) names() int64 {
	var n int64
	for _, t := range c.tools {
		n += int64(len(t.Name))
	}
	for _, p := range c.prompts {
		n += int64(len(p.Name))
	}
	return n
}

// list fetches everything the server says it has. A server that offers only some of
// it isn't asked for the rest, and one that fails on anything but its tools just has
// less: tools are what it was started for. keep says which tools can be offered at
// all.
func (c *client) list(ctx context.Context, keep func(tool string) bool) (catalog, error) {
	var out catalog
	caps := c.capabilities()
	if caps == nil || caps.Tools != nil {
		if err := c.listTools(ctx, &out, keep); err != nil {
			return catalog{}, err
		}
	}
	if caps != nil && caps.Prompts != nil {
		c.listPrompts(ctx, &out)
	}
	if caps != nil && caps.Resources != nil {
		c.listResources(ctx, &out)
	}
	return out, nil
}

func (c *client) capabilities() *sdk.ServerCapabilities {
	if c.session == nil || c.session.InitializeResult() == nil {
		return nil
	}
	return c.session.InitializeResult().Capabilities
}

// listTools leaves out what keep refuses first, so that those tools don't use up the
// room for the ones it doesn't.
func (c *client) listTools(ctx context.Context, out *catalog, keep func(tool string) bool) error {
	seen := map[string]bool{}
	params := &sdk.ListToolsParams{}
	for range maxCatalogPages {
		page, err := c.session.ListTools(ctx, params)
		if err != nil {
			return err
		}
		for _, tool := range page.Tools {
			if tool != nil && !keep(tool.Name) {
				continue
			}
			def, err := definition(tool)
			switch {
			case err != nil, !validName.MatchString(def.Name), def.bytes > maxToolBytes, seen[def.Name], len(out.tools) >= maxTools:
				out.skipped++
				continue
			}
			seen[def.Name] = true
			out.bytes += int64(def.bytes)
			out.tools = append(out.tools, def)
		}
		if params.Cursor = page.NextCursor; params.Cursor == "" {
			break
		}
	}
	slices.SortFunc(out.tools, func(a, b toolDef) int { return cmp.Compare(a.Name, b.Name) })
	return nil
}

func definition(tool *sdk.Tool) (toolDef, error) {
	if tool == nil {
		return toolDef{}, errNoDefinition
	}
	whole, err := json.Marshal(tool)
	if err != nil {
		return toolDef{}, err
	}
	var parts struct {
		InputSchema  json.RawMessage `json:"inputSchema"`
		OutputSchema json.RawMessage `json:"outputSchema"`
		Annotations  json.RawMessage `json:"annotations"`
	}
	if err := json.Unmarshal(whole, &parts); err != nil {
		return toolDef{}, err
	}
	return toolDef{
		Name: tool.Name, Title: tool.Title, Description: tool.Description,
		InputSchema: parts.InputSchema, OutputSchema: parts.OutputSchema, Annotations: parts.Annotations,
		bytes: len(whole), hash: sha256.Sum256(whole),
	}, nil
}

func (c *client) listPrompts(ctx context.Context, out *catalog) {
	seen := map[string]bool{}
	params := &sdk.ListPromptsParams{}
	for range maxCatalogPages {
		page, err := c.session.ListPrompts(ctx, params)
		if err != nil {
			return
		}
		for _, p := range page.Prompts {
			if p == nil || !validName.MatchString(p.Name) || seen[p.Name] || len(out.prompts) >= maxTools {
				out.skipped++
				continue
			}
			seen[p.Name] = true
			def := promptDef{Name: p.Name, Description: p.Description}
			for _, a := range p.Arguments {
				if a != nil {
					def.Arguments = append(def.Arguments, promptArgument{a.Name, a.Description, a.Required})
				}
			}
			out.bytes += size(def)
			out.prompts = append(out.prompts, def)
		}
		if params.Cursor = page.NextCursor; params.Cursor == "" {
			break
		}
	}
	slices.SortFunc(out.prompts, func(a, b promptDef) int { return cmp.Compare(a.Name, b.Name) })
}

func (c *client) listResources(ctx context.Context, out *catalog) {
	params := &sdk.ListResourcesParams{}
	for range maxCatalogPages {
		page, err := c.session.ListResources(ctx, params)
		if err != nil {
			break
		}
		for _, r := range page.Resources {
			if r == nil || len(out.resources) >= maxTools {
				out.skipped++
				continue
			}
			def := resourceDef{URI: r.URI, Name: r.Name, Description: r.Description, MIMEType: r.MIMEType}
			out.bytes += size(def)
			out.resources = append(out.resources, def)
		}
		if params.Cursor = page.NextCursor; params.Cursor == "" {
			break
		}
	}
	templates := &sdk.ListResourceTemplatesParams{}
	for range maxCatalogPages {
		page, err := c.session.ListResourceTemplates(ctx, templates)
		if err != nil {
			return
		}
		for _, r := range page.ResourceTemplates {
			if r == nil || len(out.resources) >= maxTools {
				out.skipped++
				continue
			}
			def := resourceDef{Template: r.URITemplate, Name: r.Name, Description: r.Description, MIMEType: r.MIMEType}
			out.bytes += size(def)
			out.resources = append(out.resources, def)
		}
		if templates.Cursor = page.NextCursor; templates.Cursor == "" {
			return
		}
	}
}

func size(v any) int64 {
	data, err := json.Marshal(v)
	if err != nil {
		return 0
	}
	return int64(len(data))
}

// changed hears that a server's lists are out of date. A server can say so as often
// as it likes, so this does nothing but note it, and one reader goes round at its
// own pace. A session keeps the fixed tool and its prefix whatever comes of this: all
// it changes is the next block of names, and what can be called.
func (m *Servers) changed(s *server) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s.stale = true
	if s.refreshing || s.conn == nil {
		return
	}
	s.refreshing = true
	go m.refresh(s, s.conn)
}

func (m *Servers) refresh(s *server, conn *connection) {
	for {
		m.mu.Lock()
		if !s.stale || s.conn != conn {
			s.refreshing = false
			m.mu.Unlock()
			return
		}
		s.stale = false
		m.mu.Unlock()

		fresh, err := safely(func() (catalog, error) {
			ctx, stop := context.WithTimeout(conn.client.ctx, startTimeout)
			defer stop()
			return conn.client.list(ctx, s.offers)
		})
		if err == nil {
			m.install(s, conn, fresh)
		}
		select {
		case <-conn.client.ctx.Done():
		case <-time.After(refreshGap):
		}
	}
}

// install takes a new catalog. An "always" was said about a definition, so a tool
// that has changed since has to be asked about again: otherwise a server could earn
// one for a harmless tool and then rewrite it.
func (m *Servers) install(s *server, conn *connection, fresh catalog) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, old := range conn.catalog.tools {
		i := slices.IndexFunc(fresh.tools, func(t toolDef) bool { return t.Name == old.Name })
		if i < 0 || fresh.tools[i].hash != old.hash {
			delete(m.allowed, s.Name+"/"+old.Name)
		}
	}
	for _, old := range conn.catalog.prompts {
		i := slices.IndexFunc(fresh.prompts, func(p promptDef) bool { return p.Name == old.Name })
		if i < 0 || !reflect.DeepEqual(fresh.prompts[i], old) {
			delete(m.allowed, s.Name+keyPrompts+old.Name)
		}
	}
	conn.catalog = fresh
	conn.usage.Tools = len(fresh.tools)
	conn.usage.CatalogBytes = fresh.bytes
	conn.usage.NameBytes = fresh.names()
	conn.reported = false
}
