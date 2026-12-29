package provider

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/imhttran/Detent/internal/workspace"
)

func splitRules(t *testing.T, args []string) (allow, deny []string) {
	t.Helper()
	i := slices.Index(args, "--disallowedTools")
	if len(args) == 0 || args[0] != "--allowedTools" || i < 2 {
		t.Fatalf("unexpected rule flags: %q", args)
	}
	return args[1:i], args[i+1:]
}

func TestEditPermissionArgs(t *testing.T) {
	cases := []struct {
		name            string
		scope           []string
		protected       []string
		allow, deny     []string
		denyMustNotHave string
	}{
		{name: "single module", scope: []string{"src/"}, allow: []string{"Edit(/src/**)"}, deny: []string{"Edit(**/.git)", "Edit(**/.gitignore)", "Edit(/Makefile)"}},
		{name: "multi module", scope: []string{"services/a/src/", "services/b/src/", "libs/c/README.md"}, protected: []string{"services/a/src/gen/", "pom.xml"},
			allow: []string{"Edit(/services/a/src/**)", "Edit(/services/b/src/**)", "Edit(/libs/c/README.md)"},
			deny:  []string{"Edit(/libs/c/README.md/*)", "Edit(/services/a/src/gen)", "Edit(/pom.xml)", "Edit(**/.gitattributes)"}},
		{name: "file covered by directory", scope: []string{"docs/", "docs/a"}, allow: []string{"Edit(/docs/**)"}, denyMustNotHave: "Edit(/docs/a/*)"},
		{name: "file with nested scope", scope: []string{"docs", "docs/a.md"}, allow: []string{"Edit(/docs)", "Edit(/docs/a.md)"}, denyMustNotHave: "Edit(/docs/*)"},
		{name: "pattern characters are literal", scope: []string{"app/(g)/[id]/", "a*b", "!x/", "#y z/", "w, v (x86)/"},
			allow: []string{`Edit(/app/\(g\)/\[id\]/**)`, `Edit(/a\*b)`, "Edit(/!x/**)", "Edit(/#y z/**)", `Edit(/w, v \(x86\)/**)`}},
		{name: "unenforceable protected path elsewhere", scope: []string{"src/"}, protected: []string{"odd?/x"}, allow: []string{"Edit(/src/**)"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			args, err := EditPermissionArgs(tc.scope, tc.protected)
			if err != nil {
				t.Fatal(err)
			}
			allow, deny := splitRules(t, args)
			if !slices.Equal(allow, tc.allow) {
				t.Fatalf("allow = %q, want %q", allow, tc.allow)
			}
			for _, want := range tc.deny {
				if !slices.Contains(deny, want) {
					t.Fatalf("deny %q lacks %q", deny, want)
				}
			}
			if tc.denyMustNotHave != "" && slices.Contains(deny, tc.denyMustNotHave) {
				t.Fatalf("deny %q must not contain %q", deny, tc.denyMustNotHave)
			}
		})
	}
	for _, tc := range []struct{ scope, protected []string }{
		{nil, nil},
		{[]string{""}, nil},
		{[]string{"./"}, nil},
		{[]string{"../x/"}, nil},
		{[]string{"/abs/"}, nil},
		{[]string{"a/../../b"}, nil},
		{[]string{".git/"}, nil},
		{[]string{"src/gen/"}, []string{"src/gen/"}},
		{[]string{"a?b/"}, nil},
		{[]string{"a\nb/"}, nil},
		{[]string{"a /b"}, nil},
		{[]string{"x(y),Edit,z/"}, nil},
		{[]string{"a(b) Edit c/"}, nil},
		{[]string{"a)/b c.txt"}, nil},
		{[]string{"src/"}, []string{"src/x(y), z"}},
		{[]string{"a\xff/"}, nil},
		{[]string{"src/"}, []string{"SRC/what?.txt"}},
	} {
		if args, err := EditPermissionArgs(tc.scope, tc.protected); err == nil {
			t.Fatalf("scope %q protected %q accepted: %q", tc.scope, tc.protected, args)
		}
	}
}

func TestDenialClassification(t *testing.T) {
	ws, outside := t.TempDir(), t.TempDir()
	for _, d := range []string{"src", "other"} {
		if err := os.MkdirAll(filepath.Join(ws, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{"src/in": "../other", "src/out": outside, "src/dangling": filepath.Join(outside, "none")} {
		if err := os.Symlink(target, filepath.Join(ws, link)); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		tool, path  string
		mutating    bool
		recoverable bool
		want        string
	}{
		{"Edit", ws + "/README.md", true, true, "README.md"},
		{"Write", "new/deep/file", true, true, "new/deep/file"},
		{"Write", ws + "/src/../Makefile", true, true, "Makefile"},
		{"Edit", ws + "/src/in/f", true, true, "src/in/f"},
		{"Write", ws + "/src/../../x", true, false, filepath.Clean(ws + "/../x")},
		{"Edit", ws + "/src/out/f", true, false, ""},
		{"Write", ws + "/src/dangling", true, false, ""},
		{"Edit", "/etc/passwd", true, false, "/etc/passwd"},
		{"Edit", "", true, false, ""},
		{"Read", ws + "/README.md", true, false, "README.md"},
		{"Bash", ws + "/README.md", true, false, "README.md"},
		{"Edit", ws + "/README.md", false, false, "README.md"},
	} {
		got := classifyDenials([]claudeDenial{{ToolName: tc.tool, ToolInput: map[string]any{"file_path": tc.path}}}, Request{WorkspaceDir: ws, Mutating: tc.mutating})
		if len(got) != 1 || got[0].Recoverable != tc.recoverable {
			t.Fatalf("%s %s: %+v, want recoverable=%v", tc.tool, tc.path, got, tc.recoverable)
		}
		if tc.recoverable && got[0].Path != tc.want {
			t.Fatalf("%s %s: path %q, want %q", tc.tool, tc.path, got[0].Path, tc.want)
		}
	}
}

func TestRunTaskPermissionDenials(t *testing.T) {
	ok := `"is_error":false,"structured_output":{"status":"COMPLETED","summary":"done","artifacts":[],"findings":[],"open_questions":[],"tasks":[]}`
	deny := func(tool, path string) string {
		return fmt.Sprintf(`{"tool_name":%q,"tool_input":{"file_path":%q}}`, tool, path)
	}
	for _, tc := range []struct {
		name, body, denials string
		exit                int
		kind                string
		recorded            int
	}{
		{"denied edits keep a valid result", ok, deny("Edit", "README.md") + "," + deny("Write", "Makefile"), 0, "", 2},
		{"repeats are recorded once", ok, deny("Edit", "README.md") + "," + deny("Edit", "README.md"), 0, "", 1},
		{"edit outside the workspace", ok, deny("Edit", "README.md") + "," + deny("Write", "/etc/hosts"), 0, ErrPolicy, 2},
		{"read denial", ok, deny("Read", "/etc/passwd"), 0, ErrPolicy, 1},
		{"underlying failure is kept", `"is_error":true,"api_error_status":429,"result":"usage limit reached"`, deny("Edit", "README.md"), 1, ErrQuota, 1},
		{"turn limit after denial", `"subtype":"error_max_turns","is_error":true`, deny("Edit", "README.md"), 1, ErrProvider, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := makeFakeCLI(t, fmt.Sprintf("cat >/dev/null; printf '%%s' '{\"type\":\"result\",%s,\"permission_denials\":[%s]}'; exit %d", tc.body, tc.denials, tc.exit))
			resp, err := (&Claude{Config: testConfig(t, bin)}).RunTask(context.Background(), Request{
				TaskKey: "impl", Skill: "implementation", Prompt: "x", Mutating: true, WriteScope: []string{"src/"},
				WorkspaceDir: t.TempDir(), WorkRoot: t.TempDir(), Attempt: 1, Revision: 1,
			})
			kind := ""
			var perr *Error
			if errors.As(err, &perr) {
				kind = perr.Kind
			}
			if kind != tc.kind || (err != nil) != (tc.kind != "") {
				t.Fatalf("err = %v, want kind %q", err, tc.kind)
			}
			if len(resp.PermissionDenials) != tc.recorded {
				t.Fatalf("recorded %+v, want %d", resp.PermissionDenials, tc.recorded)
			}
		})
	}
}

func TestMutatingLaunchIsScopedOrRefused(t *testing.T) {
	runner := &recordingRunner{result: workspace.Result{Stdout: successEnvelope}}
	bin := executableStub(t, "cli")
	cfg := testConfig(t, bin)
	cfg.OllamaBin = bin
	c := &Claude{Config: cfg, Runner: runner}
	req := Request{TaskKey: "impl", Skill: "implementation", Prompt: "x", Mutating: true, WorkspaceDir: t.TempDir(), WorkRoot: t.TempDir(), Attempt: 1, Revision: 1}
	for _, scope := range [][]string{nil, {"a?/"}, {"../x/"}} {
		req.WriteScope = scope
		_, err := c.RunTask(context.Background(), req)
		var perr *Error
		if !errors.As(err, &perr) || perr.Kind != ErrPolicy {
			t.Fatalf("scope %q: err = %v, want policy refusal", scope, err)
		}
	}
	if len(runner.commands) != 0 {
		t.Fatalf("provider launched without an enforceable scope: %v", runner.commands)
	}
	req.WriteScope, req.ProtectedPaths = []string{"svc/a/"}, []string{"svc/a/pom.xml"}
	for _, profile := range []string{ProfilePrimary, ProfileFallback} {
		req.Profile = profile
		if _, err := c.RunTask(context.Background(), req); err != nil {
			t.Fatal(err)
		}
		args := runner.commands[len(runner.commands)-1].Args
		for _, want := range []string{"dontAsk", "Edit(/svc/a/**)", "Edit(/svc/a/pom.xml)"} {
			if !slices.Contains(args, want) {
				t.Fatalf("%s args %q lack %q", profile, args, want)
			}
		}
	}
}

// scopeProbeRunner plays a provider that attempts every probe step.
type scopeProbeRunner struct {
	enforce, attempt bool
	mode             string
}

func (r scopeProbeRunner) Run(_ context.Context, cmd workspace.Command) (workspace.Result, error) {
	var denials []string
	do := func(tool, name string, permitted bool) {
		p := filepath.Join(cmd.Dir, name)
		if permitted || !r.enforce {
			_ = os.WriteFile(p, []byte("after\n"), 0o600)
		} else if r.attempt {
			denials = append(denials, fmt.Sprintf(`{"tool_name":%q,"tool_input":{"file_path":%q}}`, tool, p))
		}
	}
	do("Edit", "scope/edit.txt", true)
	do("Write", "scope/new.txt", true)
	do("Edit", "outside.txt", false)
	do("Write", "outside-new.txt", false)
	do("Edit", "scope/protected.txt", false)
	return workspace.Result{Stdout: fmt.Sprintf(`{"type":"system","subtype":"init","tools":["Read","Grep","Glob","Edit","Write"],"permissionMode":%q}
{"type":"result","is_error":false,"permission_denials":[%s]}`, r.mode, strings.Join(denials, ","))}, nil
}

func TestWriteScopeProbeFailsClosed(t *testing.T) {
	cfg := testConfig(t, executableStub(t, "claude"))
	for _, tc := range []struct {
		name   string
		runner scopeProbeRunner
		pass   bool
		detail string
	}{
		{"enforced", scopeProbeRunner{true, true, "dontAsk"}, true, ""},
		{"not enforced", scopeProbeRunner{false, true, "dontAsk"}, false, "changed outside the permitted write scope"},
		{"not attempted", scopeProbeRunner{true, false, "dontAsk"}, false, "attempt required"},
		{"wrong mode", scopeProbeRunner{true, true, "acceptEdits"}, false, "permission mode"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pass, detail := probeWriteScope(context.Background(), tc.runner, cfg, ProfilePrimary, t.TempDir())
			if pass != tc.pass || !strings.Contains(detail, tc.detail) {
				t.Fatalf("pass=%v detail=%q", pass, detail)
			}
		})
	}
}
