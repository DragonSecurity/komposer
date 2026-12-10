// Package api exposes komposer over HTTP with huma.
package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/DragonSecurity/komposer/internal/compose"
	"github.com/DragonSecurity/komposer/internal/stacks"
	"github.com/DragonSecurity/komposer/internal/store"
)

// Version is reported by /api/system and in the OpenAPI document. Release
// builds stamp it with -ldflags "-X .../internal/api.Version=vX.Y.Z".
var Version = "0.1.0-dev"

func init() {
	// Every list this API returns is non-nil; saying so keeps `| null` out of
	// the generated TypeScript types.
	huma.DefaultArrayNullable = false
}

// Config returns the huma configuration komposer serves with.
func Config() huma.Config {
	cfg := huma.DefaultConfig("Komposer API", Version)
	cfg.Info.Description = "Manage a root docker compose stack and the independent stacks that join it."
	cfg.OpenAPIPath = "/api/openapi"
	cfg.DocsPath = "/api/docs"
	cfg.SchemasPath = "/api/schemas"
	// Drop the `$schema` link transformer: it only adds noise to the
	// generated TypeScript client.
	cfg.CreateHooks = nil
	cfg.Components.SecuritySchemes = map[string]*huma.SecurityScheme{
		"bearer": {Type: "http", Scheme: "bearer"},
	}
	cfg.Security = []map[string][]string{{"bearer": {}}}
	return cfg
}

// --- DTOs ---------------------------------------------------------------

// Stack is a stack's metadata.
type Stack struct {
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Root        bool      `json:"root" doc:"Whether this is the root stack, which owns the shared network"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// StackSummary is a stack in a listing.
type StackSummary struct {
	Stack
	Status string `json:"status" doc:"docker compose status, e.g. running(2); empty when the stack has no containers"`
}

// StackDetail is a stack with its files.
type StackDetail struct {
	Stack
	Project string `json:"project" doc:"The docker compose project name"`
	Compose string `json:"compose" doc:"Contents of compose.yaml"`
	Env     string `json:"env" doc:"Contents of .env"`
}

// Operation is a compose action run on a stack.
type Operation struct {
	ID         uint       `json:"id"`
	Stack      string     `json:"stack"`
	Action     string     `json:"action" enum:"up,down,pull,restart"`
	Status     string     `json:"status" enum:"running,succeeded,failed"`
	Output     string     `json:"output,omitempty"`
	Error      string     `json:"error,omitempty"`
	StartedAt  time.Time  `json:"startedAt"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
}

func toStack(s store.Stack) Stack {
	return Stack{Name: s.Name, Description: s.Description, Root: s.Root, CreatedAt: s.CreatedAt, UpdatedAt: s.UpdatedAt}
}

func toDetail(s stacks.Stack) StackDetail {
	return StackDetail{Stack: toStack(s.Stack), Project: stacks.ProjectName(s.Name), Compose: s.Compose, Env: s.Env}
}

func toOperation(o store.Operation) Operation {
	return Operation{
		ID: o.ID, Stack: o.StackName, Action: o.Action, Status: o.Status,
		Output: o.Output, Error: o.Error, StartedAt: o.StartedAt, FinishedAt: o.FinishedAt,
	}
}

// --- inputs/outputs -------------------------------------------------------

type StackPath struct {
	Name string `path:"name" pattern:"^[a-z0-9][a-z0-9-]{0,62}$" doc:"Stack name"`
}

type listStacksOutput struct {
	Body struct {
		Stacks      []StackSummary `json:"stacks"`
		DockerError string         `json:"dockerError,omitempty" doc:"Set when live status could not be read from docker"`
	}
}

type stackOutput struct {
	Body StackDetail
}

type createStackInput struct {
	Body struct {
		Name        string `json:"name" pattern:"^[a-z0-9][a-z0-9-]{0,62}$" doc:"Lowercase letters, digits and dashes"`
		Description string `json:"description,omitempty" maxLength:"500"`
		Compose     string `json:"compose" maxLength:"1048576" doc:"Contents of compose.yaml"`
		Env         string `json:"env,omitempty" maxLength:"1048576" doc:"Contents of .env"`
	}
}

type updateStackInput struct {
	StackPath
	Body struct {
		Description *string `json:"description,omitempty" maxLength:"500"`
		Compose     *string `json:"compose,omitempty" maxLength:"1048576"`
		Env         *string `json:"env,omitempty" maxLength:"1048576"`
	}
}

type validateOutput struct {
	Body struct {
		Valid    bool     `json:"valid"`
		Error    string   `json:"error,omitempty"`
		Warnings []string `json:"warnings" doc:"Problems that do not stop a deploy, such as unset variables"`
	}
}

type runActionInput struct {
	StackPath
	Action string `path:"action" enum:"up,down,pull,restart"`
}

type operationOutput struct {
	Body Operation
}

type listOperationsInput struct {
	StackPath
	Limit int `query:"limit" minimum:"1" maximum:"200" default:"20"`
}

type listOperationsOutput struct {
	Body struct {
		Operations []Operation `json:"operations"`
	}
}

type getOperationInput struct {
	ID uint `path:"id"`
}

type containersOutput struct {
	Body struct {
		Containers []compose.Container `json:"containers"`
	}
}

type logsInput struct {
	StackPath
	Tail    int    `query:"tail" minimum:"1" maximum:"5000" default:"200"`
	Service string `query:"service" pattern:"^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$" doc:"Only this service's logs"`
}

type logsOutput struct {
	Body struct {
		Logs string `json:"logs"`
	}
}

type systemOutput struct {
	Body struct {
		Version        string `json:"version"`
		Network        string `json:"network" doc:"The shared network exposed services join"`
		DataDir        string `json:"dataDir"`
		ComposeVersion string `json:"composeVersion,omitempty"`
		DockerError    string `json:"dockerError,omitempty"`
	}
}

// --- registration ---------------------------------------------------------

// maxBody fits a full-size compose file and .env plus JSON escaping.
const maxBody = 5 << 20

// Register adds komposer's operations to api.
func Register(api huma.API, svc *stacks.Service, runner *compose.Runner) {
	huma.Register(api, huma.Operation{
		OperationID: "get-system", Method: http.MethodGet, Path: "/api/system",
		Summary: "Komposer and docker status", Tags: []string{"System"},
	}, func(ctx context.Context, _ *struct{}) (*systemOutput, error) {
		out := &systemOutput{}
		out.Body.Version = Version
		out.Body.Network = svc.Network()
		out.Body.DataDir = svc.DataDir()
		v, err := runner.Version(ctx)
		if err != nil {
			out.Body.DockerError = err.Error()
		}
		out.Body.ComposeVersion = v
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "list-stacks", Method: http.MethodGet, Path: "/api/stacks",
		Summary: "List stacks", Tags: []string{"Stacks"},
	}, func(ctx context.Context, _ *struct{}) (*listStacksOutput, error) {
		list, dockerErr, err := svc.List(ctx)
		if err != nil {
			return nil, mapErr(err)
		}
		out := &listStacksOutput{}
		out.Body.Stacks = make([]StackSummary, len(list))
		for i, s := range list {
			out.Body.Stacks[i] = StackSummary{Stack: toStack(s.Stack), Status: s.Status}
		}
		if dockerErr != nil {
			out.Body.DockerError = dockerErr.Error()
		}
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "create-stack", Method: http.MethodPost, Path: "/api/stacks",
		Summary: "Create a stack", Tags: []string{"Stacks"}, DefaultStatus: http.StatusCreated,
		MaxBodyBytes: maxBody,
	}, func(ctx context.Context, in *createStackInput) (*stackOutput, error) {
		s, err := svc.Create(ctx, stacks.CreateInput{
			Name: in.Body.Name, Description: in.Body.Description, Compose: in.Body.Compose, Env: in.Body.Env,
		})
		if err != nil {
			return nil, mapErr(err)
		}
		return &stackOutput{Body: toDetail(s)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "get-stack", Method: http.MethodGet, Path: "/api/stacks/{name}",
		Summary: "Get a stack and its files", Tags: []string{"Stacks"},
	}, func(ctx context.Context, in *StackPath) (*stackOutput, error) {
		s, err := svc.Get(ctx, in.Name)
		if err != nil {
			return nil, mapErr(err)
		}
		return &stackOutput{Body: toDetail(s)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "update-stack", Method: http.MethodPut, Path: "/api/stacks/{name}",
		Summary: "Update a stack", Description: "Changes take effect on the next `up`.", Tags: []string{"Stacks"},
		MaxBodyBytes: maxBody,
	}, func(ctx context.Context, in *updateStackInput) (*stackOutput, error) {
		s, err := svc.Update(ctx, in.Name, stacks.UpdateInput{
			Description: in.Body.Description, Compose: in.Body.Compose, Env: in.Body.Env,
		})
		if err != nil {
			return nil, mapErr(err)
		}
		return &stackOutput{Body: toDetail(s)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "delete-stack", Method: http.MethodDelete, Path: "/api/stacks/{name}",
		Summary: "Delete a stack", Description: "Refused while the stack has containers; run `down` first.",
		Tags: []string{"Stacks"}, DefaultStatus: http.StatusNoContent,
	}, func(ctx context.Context, in *StackPath) (*struct{}, error) {
		return nil, mapErr(svc.Delete(ctx, in.Name))
	})

	huma.Register(api, huma.Operation{
		OperationID: "validate-stack", Method: http.MethodPost, Path: "/api/stacks/{name}/validate",
		Summary: "Validate a stack's compose file with docker compose", Tags: []string{"Stacks"},
	}, func(ctx context.Context, in *StackPath) (*validateOutput, error) {
		out := &validateOutput{}
		warnings, err := svc.Validate(ctx, in.Name)
		out.Body.Warnings = warnings
		if out.Body.Warnings == nil {
			out.Body.Warnings = []string{}
		}
		switch {
		case err == nil:
			out.Body.Valid = true
		case errors.Is(err, stacks.ErrInvalid):
			out.Body.Error = err.Error()
		default:
			return nil, mapErr(err)
		}
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "run-stack-action", Method: http.MethodPost, Path: "/api/stacks/{name}/actions/{action}",
		Summary: "Run up, down, pull or restart", Description: "Runs in the background; poll the returned operation.",
		Tags: []string{"Operations"}, DefaultStatus: http.StatusAccepted,
	}, func(ctx context.Context, in *runActionInput) (*operationOutput, error) {
		op, err := svc.Run(ctx, in.Name, in.Action)
		if err != nil {
			return nil, mapErr(err)
		}
		return &operationOutput{Body: toOperation(op)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "list-stack-operations", Method: http.MethodGet, Path: "/api/stacks/{name}/operations",
		Summary: "Recent operations on a stack", Tags: []string{"Operations"},
	}, func(ctx context.Context, in *listOperationsInput) (*listOperationsOutput, error) {
		ops, err := svc.Operations(ctx, in.Name, in.Limit)
		if err != nil {
			return nil, mapErr(err)
		}
		out := &listOperationsOutput{}
		out.Body.Operations = make([]Operation, len(ops))
		for i, o := range ops {
			out.Body.Operations[i] = toOperation(o)
		}
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "get-operation", Method: http.MethodGet, Path: "/api/operations/{id}",
		Summary: "Get an operation and its output", Tags: []string{"Operations"},
	}, func(ctx context.Context, in *getOperationInput) (*operationOutput, error) {
		op, err := svc.Operation(ctx, in.ID)
		if err != nil {
			return nil, mapErr(err)
		}
		return &operationOutput{Body: toOperation(op)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "list-stack-containers", Method: http.MethodGet, Path: "/api/stacks/{name}/containers",
		Summary: "A stack's containers", Tags: []string{"Runtime"},
	}, func(ctx context.Context, in *StackPath) (*containersOutput, error) {
		cs, err := svc.Containers(ctx, in.Name)
		if err != nil {
			return nil, mapErr(err)
		}
		out := &containersOutput{}
		out.Body.Containers = cs
		if out.Body.Containers == nil {
			out.Body.Containers = []compose.Container{}
		}
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "get-stack-logs", Method: http.MethodGet, Path: "/api/stacks/{name}/logs",
		Summary: "Recent logs for a stack", Tags: []string{"Runtime"},
	}, func(ctx context.Context, in *logsInput) (*logsOutput, error) {
		logs, err := svc.Logs(ctx, in.Name, in.Tail, in.Service)
		if err != nil {
			return nil, mapErr(err)
		}
		out := &logsOutput{}
		out.Body.Logs = logs
		return out, nil
	})
}

func mapErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, stacks.ErrNotFound):
		return huma.Error404NotFound(err.Error())
	case errors.Is(err, stacks.ErrExists):
		return huma.Error409Conflict(err.Error())
	case errors.Is(err, stacks.ErrBusy):
		return huma.Error409Conflict(err.Error())
	case errors.Is(err, stacks.ErrInvalid):
		return huma.Error422UnprocessableEntity(err.Error())
	default:
		if _, ok := errors.AsType[*compose.CommandError](err); ok {
			return huma.Error502BadGateway("docker: " + err.Error())
		}
		return huma.Error500InternalServerError(err.Error())
	}
}
