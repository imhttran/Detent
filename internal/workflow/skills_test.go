package workflow

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/imhttran/Detent/internal/provider"
)

func TestRunRejectsIncompatibleSkillsBeforeProviderDispatch(t *testing.T) {
	t.Parallel()
	repo := setupRepo(t)
	if err := os.Remove(filepath.Join(repo, ".claude", "skills", "release")); err != nil {
		t.Fatal(err)
	}
	calls := 0
	prov := &scriptedProvider{fn: func(ctx context.Context, req provider.Request) (provider.Response, error) {
		calls++
		return provider.Response{}, &provider.Error{Kind: provider.ErrProvider, Message: "provider must not be dispatched"}
	}}
	varRoot := t.TempDir()
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: true}, false)
	_, err := eng.Run(context.Background(), mockRunOptions(varRoot))
	if err == nil {
		t.Fatal("expected incompatible skill tree rejection")
	}
	for _, want := range []string{"incompatible skill tree", "missing Claude skill symlink .claude/skills/release", "remediation", "make install-skills"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error = %q, want substring %q", err, want)
		}
	}
	if calls != 0 {
		t.Fatalf("provider dispatched %d times before skill validation", calls)
	}
	if entries, rerr := os.ReadDir(filepath.Join(varRoot, "workflows")); rerr == nil && len(entries) != 0 {
		t.Fatalf("workflow state was created before skill validation: %v", entries)
	} else if rerr != nil && !os.IsNotExist(rerr) {
		t.Fatal(rerr)
	}
}
