package workflow

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestProgressLinesAreGenericAndOrdered(t *testing.T) {
	repo := setupRepo(t)
	varRoot := t.TempDir()
	prov := &scriptedProvider{fn: standardHandler(standardPlan(2, 2))}
	var out bytes.Buffer
	eng := newTestEngine(t, repo, varRoot, prov, &fakeVerifier{}, &fakePrompter{interactive: false}, false)
	eng.Progress = &out
	_, _ = eng.Run(context.Background(), mockRunOptions(varRoot))
	got := out.String()
	start := strings.Index(got, "progress: task_started task=requirements attempt=1")
	done := strings.Index(got, "progress: task_completed task=requirements")
	if start < 0 || done < start {
		t.Fatalf("missing or misordered requirements progress: %q", got)
	}
}
