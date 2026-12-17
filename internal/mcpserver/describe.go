package mcpserver

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/dropshelf/dropshelf/internal/api"
)

// Description is the server's tools, resources and resource templates as data, for documentation.
// It carries no server version, so the checked-in api/mcp.json changes only when a tool does.
type Description struct {
	Tools             []ToolDesc             `json:"tools"`
	Resources         []ResourceDesc         `json:"resources"`
	ResourceTemplates []ResourceTemplateDesc `json:"resourceTemplates"`
}

// ToolDesc is one tool. Requires names the instance switch the tool needs, empty when it needs none.
type ToolDesc struct {
	Name         string               `json:"name"`
	Description  string               `json:"description"`
	InputSchema  any                  `json:"inputSchema"`
	OutputSchema any                  `json:"outputSchema,omitempty"`
	Annotations  *mcp.ToolAnnotations `json:"annotations,omitempty"`
	Requires     string               `json:"requires,omitempty"`
}

// ResourceDesc is one fixed resource.
type ResourceDesc struct {
	URI         string `json:"uri"`
	Name        string `json:"name"`
	MIMEType    string `json:"mimeType,omitempty"`
	Description string `json:"description,omitempty"`
}

// ResourceTemplateDesc is one resource template.
type ResourceTemplateDesc struct {
	URITemplate string `json:"uriTemplate"`
	Name        string `json:"name"`
	MIMEType    string `json:"mimeType,omitempty"`
	Description string `json:"description,omitempty"`
}

// toolRequires is the instance switch each tool needs. Every registered tool has an entry, which a
// test holds, so a new tool cannot reach the documentation without saying what it needs.
var toolRequires = map[string]string{
	"list_drops": "", "get_drop": "", "list_versions": "", "create_upload": "",
	"publish_version": "", "rename_drop": "", "update_drop": "", "share_drop": "",
	"get_platform_guide": "", "delete_drop": "", "list_comments": "", "add_comment": "", "reply_to_comment": "",
	"write_drop_files": "", "list_drop_files": "", "read_drop_files": "", "get_type_guide": "", "fetch_from_drop": "",
	"list_collections": "platform.db", "list_documents": "platform.db", "import_collection": "platform.db",
	"delete_documents": "platform.db", "wipe_collection": "platform.db", "share_collection": "platform.db",
	"list_sources": "connectors", "describe_source": "connectors", "run_query": "connectors",
	"find_queries": "connectors.listedQueries", "ask_query": "connectors.listedQueries",
	"get_browser_link": "auth.browserLinks",
}

// DescribeConfig is the configuration the documentation is generated under: every feature
// switched on, so every tool and every config-dependent schema field is listed.
func DescribeConfig() Config {
	inst := api.InstanceRepr{BaseDomain: "drop.example.com"}
	inst.Platform.DB.Enabled = true
	inst.Platform.Assets.Enabled = true
	inst.Platform.Connectors.Enabled = true
	inst.Platform.Connectors.ListedQueries = true
	return Config{API: http.NotFoundHandler(), Drops: http.NotFoundHandler(), PublicBaseURL: "https://drop.example.com", Instance: inst,
		BrowserLinkTTL: time.Hour, BrowserLinkSessionTTL: time.Hour}
}

// Describe lists what the server built from cfg registers, by connecting a client to it in process.
func Describe(ctx context.Context, cfg Config) (*Description, error) {
	ct, st := mcp.NewInMemoryTransports()
	ss, err := newServer(cfg).Connect(ctx, st, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = ss.Close() }()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "mcpgen", Version: "0"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = cs.Close() }()

	d := &Description{Tools: []ToolDesc{}, Resources: []ResourceDesc{}, ResourceTemplates: []ResourceTemplateDesc{}}
	for t, err := range cs.Tools(ctx, nil) {
		if err != nil {
			return nil, err
		}
		req, ok := toolRequires[t.Name]
		if !ok {
			return nil, fmt.Errorf("mcpserver: tool %s has no toolRequires entry", t.Name)
		}
		d.Tools = append(d.Tools, ToolDesc{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema,
			OutputSchema: t.OutputSchema, Annotations: t.Annotations, Requires: req})
	}
	for r, err := range cs.Resources(ctx, nil) {
		if err != nil {
			return nil, err
		}
		d.Resources = append(d.Resources, ResourceDesc{URI: r.URI, Name: r.Name, MIMEType: r.MIMEType, Description: r.Description})
	}
	for r, err := range cs.ResourceTemplates(ctx, nil) {
		if err != nil {
			return nil, err
		}
		d.ResourceTemplates = append(d.ResourceTemplates, ResourceTemplateDesc{URITemplate: r.URITemplate, Name: r.Name, MIMEType: r.MIMEType, Description: r.Description})
	}
	slices.SortFunc(d.Tools, func(a, b ToolDesc) int { return cmp.Compare(a.Name, b.Name) })
	slices.SortFunc(d.Resources, func(a, b ResourceDesc) int { return cmp.Compare(a.URI, b.URI) })
	slices.SortFunc(d.ResourceTemplates, func(a, b ResourceTemplateDesc) int { return cmp.Compare(a.URITemplate, b.URITemplate) })
	return d, nil
}
