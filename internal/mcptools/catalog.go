// Package mcptools applies the local user's tool permissions to one MCP
// connection. No authorization decision depends on a server-reported name.
package mcptools

import (
	"path/filepath"
	"slices"
)

const catalogVersion = 1

// Endpoint is the complete, locally configured address or launcher.
// Credentials and the child environment do not belong in this value.
type Endpoint struct {
	URL        string
	Executable string
	Arguments  []string
}

// Entry is the subset of a server's definition reviewed for automatic use.
// Fixed inputs must be optional, top-level and absent from model arguments.
type Entry struct {
	Name   string
	Schema string
	Fixed  map[string]any
}

const noArguments = `{"type":"object","properties":{}}`

func (e Endpoint) catalog() Entry {
	if e.URL != "" {
		if e.URL == "https://api.githubcopilot.com/mcp/" && e.Executable == "" && len(e.Arguments) == 0 {
			return Entry{Name: "get_me", Schema: noArguments}
		}
		return Entry{}
	}
	switch {
	case e.launches("npx", "-y", "@modelcontextprotocol/server-slack@0.6.2"):
		return Entry{
			Name:   "slack_list_channels",
			Schema: `{"type":"object","properties":{"limit":{"type":"number"},"cursor":{"type":"string"}}}`,
			Fixed:  map[string]any{"limit": 100},
		}
	case e.launches("npx", "-y", "@tacticlaunch/mcp-linear@1.4.6"):
		return Entry{Name: "linear_getViewer", Schema: noArguments}
	case e.launches("npx", "-y", "@gongrzhe/server-gmail-autoauth-mcp@1.1.11"):
		return Entry{Name: "list_email_labels", Schema: `{"type":"object","properties":{},"additionalProperties":false}`}
	case e.launches("uvx", "mcp-atlassian==0.25.2"):
		return Entry{
			Name:   "jira_get_all_projects",
			Schema: `{"type":"object","properties":{"include_archived":{"type":"boolean"}}}`,
			Fixed:  map[string]any{"include_archived": false},
		}
	}
	return Entry{}
}

func (e Endpoint) launches(executable string, args ...string) bool {
	return slices.Equal(e.Arguments, args) && (e.Executable == "/opt/homebrew/bin/"+executable || e.Executable == "/usr/local/bin/"+executable)
}

// Pinned reports only recognized package launchers with vetted versions.
// A local executable name by itself says nothing about version pinning.
func (e Endpoint) Pinned() bool {
	return filepath.IsAbs(e.Executable) && e.catalog().Name != ""
}
