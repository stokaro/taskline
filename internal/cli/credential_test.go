package cli_test

import (
	"context"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local"
)

type fakeCredentialRegistration struct {
	local.CredentialService

	requests chan application.AddCredential
}

func (f fakeCredentialRegistration) AddCredential(
	_ context.Context, _ application.Actor, cmd application.AddCredential,
) (application.MutationResult, error) {
	cmd.Secret = append([]byte(nil), cmd.Secret...)
	f.requests <- cmd
	return application.MutationResult{
		Outcome: application.OutcomeApplied, CommandType: application.CommandAddCredential,
		Affected: []application.Affected{{Kind: application.KindCredential, ID: "285db84d-3ba0-42ad-8393-05a024fb7727", Revision: 1}},
	}, nil
}

func TestCredentialCLIUsesPrivateInputAndKeepsOrganization(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	core := newFakeCore(c)
	requests := make(chan application.AddCredential, 1)
	core.CredentialService = fakeCredentialRegistration{requests: requests}
	h.serve(core)
	const secret = "synthetic-model-key"
	h.env.Stdin = strings.NewReader(secret + "\r\n")
	const organization = "fbcea08c-688a-41d4-9bc3-278a293d7220"
	lines := h.ok("credential", "add", "openai", "Planning", "--organization", organization,
		"--model", "example", "--endpoint", "https://example.test")
	c.Assert(lines, qt.Contains, "285db84d-3ba0-42ad-8393-05a024fb7727")
	c.Assert(lines, qt.Not(qt.Contains), secret)
	cmd := sentCommand(c, requests)
	c.Assert(cmd.Provider, qt.Equals, domain.ProviderOpenAI)
	c.Assert(cmd.Organization.String(), qt.Equals, organization)
	c.Assert(string(cmd.Secret) == secret, qt.IsTrue)
}

func TestInstalledCredentialUsesOneLocalEndpointWithoutAnAPIKey(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	core := newFakeCore(c)
	requests := make(chan application.AddCredential, 1)
	core.CredentialService = fakeCredentialRegistration{requests: requests}
	h.serve(core)
	const source = "0ea1026d-0000-4000-8000-000000000003"
	args := []string{"credential", "add", "openai", "Planning", "--cli-source", source, "--model", "example"}
	lines := h.ok(args...)
	cmd := sentCommand(c, requests)
	c.Assert(lines, qt.Contains, "285db84d-3ba0-42ad-8393-05a024fb7727")
	c.Assert(cmd.Endpoints, qt.DeepEquals, []string{"taskline-cli://" + source})
	c.Assert(string(cmd.Secret), qt.Equals, "installed-cli")
	h.fails(append(args, "--token-file", "/not/a/token")...)
	h.fails(append(args, "--endpoint", "https://example.test")...)
	for _, bad := range []string{"invalid", source + "/more", source + "?x", strings.ToUpper(source)} {
		h.fails("credential", "add", "openai", "Invalid", "--cli-source", bad, "--model", "example")
	}
	c.Assert(len(requests), qt.Equals, 0)
}
