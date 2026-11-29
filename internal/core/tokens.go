package core

import (
	"errors"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/go-extras/errx"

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

// maxTokenFile is the most bytes a token file is read up to; a token and
// its newline are far shorter.
const maxTokenFile = 4096

// current reports whether the token file of the MCP client named name
// holds the token whose hash is hash, as a restore asks of each active
// client of a backup ([sqlite.Fence]). A missing or unreadable file, or
// one with another token, is not current: the client was revoked or its
// token rotated after the backup.
func (t tokenFiles) current(name, hash string) bool {
	n, err := domain.ParseClientName(name)
	if err != nil {
		return false
	}
	b, err := privfile.Read(t.Path(n), maxTokenFile)
	if err != nil {
		return false
	}
	tok, err := domain.ParseClientToken(strings.TrimSpace(string(b)))
	if err != nil {
		return false
	}
	stored, err := domain.ParseClientTokenHash(hash)
	return err == nil && stored.Matches(tok)
}

// removeRevoked removes the token files of the clients that a restore
// revoked; each holds a token that no client row accepts any more.
func (t tokenFiles) removeRevoked(names []string) error {
	var errs []error
	for _, name := range names {
		n, err := domain.ParseClientName(name)
		if err == nil {
			err = t.Remove(n)
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, errx.Wrap("remove the token file of MCP client "+name, err))
		}
	}
	return errors.Join(errs...)
}
