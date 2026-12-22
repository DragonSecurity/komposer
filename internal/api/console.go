package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/DragonSecurity/komposer/internal/console"
)

// ConsolePath is the console WebSocket. It is the one /api path RequireToken
// lets through without the bearer token, because browsers cannot set headers
// on a WebSocket; the handler requires a ticket from create-console instead.
const ConsolePath = "/api/console"

type consoleInput struct {
	StackPath
	Body struct {
		Container string `json:"container" pattern:"^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,254}$" doc:"Container name, as listed by list-stack-containers"`
		Command   string `json:"command,omitempty" maxLength:"4096" doc:"Runs in place of the shell, through the container's sh -c. Empty opens bash if the container has it, else sh."`
		Cols      int    `json:"cols" minimum:"1" maximum:"1000"`
		Rows      int    `json:"rows" minimum:"1" maximum:"500"`
	}
}

type consoleOutput struct {
	Body struct {
		Ticket    string    `json:"ticket" doc:"Offer it as the WebSocket subprotocol ticket.<ticket>, beside komposer-console, when connecting to /api/console. Good for one connection."`
		ExpiresAt time.Time `json:"expiresAt"`
		Shell     string    `json:"shell,omitempty" doc:"bash or sh; empty when the container has no shell"`
		Cleanup   bool      `json:"cleanup" doc:"False when the container has no sh, so komposer cannot stop the command when the console closes"`
	}
}

// RegisterConsole adds the console ticket operation.
func RegisterConsole(api huma.API, m *console.Manager) {
	huma.Register(api, huma.Operation{
		OperationID: "create-console", Method: http.MethodPost, Path: "/api/stacks/{name}/console",
		Summary: "Get a ticket to open a console in a container",
		Description: "Checks that the container belongs to the stack and is running, and returns a ticket for one WebSocket " +
			"connection to " + ConsolePath + " within 30 seconds. Closing the console ends every process started in it.",
		Tags: []string{"Runtime"},
	}, func(ctx context.Context, in *consoleInput) (*consoleOutput, error) {
		t, err := m.Mint(ctx, console.Request{
			Stack: in.Name, Container: in.Body.Container, Command: in.Body.Command,
			Cols: in.Body.Cols, Rows: in.Body.Rows, Client: clientAddr(ctx),
		})
		if err != nil {
			return nil, mapConsoleErr(err)
		}
		out := &consoleOutput{}
		out.Body.Ticket = t.Value
		out.Body.ExpiresAt = t.Expires
		out.Body.Shell = t.Shell
		out.Body.Cleanup = t.Cleanup
		return out, nil
	})
}

func mapConsoleErr(err error) error {
	switch {
	case errors.Is(err, console.ErrNotFound):
		return huma.Error404NotFound(err.Error())
	case errors.Is(err, console.ErrNotRunning):
		return huma.Error409Conflict(err.Error())
	case errors.Is(err, console.ErrBusy):
		return huma.Error429TooManyRequests(err.Error())
	case errors.Is(err, console.ErrNoShell), errors.Is(err, console.ErrInvalid):
		return huma.Error422UnprocessableEntity(err.Error())
	default:
		return mapErr(err)
	}
}

// ConsoleHandler serves the console WebSocket at ConsolePath.
func ConsoleHandler(m *console.Manager) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.ServeWS(w, r, clientAddr(r.Context()))
	})
}
