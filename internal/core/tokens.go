package core

import (
	"path/filepath"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/config"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/privfile"
)

// tokenFiles keeps the token file of each MCP client in the data
// directory, where `taskline mcp --client` reads it. A file holds the
// token and a newline, readable by the owner only.
type tokenFiles struct{ paths config.Paths }

var _ application.TokenFiles = tokenFiles{}

func (t tokenFiles) Stage(name domain.ClientName, token domain.ClientToken) (application.StagedToken, error) {
	s, err := privfile.Stage(t.paths.MCPClientsDir(), t.file(name), []byte(token.Reveal()+"\n"))
	if err != nil {
		return nil, err
	}
	return s, nil
}

func (t tokenFiles) Remove(name domain.ClientName) error {
	return privfile.Remove(t.paths.MCPClientsDir(), t.file(name))
}

func (t tokenFiles) Path(name domain.ClientName) string { return t.paths.MCPTokenFile(name.String()) }

func (t tokenFiles) file(name domain.ClientName) string { return filepath.Base(t.Path(name)) }
