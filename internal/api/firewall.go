package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/DragonSecurity/komposer/internal/firewall"
)

type clientKey struct{}

// WithClientAddr records who made the request, for the firewall audit log.
//
// The TCP peer is the authoritative part. Behind the root proxy it is the
// proxy, so the address the proxy saw (the last X-Forwarded-For entry, which
// the nearest proxy appends) is recorded beside it. It is labelled as
// forwarded, never substituted: any client can send that header, so it is a
// claim, not an identity.
func WithClientAddr(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), clientKey{}, describeClient(r))))
	})
}

func describeClient(r *http.Request) string {
	xff := r.Header.Values("X-Forwarded-For")
	if len(xff) == 0 {
		return r.RemoteAddr
	}
	parts := strings.Split(xff[len(xff)-1], ",")
	last := strings.TrimSpace(parts[len(parts)-1])
	addr, err := netip.ParseAddr(last)
	if err != nil {
		return r.RemoteAddr // not an address: don't echo arbitrary header text into the log
	}
	return fmt.Sprintf("%s (forwarded for %s)", r.RemoteAddr, addr)
}

func clientAddr(ctx context.Context) string {
	s, _ := ctx.Value(clientKey{}).(string)
	return s
}

type firewallStateOutput struct {
	Body firewall.State
}

type firewallPolicyInput struct {
	Body firewall.Policy
}

type firewallPreviewOutput struct {
	Body firewall.Preview
}

type firewallApplyInput struct {
	Body struct {
		Force bool `json:"force,omitempty" doc:"Apply even though the lockout guard found a blocking problem"`
	}
}

type firewallApplyOutput struct {
	Body firewall.ApplyRecord
}

type firewallLiveOutput struct {
	Body struct {
		Ruleset string `json:"ruleset" doc:"komposer's table as loaded in the kernel; empty if absent"`
	}
}

type firewallHistoryOutput struct {
	Body struct {
		Applies []firewall.ApplyRecord `json:"applies"`
	}
}

// RegisterFirewall adds the firewall operations.
func RegisterFirewall(api huma.API, fw *firewall.Service) {
	tags := []string{"Firewall"}

	huma.Register(api, huma.Operation{
		OperationID: "get-firewall", Method: http.MethodGet, Path: "/api/firewall",
		Summary: "Firewall policy and status", Tags: tags,
	}, func(ctx context.Context, _ *struct{}) (*firewallStateOutput, error) {
		st, err := fw.State(ctx)
		if err != nil {
			return nil, mapFirewallErr(err)
		}
		return &firewallStateOutput{Body: st}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "put-firewall-policy", Method: http.MethodPut, Path: "/api/firewall/policy",
		Summary: "Save the draft policy", Description: "Nothing changes on the host until you apply.", Tags: tags,
	}, func(ctx context.Context, in *firewallPolicyInput) (*firewallStateOutput, error) {
		if _, err := fw.SavePolicy(ctx, in.Body); err != nil {
			return nil, mapFirewallErr(err)
		}
		st, err := fw.State(ctx)
		if err != nil {
			return nil, mapFirewallErr(err)
		}
		return &firewallStateOutput{Body: st}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "preview-firewall", Method: http.MethodPost, Path: "/api/firewall/preview",
		Summary: "Render and check the draft without applying it", Tags: tags,
	}, func(ctx context.Context, _ *struct{}) (*firewallPreviewOutput, error) {
		pv, err := fw.Preview(ctx)
		if err != nil {
			return nil, mapFirewallErr(err)
		}
		return &firewallPreviewOutput{Body: pv}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "apply-firewall", Method: http.MethodPost, Path: "/api/firewall/apply",
		Summary: "Apply the draft as a trial",
		Description: "The rules go live immediately and are rolled back automatically unless " +
			"confirmed within the policy's confirmSeconds.",
		Tags: tags, DefaultStatus: http.StatusAccepted,
	}, func(ctx context.Context, in *firewallApplyInput) (*firewallApplyOutput, error) {
		rec, err := fw.Apply(ctx, in.Body.Force, clientAddr(ctx))
		if err != nil {
			return nil, mapFirewallErr(err)
		}
		return &firewallApplyOutput{Body: rec}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "confirm-firewall", Method: http.MethodPost, Path: "/api/firewall/confirm",
		Summary: "Keep the rules from the pending apply", Tags: tags,
	}, func(ctx context.Context, _ *struct{}) (*firewallApplyOutput, error) {
		rec, err := fw.Confirm(ctx, clientAddr(ctx))
		if err != nil {
			return nil, mapFirewallErr(err)
		}
		return &firewallApplyOutput{Body: rec}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "rollback-firewall", Method: http.MethodPost, Path: "/api/firewall/rollback",
		Summary: "Undo the pending apply now", Tags: tags,
	}, func(ctx context.Context, _ *struct{}) (*firewallApplyOutput, error) {
		rec, err := fw.Rollback(ctx, clientAddr(ctx))
		if err != nil {
			return nil, mapFirewallErr(err)
		}
		return &firewallApplyOutput{Body: rec}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "get-firewall-live", Method: http.MethodGet, Path: "/api/firewall/live",
		Summary: "komposer's table as loaded in the kernel", Tags: tags,
	}, func(ctx context.Context, _ *struct{}) (*firewallLiveOutput, error) {
		live, err := fw.Live(ctx)
		if err != nil {
			return nil, mapFirewallErr(err)
		}
		out := &firewallLiveOutput{}
		out.Body.Ruleset = live
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "get-firewall-history", Method: http.MethodGet, Path: "/api/firewall/history",
		Summary: "Recent applies, confirmations and rollbacks", Tags: tags,
	}, func(ctx context.Context, _ *struct{}) (*firewallHistoryOutput, error) {
		recs, err := fw.History(ctx, 30)
		if err != nil {
			return nil, mapFirewallErr(err)
		}
		out := &firewallHistoryOutput{}
		out.Body.Applies = recs
		if out.Body.Applies == nil {
			out.Body.Applies = []firewall.ApplyRecord{}
		}
		return out, nil
	})
}

func mapFirewallErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, firewall.ErrInvalid), errors.Is(err, firewall.ErrLockout):
		return huma.Error422UnprocessableEntity(err.Error())
	case errors.Is(err, firewall.ErrBusy), errors.Is(err, firewall.ErrNoPending):
		return huma.Error409Conflict(err.Error())
	case errors.Is(err, firewall.ErrUnavailable):
		return huma.Error503ServiceUnavailable(err.Error())
	default:
		return huma.Error500InternalServerError(err.Error())
	}
}
