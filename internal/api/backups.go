package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/DragonSecurity/komposer/internal/backup"
)

// BackupSettings are the settings as the API shows them: without secrets.
type BackupSettings struct {
	Enabled     bool   `json:"enabled" doc:"Back up every night"`
	Time        string `json:"time" doc:"HH:MM, in the host's time zone"`
	Repository  string `json:"repository" maxLength:"500" doc:"s3:https://host/bucket/folder"`
	Region      string `json:"region" maxLength:"50"`
	AccessKeyID string `json:"accessKeyId" maxLength:"200"`
	KeepDaily   int    `json:"keepDaily" minimum:"1" maximum:"1000"`
	KeepWeekly  int    `json:"keepWeekly" minimum:"0" maximum:"1000"`
	KeepMonthly int    `json:"keepMonthly" minimum:"0" maximum:"1000"`
}

// BackupState is the settings and how backups are doing.
type BackupState struct {
	Settings     BackupSettings `json:"settings"`
	HasSecretKey bool           `json:"hasSecretKey"`
	HasPassword  bool           `json:"hasPassword"`
	Folder       string         `json:"folder" doc:"Where exports go on the host"`
	TimeZone     string         `json:"timeZone"`
	Running      bool           `json:"running"`
	LastSuccess  *time.Time     `json:"lastSuccess,omitempty" doc:"When a backup last fully worked"`
	LastUpload   *time.Time     `json:"lastUpload,omitempty"`
	Next         *time.Time     `json:"next,omitempty"`
	Overdue      bool           `json:"overdue" doc:"Nightly backups are on, but none has fully worked for over 26 hours"`
}

// BackupCoverage is what a backup takes from one stack.
type BackupCoverage struct {
	Stack     string            `json:"stack"`
	Exports   []BackupExport    `json:"exports"`
	Uncovered []BackupUncovered `json:"uncovered" doc:"Data in services that have no export"`
	Skipped   []string          `json:"skipped" doc:"Paths in the stack's folder that are not copied, because containers can write to them"`
	HostFiles []BackupHostFile  `json:"hostFiles" doc:"Files and folders mounted from outside the stack's folder, such as a key. They are not backed up"`
	Error     string            `json:"error,omitempty"`
}

type BackupHostFile struct {
	Service string `json:"service"`
	Source  string `json:"source" doc:"Path on the host"`
	Target  string `json:"target"`
}

type BackupExport struct {
	Name    string `json:"name"`
	Service string `json:"service"`
}

type BackupUncovered struct {
	Service string `json:"service"`
	Source  string `json:"source" doc:"Volume name or host path"`
	Target  string `json:"target"`
}

type backupStateOutput struct{ Body BackupState }

type backupSettingsInput struct {
	Body struct {
		BackupSettings
		SecretAccessKey string `json:"secretAccessKey,omitempty" maxLength:"500" doc:"Leave out to keep the saved one"`
		Password        string `json:"password,omitempty" maxLength:"500" doc:"Encrypts the backups. Leave out to keep the saved one"`
	}
}

type backupConnectInput struct {
	Body struct {
		Create bool `json:"create,omitempty" doc:"Create the repository if it is missing"`
	}
}

type backupConnectOutput struct{ Body backup.Connection }
type backupRunOutput struct{ Body backup.BackupRun }
type backupRunsOutput struct {
	Body struct {
		Runs []backup.BackupRun `json:"runs"`
	}
}
type backupCoverageOutput struct {
	Body struct {
		Stacks []BackupCoverage `json:"stacks"`
	}
}

// RegisterBackups adds the backup operations.
func RegisterBackups(api huma.API, bk *backup.Service) {
	tags := []string{"Backups"}

	state := func(ctx context.Context) (*backupStateOutput, error) {
		st, err := bk.Status(ctx)
		if err != nil {
			return nil, mapBackupErr(err)
		}
		c := st.Settings
		zone, _ := time.Now().Zone()
		return &backupStateOutput{Body: BackupState{
			Settings: BackupSettings{Enabled: c.Enabled, Time: c.Time, Repository: c.Repository, Region: c.Region, AccessKeyID: c.AccessKeyID,
				KeepDaily: c.KeepDaily, KeepWeekly: c.KeepWeekly, KeepMonthly: c.KeepMonthly},
			HasSecretKey: c.SecretAccessKey != "", HasPassword: c.Password != "",
			Folder: bk.Dir(), TimeZone: zone, Running: st.Running,
			LastSuccess: st.LastSuccess, LastUpload: st.LastUpload, Next: st.Next, Overdue: st.Overdue,
		}}, nil
	}

	huma.Register(api, huma.Operation{
		OperationID: "get-backups", Method: http.MethodGet, Path: "/api/backups",
		Summary: "Backup settings and status", Tags: tags,
	}, func(ctx context.Context, _ *struct{}) (*backupStateOutput, error) { return state(ctx) })

	huma.Register(api, huma.Operation{
		OperationID: "put-backup-settings", Method: http.MethodPut, Path: "/api/backups/settings",
		Summary: "Save backup settings", Tags: tags,
	}, func(ctx context.Context, in *backupSettingsInput) (*backupStateOutput, error) {
		b := in.Body
		if err := bk.SaveSettings(backup.Settings{
			Enabled: b.Enabled, Time: b.Time, Repository: b.Repository, Region: b.Region,
			AccessKeyID: b.AccessKeyID, SecretAccessKey: b.SecretAccessKey, Password: b.Password,
			KeepDaily: b.KeepDaily, KeepWeekly: b.KeepWeekly, KeepMonthly: b.KeepMonthly,
		}); err != nil {
			return nil, mapBackupErr(err)
		}
		return state(ctx)
	})

	huma.Register(api, huma.Operation{
		OperationID: "connect-backups", Method: http.MethodPost, Path: "/api/backups/connect",
		Summary: "Test the saved repository settings", Tags: tags,
	}, func(ctx context.Context, in *backupConnectInput) (*backupConnectOutput, error) {
		c, err := bk.Connect(ctx, in.Body.Create)
		if err != nil {
			return nil, mapBackupErr(err)
		}
		return &backupConnectOutput{Body: c}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "start-backup", Method: http.MethodPost, Path: "/api/backups/runs",
		Summary: "Back up now", Tags: tags, DefaultStatus: http.StatusAccepted,
	}, func(ctx context.Context, _ *struct{}) (*backupRunOutput, error) {
		r, err := bk.Start(ctx, "manual")
		if err != nil {
			return nil, mapBackupErr(err)
		}
		return &backupRunOutput{Body: r}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "list-backup-runs", Method: http.MethodGet, Path: "/api/backups/runs",
		Summary: "Recent backups", Tags: tags,
	}, func(ctx context.Context, _ *struct{}) (*backupRunsOutput, error) {
		runs, err := bk.Runs(ctx, 14)
		if err != nil {
			return nil, mapBackupErr(err)
		}
		out := &backupRunsOutput{}
		out.Body.Runs = runs
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "get-backup-coverage", Method: http.MethodGet, Path: "/api/backups/coverage",
		Summary: "What is backed up, and what is not", Tags: tags,
	}, func(ctx context.Context, _ *struct{}) (*backupCoverageOutput, error) {
		cs, err := bk.Coverage(ctx)
		if err != nil {
			return nil, mapBackupErr(err)
		}
		out := &backupCoverageOutput{}
		out.Body.Stacks = []BackupCoverage{}
		for _, c := range cs {
			v := BackupCoverage{Stack: c.Stack, Exports: []BackupExport{}, Uncovered: []BackupUncovered{}, Skipped: []string{}, HostFiles: []BackupHostFile{}}
			if c.Err != nil {
				v.Error = c.Err.Error()
			}
			for _, e := range c.Plan.Exports {
				v.Exports = append(v.Exports, BackupExport{Name: e.Name, Service: e.Service})
			}
			for _, m := range c.Plan.Uncovered {
				v.Uncovered = append(v.Uncovered, BackupUncovered{Service: m.Service, Source: m.Source, Target: m.Target})
			}
			v.Skipped = append(v.Skipped, c.Plan.Skipped...)
			for _, h := range c.Plan.HostPaths {
				v.HostFiles = append(v.HostFiles, BackupHostFile{Service: h.Service, Source: h.Source, Target: h.Target})
			}
			out.Body.Stacks = append(out.Body.Stacks, v)
		}
		return out, nil
	})
}

func mapBackupErr(err error) error {
	switch {
	case errors.Is(err, backup.ErrInvalid):
		return huma.Error422UnprocessableEntity(err.Error())
	case errors.Is(err, backup.ErrBusy):
		return huma.Error409Conflict(err.Error())
	}
	return mapErr(err)
}
