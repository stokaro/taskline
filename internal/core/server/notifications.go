package server

import (
	"context"
	"errors"

	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/webpush"
)

func (cfg Config) notifications() *webpush.Service {
	return &webpush.Service{Directory: string(cfg.Directory), Origin: cfg.Origin, Clock: clock.Real{}, Access: cfg.access, Alerts: cfg.due}
}

// The authority owns recurrence, snooze, quiet hours and cancellation.
// Read the same unanswered occurrences that the other clients can see.
func (cfg Config) due(ctx context.Context) (alerts []ipc.Alert, err error) {
	client, err := cfg.Dial(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, client.Close()) }()
	ws := client.Hello().Workspaces
	if len(ws) != 1 {
		return nil, errors.New("push requires a single active workspace")
	}
	var page ipc.ListAlertsResult
	err = client.Call(ctx, ipc.MethodAlertsList, ipc.ListAlertsParams{WorkspaceID: ws[0].ID, Limit: 200}, &page)
	return page.Due, err
}
