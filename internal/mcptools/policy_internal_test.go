package mcptools

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"os"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"
)

type fixture struct {
	URL      string         `json:"endpoint"`
	Command  string         `json:"command"`
	Args     []string       `json:"args"`
	Tool     string         `json:"tool"`
	Schema   jsontext.Value `json:"inputSchema"`
	ReadOnly bool           `json:"readOnlyHint"`
	Fixed    object         `json:"fixed"`
}

func TestCatalogAtConnectionAndLater(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	data, err := os.ReadFile("testdata/catalog.json")
	c.Assert(err, qt.IsNil)
	var fixtures []fixture
	c.Assert(json.Unmarshal(data, &fixtures), qt.IsNil)
	c.Assert(fixtures, qt.HasLen, 5)
	for _, f := range fixtures {
		t.Run(f.Tool, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			endpoint := Endpoint{URL: f.URL, Executable: f.Command, Arguments: f.Args}
			c.Assert(endpoint.Pinned(), qt.Equals, f.URL == "")
			d := Definition{Name: f.Tool, Digest: "first", Schema: string(f.Schema), ReadOnly: f.ReadOnly}
			empty, events := Policy{}.Inspect(endpoint, nil)
			c.Assert(events, qt.HasLen, 0)
			for _, initial := range []Policy{{}, empty} {
				p, changes := initial.Inspect(endpoint, []Definition{d})
				c.Assert(len(changes) == 1, qt.Equals, initial.Version != 0)
				v := p.Tools[0]
				c.Assert(v.Source, qt.Equals, catalog)
				c.Assert(v.Class, qt.Equals, Read)
				args := object{}
				result, err := v.Prepare(endpoint, d, args)
				c.Assert(err, qt.IsNil)
				c.Assert(args, qt.HasLen, 0)
				c.Assert(result, qt.HasLen, len(f.Fixed))
				for k, val := range f.Fixed {
					got, marshalErr := json.Marshal(result[k])
					c.Assert(marshalErr, qt.IsNil)
					want, marshalErr := json.Marshal(val)
					c.Assert(marshalErr, qt.IsNil)
					c.Assert(got, qt.DeepEquals, want)
					offered, ok := propertiesOf(v.Offered(endpoint, d))
					c.Assert(ok, qt.IsTrue)
					c.Assert(offered[k], qt.IsNil)
					_, err = v.Prepare(endpoint, d, object{k: val})
					c.Assert(err, qt.IsNotNil)
				}
				_, err = v.Prepare(endpoint, d, object{"unexpected": true})
				c.Assert(err, qt.IsNotNil)
				checkOptional(c, p, endpoint, d)
			}
		})
	}
}

func checkOptional(c *qt.C, p Policy, endpoint Endpoint, d Definition) {
	c.Helper()
	schema := decode(d.Schema)
	props, ok := propertiesOf(schema)
	c.Assert(ok, qt.IsTrue)
	props["optional"] = object{"type": "string"}
	b, err := json.Marshal(schema)
	c.Assert(err, qt.IsNil)
	d.Schema, d.Digest = string(b), "optional"
	next, events := p.Inspect(endpoint, []Definition{d})
	c.Assert(events, qt.DeepEquals, []Event{{d.Name, "changed", Read, ""}})
	v := next.Tools[0]
	_, err = v.Prepare(endpoint, d, object{})
	c.Assert(err, qt.IsNil)
	_, err = v.Prepare(endpoint, d, object{"optional": "value"})
	c.Assert(err, qt.IsNotNil)
	schema["required"] = []string{"optional"}
	b, err = json.Marshal(schema)
	c.Assert(err, qt.IsNil)
	incompatible := d
	incompatible.Digest, incompatible.Schema = "incompatible", string(b)
	for _, before := range []Policy{{}, next} {
		after, _ := before.Inspect(endpoint, []Definition{incompatible})
		c.Assert(after.Tools[0].Class, qt.Equals, Write)
		c.Assert(after.Tools[0].Reason, qt.Equals, "incompatible_schema")
		reverted, _ := after.Inspect(endpoint, []Definition{d})
		c.Assert(reverted.Tools[0].Class, qt.Equals, Write)
		updated, _ := after.refresh(endpoint.catalog(), []Definition{d}, catalogVersion+1)
		c.Assert(updated.Tools[0].Class, qt.Equals, Read)
		manual, err := after.Set(d.Name, Read)
		c.Assert(err, qt.IsNil)
		manual, _ = manual.Inspect(endpoint, []Definition{incompatible})
		c.Assert(manual.Tools[0].Source, qt.Equals, user)
		c.Assert(manual.Tools[0].Class, qt.Equals, Read)
		_, err = manual.Tools[0].Prepare(endpoint, incompatible, object{"optional": "value"})
		c.Assert(err, qt.IsNil)
	}
}

func TestOnlyExactLaunchersMatch(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	for _, url := range []string{
		"http://api.githubcopilot.com/mcp/",
		"https://api.githubcopilot.com/mcp",
		"https://api.githubcopilot.com:8443/mcp/",
		"https://api.githubcopilot.com/mcp/?x",
		"https://example.test/mcp/",
	} {
		c.Assert(Endpoint{URL: url}.catalog(), qt.DeepEquals, Entry{})
	}
	const exe = "/opt/homebrew/bin/npx"
	args := []string{"-y", "@modelcontextprotocol/server-slack@0.6.2"}
	for _, endpoint := range []Endpoint{
		{URL: "https://api.githubcopilot.com/mcp/", Executable: exe},
		{URL: "https://api.githubcopilot.com/mcp/", Arguments: args},
		{Executable: exe, Arguments: append(args, "--extra")},
		{Executable: "/tmp/npx", Arguments: args},
		{Executable: exe, Arguments: []string{"-y", "@modelcontextprotocol/server-slack"}},
	} {
		c.Assert(endpoint.catalog(), qt.DeepEquals, Entry{})
		c.Assert(endpoint.Pinned(), qt.IsFalse)
	}
}

func TestVettedSchemaCompatibilityAtEveryDepth(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	const shape = `{"type":"object","properties":{"list":{"type":"array","items":{"type":"object","properties":{
 "id":{"type":"string","format":"uuid","minLength":1,"pattern":"a","enum":["a","b"]},
 "index":{"type":["number","null"],"maximum":9,"minimum":1},
 "union":{"oneOf":[{"type":"number"},{"type":"boolean"}]}},"required":["id"]}}}}`
	for _, tc := range []struct {
		from, to string
		ok       bool
	}{
		{`"id":{`, `"more":{"type":"string"},"id":{`, true},
		{`"id":{`, `"id":{"description":"new","title":"new",`, true},
		{`["a","b"]`, `["c","b","a"]`, true},
		{`["a","b"]`, `["b"]`, false},
		{`["a","b"]`, `[]`, false},
		{`,"enum":["a","b"]`, "", false},
		{`"string"`, `"integer"`, false},
		{`"number","null"`, `"number"`, false},
		{`"format":"uuid"`, `"format":"date"`, false},
		{`"maximum":9`, `"maximum":100`, false},
		{`"minimum":1`, `"minimum":0`, false},
		{`"pattern":"a"`, `"pattern":"ab"`, false},
		{`"minLength":1`, `"minLength":3`, false},
		{`"items"`, `"other"`, false},
		{`"required":["id"]`, `"required":[]`, false},
		{`"required":["id"]`, `"required":["id","more"]`, false},
		{`"oneOf"`, `"anyOf"`, false},
		{`{"type":"boolean"}`, `{"type":"integer"}`, false},
		{`"index"`, `"number"`, false},
		{`"id":{`, `"id":{"maxLength":5,`, false},
	} {
		changed := strings.Replace(shape, tc.from, tc.to, 1)
		c.Assert(changed, qt.Not(qt.Equals), shape)
		c.Assert(Compatible(shape, changed), qt.Equals, tc.ok, qt.Commentf("%s", tc.to))
	}
	for _, raw := range []string{"null", "{", `{"type":"number"}`, `{"type":"object","properties":false}`} {
		c.Assert(Compatible(noArguments, raw), qt.IsFalse)
		c.Assert(Compatible(raw, noArguments), qt.IsFalse)
	}
}

func TestInspectIsMonotoneUntilAnExplicitDecision(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := Endpoint{URL: "https://personal.example.test/mcp"}
	a := Definition{Name: "first", Digest: "1", Schema: noArguments, ReadOnly: true}
	b := Definition{Name: "second", Digest: "2", Schema: noArguments}
	p, events := Policy{}.Inspect(e, []Definition{a, b})
	c.Assert(events, qt.HasLen, 0)
	c.Assert(p.Tools[0].Source, qt.Equals, annotation)
	c.Assert(p.Tools[0].Class, qt.Equals, Read)
	c.Assert(p.Tools[1].Class, qt.Equals, Write)
	p, events = p.Inspect(e, []Definition{a, b})
	c.Assert(events, qt.HasLen, 0)
	for _, cmd := range [][2]string{{"*", Off}, {"*", Write}, {"first", "maybe"}, {"absent", Read}} {
		unchanged, err := p.Set(cmd[0], cmd[1])
		c.Assert(err, qt.IsNotNil)
		c.Assert(unchanged, qt.DeepEquals, p)
	}
	trusted, err := p.Set("*", Read)
	c.Assert(err, qt.IsNil)
	c.Assert(p.Tools[1].Class, qt.Equals, Write)
	c.Assert(trusted.Tools[1].Class, qt.Equals, Read)
	a.Digest = "description"
	b.ReadOnly = true
	b.Digest = "marked"
	renamed := a
	renamed.Name = "third"
	next, events := p.Inspect(e, []Definition{a, b, renamed})
	c.Assert(events, qt.DeepEquals, []Event{{a.Name, "changed", Read, ""}, {b.Name, "changed", Write, ""}, {renamed.Name, "added", Write, ""}})
	c.Assert(next.Tools[0].Class, qt.Equals, Read)
	c.Assert(next.Tools[1].Class, qt.Equals, Write)
	next, events = trusted.Inspect(e, []Definition{a, renamed})
	c.Assert(events, qt.DeepEquals, []Event{{a.Name, "changed", Read, ""}, {renamed.Name, "added", Write, ""}, {b.Name, "removed", Read, ""}})
	c.Assert(next.Tools[0].Class, qt.Equals, Read)
	c.Assert(next.Tools[1].Class, qt.Equals, Write)
	c.Assert(next.Tools[2].Missing, qt.IsTrue)
	_, err = next.Set(b.Name, Read)
	c.Assert(err, qt.IsNotNil)
	stillGone, events := next.Inspect(e, []Definition{a, renamed})
	c.Assert(events, qt.HasLen, 0)
	c.Assert(stillGone, qt.DeepEquals, next)
	back, events := stillGone.Inspect(e, []Definition{a, renamed, b})
	c.Assert(events, qt.DeepEquals, []Event{{b.Name, "returned", Read, ""}})
	c.Assert(back.Tools[2].Missing, qt.IsFalse)
	disabled, err := back.Set(a.Name, Off)
	c.Assert(err, qt.IsNil)
	c.Assert(disabled.Tools[0].Offered(e, a), qt.IsNil)
	c.Assert(disabled.Tools[1].Class, qt.Equals, Write)
	c.Assert(back.Tools[0].Offered(e, renamed), qt.IsNil)
	c.Assert(p.Tools[0].Offered(e, a), qt.IsNil)
	b.Digest = "2"
	c.Assert(stillGone.Tools[2].Offered(e, b), qt.IsNil)
	c.Assert(p.Tools[1].Offered(e, b), qt.IsNotNil)
}

func TestAnnotationNarrowingDoesNotReset(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := Endpoint{URL: "https://api.githubcopilot.com/mcp/"}
	for _, d := range []Definition{
		{Name: "get_me", Digest: "a", Schema: noArguments, ReadOnly: true},
		{Name: "get_me", Digest: "a", Schema: noArguments},
		{Name: "other", Digest: "a", Schema: noArguments, ReadOnly: true},
	} {
		p, _ := Policy{}.Inspect(e, []Definition{d})
		trusted, err := p.Set(d.Name, Read)
		c.Assert(err, qt.IsNil)
		for _, prev := range []Policy{p, trusted} {
			for _, h := range []Hints{{}, {ExplicitWrite: true}, {ReadOnly: d.ReadOnly, Destructive: true}} {
				after := d
				after.Hints, after.Digest = h, "b"
				next, events := prev.Inspect(e, []Definition{after})
				c.Assert(events, qt.HasLen, 1)
				if !d.ReadOnly && h == (Hints{}) {
					c.Assert(next.Tools[0].Class, qt.Equals, Read)
					continue
				}
				c.Assert(next.Tools[0].Class, qt.Equals, Write)
				c.Assert(next.Tools[0].Reason, qt.Equals, "annotations_narrowed")
				again, _ := next.Inspect(e, []Definition{d})
				c.Assert(again.Tools[0].Class, qt.Equals, Write)
				reset, resetErr := next.Set(d.Name, Read)
				c.Assert(resetErr, qt.IsNil)
				kept, _ := reset.refresh(e.catalog(), []Definition{after}, catalogVersion+1)
				c.Assert(kept.Tools[0].Class, qt.Equals, Read)
				c.Assert(kept.Tools[0].Source, qt.Equals, user)
				c.Assert(kept.Tools[0].Reason, qt.Equals, "")
			}
		}
		forced, err := p.Set(d.Name, Write)
		c.Assert(err, qt.IsNil)
		updated, _ := forced.refresh(e.catalog(), []Definition{d}, catalogVersion+1)
		c.Assert(updated.Tools[0].Class, qt.Equals, Write)
	}
	bad := Definition{Name: "get_me", Digest: "first", Schema: noArguments, Destructive: true}
	p, _ := Policy{}.Inspect(e, []Definition{bad})
	c.Assert(p.Tools[0].Class, qt.Equals, Write)
	bad.Destructive = false
	p, _ = Policy{}.Inspect(e, []Definition{bad})
	removed, events := p.refresh(Entry{}, []Definition{bad}, catalogVersion+1)
	c.Assert(events, qt.DeepEquals, []Event{{bad.Name, "reclassified", Write, "catalog_removed"}})
	c.Assert(removed.Tools[0].Class, qt.Equals, Write)
}

func TestVettedSchemaRejectsUnlistedInputsAndEnumsBeforeDispatch(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	const shape = `{"type":"object","properties":{
 "list":{"type":"array","items":{"type":"object","properties":{"key":{"type":"string","enum":["a"]}}}},
 "item":{"oneOf":[{"type":"object","properties":{"nested":{"type":"number"}}},{"type":"boolean"}]}}}`
	vetted := Entry{Name: "check", Schema: shape}
	schema := vetted.offered()
	c.Assert(validate(schema, object{"list": []any{object{"key": "a"}}, "item": object{"nested": 1}}), qt.IsNil)
	for _, args := range []object{
		nil,
		{"more": true},
		{"list": []any{object{"key": "a", "new": false}}},
		{"list": []any{object{"key": "b"}}},
		{"item": object{"nested": 1, "new": 1}},
	} {
		c.Assert(validate(schema, args), qt.IsNotNil)
	}
	c.Assert(validate(object{"type": "object", "$ref": "https://example.invalid/ref"}, object{}), qt.IsNotNil)
	c.Assert(validate(object{"bad": func() {}}, object{}), qt.IsNotNil)
	c.Assert(validate(object{"type": 10}, object{}), qt.IsNotNil)
	c.Assert(Entry{Schema: `{"type":"object","properties":false}`}.offered(), qt.IsNil)
	e := Endpoint{URL: "https://api.githubcopilot.com/mcp/"}
	d := Definition{Name: "get_me", Schema: noArguments, Digest: "a"}
	p, _ := Policy{}.Inspect(e, []Definition{d})
	c.Assert(p.Tools[0].Offered(Endpoint{}, d), qt.IsNil)
	d.Schema = shape
	d.Schema = strings.Replace(d.Schema, `"type":"object"`, `"type":"object","required":["item"]`, 1)
	c.Assert(p.Tools[0].Offered(e, d), qt.IsNil)
}
