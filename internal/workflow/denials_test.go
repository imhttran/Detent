package workflow

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/imhttran/Detent/internal/provider"
	"github.com/imhttran/Detent/internal/state"
	"github.com/imhttran/Detent/internal/workspace"
)

// Denied edits that changed nothing do not decide the task (D32): its result,
// the policy gates, and the retry budget do.
func TestDeniedEdits(t *testing.T) {
	t.Parallel()
	std := standardHandler(standardPlan(2, 2))
	denied := []provider.PermissionDenial{{Tool: "Edit", Path: "docs/other.md", Recoverable: true}}
	write := func(req provider.Request, name string) {
		_ = os.WriteFile(filepath.Join(req.WorkspaceDir, name), []byte("changed\n"), 0o644)
	}
	run := func(t *testing.T, impl func(provider.Request) (provider.Response, error)) (*state.State, []state.Event, *scriptedProvider, error) {
		t.Helper()
		varRoot := t.TempDir()
		prov := &scriptedProvider{fn: func(ctx context.Context, req provider.Request) (provider.Response, error) {
			if req.TaskKey == "impl" {
				return impl(req)
			}
			return std(ctx, req)
		}}
		eng := newTestEngine(t, setupRepo(t), varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, false)
		st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
		return st, readEvents(t, varRoot, st.ID), prov, err
	}
	withDenials := func(req provider.Request, status string) provider.Response {
		res := okResult("done")
		res.Status = status
		resp := respWith(res, req.Profile)
		resp.PermissionDenials = denied
		return resp
	}

	t.Run("compliant result completes and is recorded", func(t *testing.T) {
		t.Parallel()
		st, evs, prov, err := run(t, func(req provider.Request) (provider.Response, error) {
			write(req, "README.md")
			return withDenials(req, "COMPLETED"), nil
		})
		if err != nil || st.Status != state.StatusCompleted || st.Task("impl").Attempts != 1 {
			t.Fatalf("status=%s attempts=%d err=%v", st.Status, st.Task("impl").Attempts, err)
		}
		if !hasEvent(evs, state.EventPolicy, "permission_denied") || hasEvent(evs, state.EventPolicy, "violation") {
			t.Fatal("denial must be recorded, and not as a violation")
		}
		req := prov.CallsFor("impl")[0]
		if !slices.Equal(req.WriteScope, st.Task("impl").Spec.WriteScope) || !slices.Contains(req.ProtectedPaths, "Makefile") {
			t.Fatalf("provider request not scoped: %q %q", req.WriteScope, req.ProtectedPaths)
		}
	})

	t.Run("failed result retries with the denied path", func(t *testing.T) {
		t.Parallel()
		st, evs, prov, err := run(t, func(req provider.Request) (provider.Response, error) {
			if req.Attempt == 1 {
				return withDenials(req, "FAILED"), nil
			}
			write(req, "README.md")
			return respWith(okResult("done"), req.Profile), nil
		})
		if err != nil || st.Status != state.StatusCompleted || st.Task("impl").Attempts != 2 {
			t.Fatalf("status=%s attempts=%d err=%v", st.Status, st.Task("impl").Attempts, err)
		}
		if !hasEvent(evs, state.EventRetry, "scheduled") || !strings.Contains(prov.CallsFor("impl")[1].Prompt, "Edit docs/other.md") {
			t.Fatal("retry did not name the denied edit")
		}
	})

	t.Run("denials do not extend the retry budget", func(t *testing.T) {
		t.Parallel()
		st, _, prov, err := run(t, func(req provider.Request) (provider.Response, error) {
			return withDenials(req, "FAILED"), nil
		})
		if err == nil || st.Status != state.StatusFailed || len(prov.CallsFor("impl")) != 2 {
			t.Fatalf("status=%s calls=%d err=%v", st.Status, len(prov.CallsFor("impl")), err)
		}
	})

	t.Run("actual out-of-scope change stays unrecoverable", func(t *testing.T) {
		t.Parallel()
		st, evs, prov, err := run(t, func(req provider.Request) (provider.Response, error) {
			write(req, "outside.txt")
			return withDenials(req, "COMPLETED"), nil
		})
		if err == nil || !st.Task("impl").Unrecoverable || len(prov.CallsFor("impl")) != 1 {
			t.Fatalf("unrecoverable=%v calls=%d err=%v", st.Task("impl").Unrecoverable, len(prov.CallsFor("impl")), err)
		}
		if !hasEvent(evs, state.EventPolicy, "violation") || !hasEvent(evs, state.EventRollback, "rolled_back") {
			t.Fatal("missing violation or rollback event")
		}
	})
}

func TestNarrowedAuthorizationStopsDispatch(t *testing.T) {
	t.Parallel()
	varRoot := t.TempDir()
	std := standardHandler(standardPlan(2, 2))
	var eng *Engine
	prov := &scriptedProvider{fn: func(ctx context.Context, req provider.Request) (provider.Response, error) {
		if req.TaskKey == "planning" {
			// Takes effect after plan validation, as a resume with an edited configuration does.
			defer func() { eng.Target.AuthorizedWriteScopes = []string{"elsewhere/"} }()
		}
		return std(ctx, req)
	}}
	eng = newTestEngine(t, setupRepo(t), varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, false)
	st, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err == nil || st.Status != state.StatusFailed || len(prov.CallsFor("impl")) != 0 {
		t.Fatalf("status=%s impl calls=%d err=%v", st.Status, len(prov.CallsFor("impl")), err)
	}
}

func TestValidatePlanRejectsUnenforceableScope(t *testing.T) {
	t.Parallel()
	plan := standardPlan(2, 2)
	plan[0].WriteScope = []string{"what?/"}
	if err := ValidatePlan(plan, workspace.DefaultPolicy(), nil); err == nil || !strings.Contains(err.Error(), "cannot be enforced") {
		t.Fatalf("err = %v", err)
	}
}
