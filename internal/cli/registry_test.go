package cli_test

import (
	"context"
	"slices"
	"strings"
	"sync"

	qt "github.com/frankban/quicktest"
	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/privfile"
)

// registry is the fake core's register of MCP clients. It writes token
// files where the commands read them; dir is empty until a test sets it.
type registry struct {
	mu      sync.Mutex
	dir     string
	clients []registered
	// removeErr, when set, is the error of removing a revoked client's
	// token file; the revocation applies all the same.
	removeErr error
	// calls records the commands, without tokens.
	calls []string
}

type registered struct {
	client application.Client
	token  string
}

func (f *fakeCore) useTokenDir(dir string) {
	f.registry.mu.Lock()
	defer f.registry.mu.Unlock()
	f.registry.dir = dir
}

func (f *fakeCore) registryCalls() []string {
	f.registry.mu.Lock()
	defer f.registry.mu.Unlock()
	return slices.Clone(f.registry.calls)
}

// GetTaskDetail reads a task whose content its author typed, unless the
// test gave its content.
func (f *fakeCore) GetTaskDetail(_ context.Context, _ application.Actor, q application.GetTask) (application.TaskDetail, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gets = append(f.gets, q)
	i := slices.IndexFunc(f.tasks, func(t domain.Task) bool { return t.ID() == q.ID })
	if i < 0 {
		return application.TaskDetail{}, errx.ClassifyNew("the task "+q.ID.String()+" does not exist", application.ErrNotFound)
	}
	e := f.entity(f.tasks[i])
	content, ok := f.content[q.ID]
	if !ok {
		content = domain.TaskContent{Typed: true}
	}
	d := application.TaskDetail{Task: e, Origins: domain.TaskOrigins(e.Organization, content)}
	if f.relations != nil {
		d.Contacts, d.Links = f.relations.of(q.ID)
	}
	for j := range d.Links {
		r := d.Links[j].Record()
		if r.Kind != domain.LinkTaskReference {
			continue
		}
		k := slices.IndexFunc(f.tasks, func(t domain.Task) bool { return t.ID().String() == r.Target })
		if k < 0 || f.tasks[k].Deleted() {
			d.DeletedTargets = append(d.DeletedTargets, r.ID)
		}
	}
	return d, nil
}

func (f *fakeCore) AuthenticateClient(_ context.Context, name, token string) (application.Actor, application.Client, error) {
	r := &f.registry
	r.mu.Lock()
	defer r.mu.Unlock()
	i := slices.IndexFunc(r.clients, func(c registered) bool { return c.client.Name.String() == name && c.token == token })
	if i < 0 {
		return application.Actor{}, application.Client{}, errx.ClassifyNew(
			"the MCP client is not registered, or its token was rotated or revoked", application.ErrUnauthenticated)
	}
	c := r.clients[i].client
	return application.Actor{Principal: c.Principal, Client: c.ID}, c, nil
}

func (f *fakeCore) RegisterClient(
	_ context.Context, _ application.Actor, cmd application.RegisterClient,
) (application.IssuedClient, error) {
	n, err := domain.ParseClientName(cmd.Name)
	if err != nil {
		return application.IssuedClient{}, err
	}
	scopes := cmd.Scopes
	if scopes == 0 {
		scopes = domain.DefaultScopes
	}
	u, err := f.ids.NewUUID()
	f.c.Assert(err, qt.IsNil)
	id, err := domain.ClientIDFrom(u)
	f.c.Assert(err, qt.IsNil)
	r := &f.registry
	r.mu.Lock()
	defer r.mu.Unlock()
	call := "register " + n.String()
	if cmd.Scopes != 0 {
		call += " " + cmd.Scopes.String()
	}
	r.calls = append(r.calls, call)
	if slices.ContainsFunc(r.clients, func(c registered) bool { return c.client.Name == n }) {
		return application.IssuedClient{}, domain.Invalid("name", domain.ReasonDuplicate, "an MCP client with this name is already registered")
	}
	c := application.Client{
		ID: id, Principal: f.owner(), Name: n, Scopes: scopes, State: application.ClientActive, CreatedAt: epoch, TokenIssuedAt: epoch,
	}
	r.clients = append(r.clients, registered{client: c})
	return r.issue(f, len(r.clients)-1)
}

// issue gives client i a new token. The caller holds r.mu.
func (r *registry) issue(f *fakeCore, i int) (application.IssuedClient, error) {
	f.c.Helper()
	u, err := f.ids.NewUUID()
	f.c.Assert(err, qt.IsNil)
	tok := domain.ClientTokenPrefix + strings.ReplaceAll(u.String(), "-", "") + "0123456789A"
	_, err = domain.ParseClientToken(tok)
	f.c.Assert(err, qt.IsNil)
	r.clients[i].token = tok
	name := r.clients[i].client.Name.String()
	if r.dir != "" {
		s, err := privfile.Stage(r.dir, name+".token", []byte(tok+"\n"))
		f.c.Assert(err, qt.IsNil)
		f.c.Assert(s.Publish(), qt.IsNil)
	}
	return application.IssuedClient{Client: r.clients[i].client, TokenFile: r.dir + "/" + name + ".token"}, nil
}

func (r *registry) find(name string) (int, error) {
	i := slices.IndexFunc(r.clients, func(c registered) bool { return c.client.Name.String() == name })
	if i < 0 {
		return 0, errx.ClassifyNew("the MCP client "+name+" does not exist", application.ErrNotFound)
	}
	return i, nil
}

func (f *fakeCore) ListClients(context.Context, application.Actor) ([]application.Client, error) {
	r := &f.registry
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]application.Client, 0, len(r.clients))
	for i := range r.clients {
		out = append(out, r.clients[i].client)
	}
	slices.SortFunc(out, func(a, b application.Client) int { return strings.Compare(a.Name.String(), b.Name.String()) })
	return out, nil
}

func (f *fakeCore) SetClientScopes(_ context.Context, _ application.Actor, name string, s domain.Scopes) (application.Client, error) {
	r := &f.registry
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, "scopes "+name+" "+s.String())
	i, err := r.find(name)
	if err != nil {
		return application.Client{}, err
	}
	r.clients[i].client.Scopes = s
	return r.clients[i].client, nil
}

func (f *fakeCore) RotateClient(_ context.Context, _ application.Actor, name string) (application.IssuedClient, error) {
	r := &f.registry
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, "rotate "+name)
	i, err := r.find(name)
	if err != nil {
		return application.IssuedClient{}, err
	}
	return r.issue(f, i)
}

func (f *fakeCore) RevokeClient(_ context.Context, _ application.Actor, name string) (application.Client, error) {
	r := &f.registry
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, "revoke "+name)
	i, err := r.find(name)
	if err != nil {
		return application.Client{}, err
	}
	c := r.clients[i].client
	c.State, c.RevokedAt = application.ClientRevoked, epoch
	r.clients = slices.Delete(r.clients, i, i+1)
	if r.removeErr != nil {
		return c, errx.Wrap("MCP client "+name+" is revoked and its token no longer works, but its token file remains",
			r.removeErr, application.ErrTokenFile)
	}
	if r.dir != "" {
		if err := privfile.Remove(r.dir, name+".token"); err != nil {
			return c, err
		}
	}
	return c, nil
}
