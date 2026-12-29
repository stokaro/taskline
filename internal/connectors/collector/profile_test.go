package collector_test

import (
	"context"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/connectors/collector"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
)

type storedProfile struct {
	contract.SecretStore
	data string
}

func (s storedProfile) Get(context.Context, string) ([]byte, error) { return []byte(s.data), nil }

func TestInstalledProfileConfigurationIsCheckedBeforeStorage(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	conn, err := domain.CreateSourceConnection(domain.NewSourceConnection{
		ID:            parse(c, domain.ParseSourceConnectionID, "0d000000-0000-4000-8000-000000000001"),
		WorkspaceID:   parse(c, domain.ParseWorkspaceID, "0a000000-0000-4000-8000-000000000001"),
		AccessProfile: parse(c, domain.ParseSourceAccessProfileID, "0f000000-0000-4000-8000-000000000001"),
		Organization:  parse(c, domain.ParseOrganizationID, "0c000000-0000-4000-8000-000000000001"),
		Provider:      "slack", Account: "TACME/UONE/acme", Resources: []string{"CPLAN"}, At: minute(0),
		By: parse(c, domain.ParsePrincipalID, "0b000000-0000-4000-8000-000000000001"),
	})
	c.Assert(err, qt.IsNil)
	const budget = "b0000000-0000-4000-8000-000000000001"
	digest := strings.Repeat("ab", 32)
	profile := `{"account":"TACME/UONE/acme","resource":"CPLAN","provider":"slack",
        "organization_id":"` + conn.Organization().String() + `","tool":"read_messages","definition_sha256":"` + digest + `",
        "endpoint":"https://acme.example.test","classification":"read","budget_id":"` + budget + `",
        "cli":{"engine":"claude","executable":"/opt/bin/vendor","version":"1.2.3","home":"/private/login"}}`
	c.Assert(collector.CheckProfile([]byte(profile), conn), qt.IsNil)
	load := func(s string) (collector.InferenceProfile, error) {
		return collector.LoadInferenceProfile(c.Context(), storedProfile{data: s}, conn)
	}
	foundCLI, err := load(profile)
	c.Assert(err, qt.IsNil)
	c.Assert(foundCLI.Budget.String(), qt.Equals, budget)
	c.Assert(foundCLI.CLI.Engine, qt.Equals, "claude")
	_, err = load("")
	c.Assert(err, qt.IsNotNil)
	_, err = collector.LoadInferenceProfile(c.Context(), storedProfile{data: profile}, domain.SourceConnection{})
	c.Assert(err, qt.IsNotNil)
	c.Assert(collector.CheckProfile([]byte(strings.Replace(profile, "claude", "codex", 1)), conn), qt.IsNil)
	direct, _, found := strings.Cut(profile, `,"classification"`)
	c.Assert(found, qt.IsTrue)
	c.Assert(collector.CheckProfile([]byte(direct+"}"), conn), qt.IsNil)
	_, err = load(direct + "}")
	c.Assert(err, qt.IsNotNil)
	c.Assert(collector.CheckProfile([]byte(direct+`,"classification":"other"}`), conn), qt.IsNotNil)
	for _, edit := range [][2]string{
		{"claude", "other"},
		{"1.2.3", "latest"},
		{"/private/login", "relative"},
		{"/opt/bin/vendor", "relative"},
		{budget, "bad"},
		{`"read"`, `"write"`},
		{`"read"`, `""`},
		{"read_messages", ""},
		{digest, digest[1:]},
		{digest, digest + "0"},
		{digest, "zz" + digest[2:]},
		{"TACME", "TOTHER"},
		{"CPLAN", "COTHER"},
		{"slack", "jira"},
		{conn.Organization().String(), "other"},
		{"https:", "http:"},
		{`"endpoint":`, `"directory":"/opt","endpoint":`},
		{`"endpoint":`, `"executable":"/opt/tool","endpoint":`},
		{`"endpoint":`, `"env":["LANG=C"],"arguments":["test"],"endpoint":`},
		{`"endpoint":`, `"env":["LANG=C"],"endpoint":`},
		{`"endpoint":`, `"arguments":["test"],"endpoint":`},
	} {
		altered := strings.Replace(profile, edit[0], edit[1], 1)
		_, err = load(altered)
		c.Check(err, qt.IsNotNil)
		c.Check(collector.CheckProfile([]byte(altered), conn), qt.IsNotNil, qt.Commentf("%s -> %s", edit[0], edit[1]))
	}
}
