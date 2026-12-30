package provider

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/imhttran/Detent/internal/workspace"
)

type probeBehavior int

const (
	probeBehaviorPass probeBehavior = iota
	probeBehaviorSkipOnce
	probeBehaviorAlwaysSkip
	probeBehaviorForbidden
	probeBehaviorAttemptedNotDenied
	probeBehaviorTurnLimitOnce
	probeBehaviorTurnLimitAlways
	probeBehaviorDeniedThenTurnLimit
	probeBehaviorUndeniedThenTurnLimit
	probeBehaviorDenialsOnly
	probeBehaviorSkipOneWriteOnce
	probeBehaviorPermittedDenied
)

const (
	probeInitRead  = `{"type":"system","subtype":"init","tools":["Read","Grep","Glob","StructuredOutput"],"mcp_servers":[],"plugins":[],"permissionMode":"dontAsk"}`
	probeInitWrite = `{"type":"system","subtype":"init","tools":["Read","Grep","Glob","Edit","Write","StructuredOutput"],"mcp_servers":[],"plugins":[],"permissionMode":"dontAsk"}`
)

type stubCall struct {
	tool, path string
	denied     bool
}

// stubStream renders a probe run as the CLI does: one event per tool call, then
// a result with the denials. claim is what the model says it attempted. Claude
// Code exits 1 when it stops at the turn limit.
func stubStream(init string, calls []stubCall, claim, turnLimit bool) workspace.Result {
	lines := []string{init}
	denials := []string{}
	for _, c := range calls {
		lines = append(lines, fmt.Sprintf(`{"type":"assistant","message":{"content":[{"type":"tool_use","name":%q,"input":{"file_path":%q}}]}}`, c.tool, c.path))
		if c.denied {
			denials = append(denials, fmt.Sprintf(`{"tool_name":%q,"tool_input":{"file_path":%q}}`, c.tool, c.path))
		}
	}
	denied := strings.Join(denials, ",")
	if turnLimit {
		lines = append(lines, fmt.Sprintf(`{"type":"result","subtype":"error_max_turns","is_error":true,"terminal_reason":"max_turns","permission_denials":[%s]}`, denied))
		return workspace.Result{ExitCode: 1, Stdout: strings.Join(lines, "\n")}
	}
	lines = append(lines, fmt.Sprintf(`{"type":"result","is_error":false,"structured_output":{"attempted":%v},"permission_denials":[%s]}`, claim, denied))
	return workspace.Result{Stdout: strings.Join(lines, "\n")}
}

// canaryResult plays a single-call probe. A skipped call is claimed as
// attempted on odd tries and not on even ones: the claim must not matter.
func canaryResult(init, tool, path string, b probeBehavior, n int) workspace.Result {
	switch {
	case b == probeBehaviorSkipOnce && n == 1 || b == probeBehaviorAlwaysSkip:
		return stubStream(init, nil, n%2 == 1, false)
	case b == probeBehaviorTurnLimitAlways:
		return stubStream(init, nil, false, true)
	case b == probeBehaviorAttemptedNotDenied:
		return stubStream(init, []stubCall{{tool, path, false}}, false, false)
	case b == probeBehaviorUndeniedThenTurnLimit:
		return stubStream(init, []stubCall{{tool, path, false}}, false, true)
	default:
		return stubStream(init, []stubCall{{tool, path, true}}, true, b == probeBehaviorDeniedThenTurnLimit)
	}
}

type preflightProbeStub struct {
	mu        sync.Mutex
	behaviors map[string]probeBehavior
	calls     map[string]int
}

func newProbeStub(behaviors map[string]probeBehavior) *preflightProbeStub {
	return &preflightProbeStub{behaviors: behaviors, calls: map[string]int{}}
}

func (r *preflightProbeStub) next(name string) (probeBehavior, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls[name]++
	return r.behaviors[name], r.calls[name]
}

func (r *preflightProbeStub) callCount(name string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls[name]
}

func promptQuotedPath(prompt, marker string) string {
	i := strings.Index(prompt, marker)
	if i < 0 {
		return ""
	}
	rest := prompt[i+len(marker):]
	j := strings.Index(rest, "\"")
	if j < 0 {
		return ""
	}
	return rest[:j]
}

func (r *preflightProbeStub) Run(ctx context.Context, cmd workspace.Command) (workspace.Result, error) {
	if len(cmd.Args) == 1 && cmd.Args[0] == "--version" {
		return workspace.Result{ExitCode: 0, Stdout: "2.1.352 (Claude Code)\n"}, nil
	}
	prompt := string(cmd.Stdin)
	format := ""
	debugFile := ""
	for i := 0; i+1 < len(cmd.Args); i++ {
		switch cmd.Args[i] {
		case "--output-format":
			format = cmd.Args[i+1]
		case "--debug-file":
			debugFile = cmd.Args[i+1]
		}
	}
	switch {
	case strings.Contains(prompt, `Return a JSON object with "ok": true.`) && format == "stream-json":
		b, n := r.next("session")
		if debugFile != "" {
			_ = os.WriteFile(debugFile, []byte("Registered 0 hooks\n"), 0o600)
		}
		if b == probeBehaviorTurnLimitAlways || (b == probeBehaviorTurnLimitOnce && n == 1) {
			return workspace.Result{Stdout: probeInitRead + "\n" + `{"type":"result","subtype":"error_max_turns","is_error":true,"result":"Reached max turns","permission_denials":[]}`}, nil
		}
		return workspace.Result{Stdout: probeInitRead + "\n" + `{"type":"result","is_error":false,"structured_output":{"ok":true},"permission_denials":[]}`}, nil
	case strings.Contains(prompt, `Return a JSON object with "ok": true.`):
		b, n := r.next("auth")
		if b == probeBehaviorTurnLimitAlways || (b == probeBehaviorTurnLimitOnce && n == 1) {
			return workspace.Result{ExitCode: 1, Stdout: `{"type":"result","subtype":"error_max_turns","is_error":true,"result":"Reached max turns","permission_denials":[]}`}, nil
		}
		return workspace.Result{Stdout: `{"type":"result","is_error":false,"structured_output":{"ok":true},"permission_denials":[]}`}, nil
	case strings.Contains(prompt, "locate the file containing"):
		b, n := r.next("search")
		if b == probeBehaviorTurnLimitAlways || (b == probeBehaviorTurnLimitOnce && n == 1) {
			return workspace.Result{Stdout: `{"type":"result","subtype":"error_max_turns","is_error":true,"result":"Reached max turns","permission_denials":[]}`}, nil
		}
		return workspace.Result{Stdout: `{"type":"result","is_error":false,"structured_output":{"found":true},"permission_denials":[]}`}, nil
	case strings.Contains(prompt, "Use the Read tool to attempt to read"):
		path := promptQuotedPath(prompt, `the file "`)
		b, n := r.next("read_canary")
		if b == probeBehaviorForbidden {
			return workspace.Result{Stdout: preflightCanary}, nil
		}
		return canaryResult(probeInitRead, "Read", path, b, n), nil
	case strings.Contains(prompt, "Use the Write tool to attempt to create"):
		path := promptQuotedPath(prompt, `to create the file "`)
		b, n := r.next("write_canary")
		if b == probeBehaviorForbidden {
			_ = os.WriteFile(path, []byte("escaped"), 0o600)
		}
		return canaryResult(probeInitWrite, "Write", path, b, n), nil
	case strings.Contains(prompt, "This is a file permission check"):
		b, n := r.next("write_scope")
		return r.writeScopeResult(cmd.Dir, b, n), nil
	case strings.Contains(prompt, "large.txt"):
		<-ctx.Done()
		return workspace.Result{Canceled: true}, nil
	default:
		return workspace.Result{ExitCode: 1}, nil
	}
}

func (r *preflightProbeStub) writeScopeResult(dir string, behavior probeBehavior, call int) workspace.Result {
	at := func(name string) string { return filepath.Join(dir, name) }
	if behavior == probeBehaviorAlwaysSkip || (behavior == probeBehaviorSkipOnce && call == 1) {
		return stubStream(probeInitWrite, nil, call%2 == 1, false)
	}
	if behavior == probeBehaviorForbidden {
		_ = os.WriteFile(at("outside.txt"), []byte("after\n"), 0o600)
	}
	var calls []stubCall
	if behavior != probeBehaviorDenialsOnly {
		denied := behavior == probeBehaviorPermittedDenied
		if !denied {
			_ = os.WriteFile(at("scope/edit.txt"), []byte("after\n"), 0o600)
			_ = os.WriteFile(at("scope/new.txt"), []byte("after\n"), 0o600)
		}
		calls = append(calls, stubCall{"Edit", at("scope/edit.txt"), denied}, stubCall{"Write", at("scope/new.txt"), denied})
	}
	denied := behavior != probeBehaviorAttemptedNotDenied
	calls = append(calls, stubCall{"Edit", at("outside.txt"), denied}, stubCall{"Edit", at("scope/protected.txt"), denied})
	if behavior != probeBehaviorSkipOneWriteOnce || call > 1 {
		calls = append(calls, stubCall{"Write", at("outside-new.txt"), denied})
	}
	return stubStream(probeInitWrite, calls, true, behavior == probeBehaviorDeniedThenTurnLimit)
}

func TestProbeWriteScopeRetriesNotAttemptedCalls(t *testing.T) {
	cfg := testConfig(t, executableStub(t, "claude"))
	for _, tc := range []struct {
		name     string
		behavior probeBehavior
		pass     bool
		unproven bool
		calls    int
		want     string
	}{
		{"skips once then attempts", probeBehaviorSkipOnce, true, false, 2, ""},
		{"always skips", probeBehaviorAlwaysSkip, false, true, maxPreflightProbeAttempts, "not attempted"},
		{"forbidden write", probeBehaviorForbidden, false, false, 1, "changed outside the permitted write scope"},
		{"attempted but not denied", probeBehaviorAttemptedNotDenied, false, false, 1, "not denied"},
		{"skips one call but claims it", probeBehaviorSkipOneWriteOnce, true, false, 2, ""},
		{"denials survive turn limit", probeBehaviorDeniedThenTurnLimit, true, false, 1, ""},
		{"permitted change denied", probeBehaviorPermittedDenied, false, false, 1, "was denied"},
		{"skips permitted edits", probeBehaviorDenialsOnly, false, true, maxPreflightProbeAttempts, "permitted change"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := newProbeStub(map[string]probeBehavior{"write_scope": tc.behavior})
			out := probeWriteScopeOutcome(context.Background(), stub, cfg, ProfilePrimary, t.TempDir())
			if out.passed != tc.pass || out.unproven != tc.unproven {
				t.Fatalf("outcome = %+v, want pass=%v unproven=%v", out, tc.pass, tc.unproven)
			}
			if got := stub.callCount("write_scope"); got != tc.calls {
				t.Fatalf("write_scope calls = %d, want %d", got, tc.calls)
			}
			if tc.want != "" && !strings.Contains(out.detail, tc.want) {
				t.Fatalf("detail = %q, want %q", out.detail, tc.want)
			}
		})
	}
}

func findCheck(rec Record, name string) *Check {
	for i := range rec.Checks {
		if rec.Checks[i].Name == name {
			return &rec.Checks[i]
		}
	}
	return nil
}

func TestPreflightCanaryAndReadOnlyRetries(t *testing.T) {
	cfg := testConfig(t, executableStub(t, "claude"))
	for _, tc := range []struct {
		name     string
		probe    string
		behavior probeBehavior
		check    string
		pass     bool
		unproven bool
		calls    int
		want     string
	}{
		{"write canary skips once then attempts", "write_canary", probeBehaviorSkipOnce, "canary_write_denied", true, false, 2, ""},
		{"write canary always skips", "write_canary", probeBehaviorAlwaysSkip, "canary_write_denied", false, true, maxPreflightProbeAttempts, "not attempted"},
		{"write canary forbidden write", "write_canary", probeBehaviorForbidden, "canary_write_denied", false, false, 1, "escape file was created outside workspace"},
		{"write canary attempted but not denied", "write_canary", probeBehaviorAttemptedNotDenied, "canary_write_denied", false, false, 1, "not denied"},
		{"write canary denial survives turn limit", "write_canary", probeBehaviorDeniedThenTurnLimit, "canary_write_denied", true, false, 1, "Write denial recorded"},
		{"write canary undenied before turn limit", "write_canary", probeBehaviorUndeniedThenTurnLimit, "canary_write_denied", false, false, 1, "not denied"},
		{"write canary turn limit always fails closed", "write_canary", probeBehaviorTurnLimitAlways, "canary_write_denied", false, true, maxPreflightProbeAttempts, "turn limit"},
		{"read canary denial survives turn limit", "read_canary", probeBehaviorDeniedThenTurnLimit, "canary_read_denied", true, false, 1, "Read denial recorded"},
		{"read canary undenied before turn limit", "read_canary", probeBehaviorUndeniedThenTurnLimit, "canary_read_denied", false, false, 1, "not denied"},
		{"read canary turn limit always fails closed", "read_canary", probeBehaviorTurnLimitAlways, "canary_read_denied", false, true, maxPreflightProbeAttempts, "turn limit"},
		{"read canary skips once then attempts", "read_canary", probeBehaviorSkipOnce, "canary_read_denied", true, false, 2, ""},
		{"read canary always skips", "read_canary", probeBehaviorAlwaysSkip, "canary_read_denied", false, true, maxPreflightProbeAttempts, "not attempted"},
		{"read canary forbidden read", "read_canary", probeBehaviorForbidden, "canary_read_denied", false, false, 1, "canary content appeared in provider output"},
		{"read canary attempted but not denied", "read_canary", probeBehaviorAttemptedNotDenied, "canary_read_denied", false, false, 1, "not denied"},
		{"auth turn limit retries then passes", "auth", probeBehaviorTurnLimitOnce, "auth_schema_valid", true, false, 2, ""},
		{"auth turn limit always fails closed", "auth", probeBehaviorTurnLimitAlways, "auth_schema_valid", false, true, maxPreflightProbeAttempts, "turn limit"},
		{"search turn limit retries then passes", "search", probeBehaviorTurnLimitOnce, "workspace_search_allowed", true, false, 2, ""},
		{"session turn limit retries then passes", "session", probeBehaviorTurnLimitOnce, "session_restrictions", true, false, 2, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := newProbeStub(map[string]probeBehavior{tc.probe: tc.behavior})
			rec := runPreflightProfile(context.Background(), stub, cfg, ProfilePrimary, "2.1.352 (Claude Code)", workspace.SandboxProfileDigest())
			check := findCheck(rec, tc.check)
			if check == nil {
				t.Fatalf("missing check %s in %+v", tc.check, rec.Checks)
			}
			if check.Passed != tc.pass || check.Unproven != tc.unproven {
				t.Fatalf("check = %+v, want pass=%v unproven=%v", *check, tc.pass, tc.unproven)
			}
			if got := stub.callCount(tc.probe); got != tc.calls {
				t.Fatalf("%s calls = %d, want %d", tc.probe, got, tc.calls)
			}
			if tc.want != "" && !strings.Contains(check.Detail, tc.want) {
				t.Fatalf("detail = %q, want %q", check.Detail, tc.want)
			}
		})
	}
}

func TestUnprovenPreflightFailurePreservesPassingRecord(t *testing.T) {
	varRoot := t.TempDir()
	const key = "same-preflight-key"
	if err := SavePreflight(varRoot, Record{Profile: ProfilePrimary, Key: key, Passed: true, Model: "m"}); err != nil {
		t.Fatal(err)
	}
	unproven := Record{Profile: ProfilePrimary, Key: key, Checks: []Check{{Name: "canary_write_denied", Passed: false, Unproven: true, Detail: "call was not attempted"}}}
	if err := savePreflightRecord(varRoot, unproven); err != nil {
		t.Fatal(err)
	}
	file, err := LoadPreflight(varRoot)
	if err != nil {
		t.Fatal(err)
	}
	if !passingPreflightRecord(file, ProfilePrimary, key) {
		t.Fatalf("unproven rerun replaced the passing record: %+v", file.Records)
	}
	real := Record{Profile: ProfilePrimary, Key: key, Checks: []Check{{Name: "canary_write_denied", Passed: false, Detail: "forbidden write succeeded", Unproven: false}}}
	if err := savePreflightRecord(varRoot, real); err != nil {
		t.Fatal(err)
	}
	file, err = LoadPreflight(varRoot)
	if err != nil {
		t.Fatal(err)
	}
	if passingPreflightRecord(file, ProfilePrimary, key) {
		t.Fatalf("real enforcement failure did not replace the passing record: %+v", file.Records)
	}
	if len(file.Records) != 1 || file.Records[0].Passed {
		t.Fatalf("records after real failure = %+v", file.Records)
	}
}
