package api

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/DragonSecurity/komposer/internal/stackfs"
	"github.com/DragonSecurity/komposer/internal/stacks"
)

// FileEntry is a file or folder in a stack's folder.
type FileEntry struct {
	Path     string    `json:"path" doc:"Relative to the stack's folder"`
	Kind     string    `json:"kind" enum:"file,folder,link,other"`
	Size     int64     `json:"size"`
	Mode     string    `json:"mode" doc:"Octal permissions"`
	Owner    string    `json:"owner" doc:"uid:gid"`
	Modified time.Time `json:"modified"`
}

func toEntry(e stackfs.Entry) FileEntry { return FileEntry(e) }

type filePathInput struct {
	StackPath
	Path string `query:"path" required:"true" maxLength:"512" doc:"Relative to the stack's folder"`
}

type listFilesOutput struct {
	Body struct {
		Files     []FileEntry `json:"files"`
		Truncated bool        `json:"truncated" doc:"There are more files than listed"`
	}
}

type fileOutput struct {
	Body struct {
		File    FileEntry `json:"file"`
		Content string    `json:"content"`
	}
}

type writeFileInput struct {
	StackPath
	Body struct {
		Path    string `json:"path" maxLength:"512"`
		Content string `json:"content" maxLength:"1048576"`
		Mode    string `json:"mode,omitempty" enum:"0644,0600,0755" doc:"Defaults to 0644, or what the file already has"`
		Owner   string `json:"owner,omitempty" pattern:"^[0-9]{1,10}:[0-9]{1,10}$" doc:"uid:gid; needs root"`
		Create  bool   `json:"create,omitempty" doc:"Refuse if the file exists"`
	}
}

type createFolderInput struct {
	StackPath
	Body struct {
		Path  string `json:"path" maxLength:"512"`
		Owner string `json:"owner,omitempty" pattern:"^[0-9]{1,10}:[0-9]{1,10}$" doc:"uid:gid; needs root"`
	}
}

// RegisterFiles adds the stack file operations to api.
func RegisterFiles(api huma.API, svc *stacks.Service) {
	tags := []string{"Files"}

	huma.Register(api, huma.Operation{
		OperationID: "list-stack-files", Method: http.MethodGet, Path: "/api/stacks/{name}/files",
		Summary: "List a stack's files and folders", Tags: tags,
	}, func(ctx context.Context, in *StackPath) (*listFilesOutput, error) {
		es, truncated, err := svc.Files(ctx, in.Name)
		if err != nil {
			return nil, mapErr(err)
		}
		out := &listFilesOutput{}
		out.Body.Truncated = truncated
		out.Body.Files = make([]FileEntry, len(es))
		for i, e := range es {
			out.Body.Files[i] = toEntry(e)
		}
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "read-stack-file", Method: http.MethodGet, Path: "/api/stacks/{name}/files/content",
		Summary: "Read a text file", Tags: tags,
	}, func(ctx context.Context, in *filePathInput) (*fileOutput, error) {
		c, e, err := svc.ReadFile(ctx, in.Name, in.Path)
		if err != nil {
			return nil, mapErr(err)
		}
		out := &fileOutput{}
		out.Body.File, out.Body.Content = toEntry(e), c
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "write-stack-file", Method: http.MethodPut, Path: "/api/stacks/{name}/files/content",
		Summary: "Create or replace a text file", Description: "Creates missing parent folders.",
		Tags: tags, DefaultStatus: http.StatusNoContent, MaxBodyBytes: maxBody,
	}, func(ctx context.Context, in *writeFileInput) (*struct{}, error) {
		b := in.Body
		return nil, mapErr(svc.WriteFile(ctx, in.Name, b.Path, b.Content,
			stackfs.Options{Mode: b.Mode, Owner: b.Owner, Create: b.Create}))
	})

	huma.Register(api, huma.Operation{
		OperationID: "create-stack-folder", Method: http.MethodPost, Path: "/api/stacks/{name}/files/folders",
		Summary: "Create a folder", Tags: tags, DefaultStatus: http.StatusNoContent,
	}, func(ctx context.Context, in *createFolderInput) (*struct{}, error) {
		return nil, mapErr(svc.CreateFolder(ctx, in.Name, in.Body.Path, stackfs.Options{Owner: in.Body.Owner, Create: true}))
	})

	huma.Register(api, huma.Operation{
		OperationID: "delete-stack-file", Method: http.MethodDelete, Path: "/api/stacks/{name}/files",
		Summary: "Delete a file or an empty folder", Tags: tags, DefaultStatus: http.StatusNoContent,
	}, func(ctx context.Context, in *filePathInput) (*struct{}, error) {
		return nil, mapErr(svc.DeleteFile(ctx, in.Name, in.Path))
	})
}
