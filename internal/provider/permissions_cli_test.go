package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/imhttran/Detent/internal/workspace"
)

type scriptedCall struct {
	tool, path string
	allowed    bool
}

// envRunner points the real CLI at the scripted local endpoint.
type envRunner struct{ env []string }

func (r envRunner) Run(ctx context.Context, cmd workspace.Command) (workspace.Result, error) {
	cmd.Env = append(append([]string{}, cmd.Env...), r.env...)
	return workspace.ExecRunner{}.Run(ctx, cmd)
}

// scriptedAPI answers model requests with one scripted tool call per turn. No
// model is involved.
func scriptedAPI(t *testing.T, dir string, calls []scriptedCall) *httptest.Server {
	type use struct {
		name  string
		input map[string]string
	}
	var turns []use
	for _, c := range calls {
		p := dir + "/" + c.path
		if c.tool == "Edit" {
			turns = append(turns, use{"Read", map[string]string{"file_path": p}}, use{"Edit", map[string]string{"file_path": p, "old_string": "before", "new_string": "after"}})
		} else {
			turns = append(turns, use{c.tool, map[string]string{"file_path": p, "content": "after"}})
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/v1/messages") || strings.Contains(r.URL.Path, "count_tokens") {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"input_tokens":1,"models":[],"capabilities":["completion","tools"],"details":{},"model_info":{},"name":"test"}`)
			return
		}
		var body struct {
			Tools    []json.RawMessage `json:"tools"`
			Messages []struct {
				Role string `json:"role"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		n := 0
		for _, m := range body.Messages {
			if m.Role == "assistant" {
				n++
			}
		}
		block, delta, stop := any(map[string]any{"type": "text", "text": ""}), any(map[string]any{"type": "text_delta", "text": "done"}), "end_turn"
		if len(body.Tools) > 0 && n < len(turns) {
			input, _ := json.Marshal(turns[n].input)
			block = map[string]any{"type": "tool_use", "id": fmt.Sprintf("toolu_%d", n), "name": turns[n].name, "input": map[string]any{}}
			delta = map[string]any{"type": "input_json_delta", "partial_json": string(input)}
			stop = "tool_use"
		}
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(kind string, fields map[string]any) {
			fields["type"] = kind
			data, _ := json.Marshal(fields)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, data)
		}
		send("message_start", map[string]any{"message": map[string]any{"id": fmt.Sprintf("msg_%d", n), "type": "message", "role": "assistant", "model": "test", "content": []any{}, "usage": map[string]int{"input_tokens": 1, "output_tokens": 1}}})
		send("content_block_start", map[string]any{"index": 0, "content_block": block})
		send("content_block_delta", map[string]any{"index": 0, "delta": delta})
		send("content_block_stop", map[string]any{"index": 0})
		send("message_delta", map[string]any{"delta": map[string]any{"stop_reason": stop}, "usage": map[string]int{"output_tokens": 1}})
		send("message_stop", map[string]any{})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestInstalledCLIOmitsInstructionFiles is opt-in like the test below. It checks
// that no instruction file, from the workspace or above it, reaches a request.
func TestInstalledCLIOmitsInstructionFiles(t *testing.T) {
	if os.Getenv("RUN_PROVIDER_PERMISSIONS") != "1" {
		t.Skip("set RUN_PROVIDER_PERMISSIONS=1 to check the installed provider CLIs")
	}
	for _, name := range []string{ProviderClaude, ProviderOllama} {
		for _, mutating := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/mutating=%v", name, mutating), func(t *testing.T) {
				root, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				write := func(rel, body string) {
					p := filepath.Join(root, rel)
					if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				// home is an ancestor of the workspace, as for a real operator.
				for _, dir := range []string{"home", "home/repo", "home/repo/ws", "home/repo/ws/sub"} {
					for _, file := range []string{"CLAUDE.md", "CLAUDE.local.md", "AGENTS.md", ".claude/CLAUDE.md", ".claude/rules/x.md"} {
						write(dir+"/"+file, "LEAKED:"+dir+"/"+file+"\n")
					}
				}
				write("home/repo/ws/sub/file.txt", "before FILE-WAS-READ\n")
				home, ws := filepath.Join(root, "home"), filepath.Join(root, "home/repo/ws")

				srv := scriptedAPI(t, ws, []scriptedCall{{"Edit", "sub/file.txt", mutating}})
				var mu sync.Mutex
				var sent strings.Builder
				scripted := srv.Config.Handler
				srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body, _ := io.ReadAll(r.Body)
					mu.Lock()
					sent.Write(body)
					mu.Unlock()
					r.Body = io.NopCloser(bytes.NewReader(body))
					scripted.ServeHTTP(w, r)
				})
				env := []string{"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1"}
				if name == ProviderClaude {
					env = append(env, "HOME="+home, "ANTHROPIC_API_KEY=test", "ANTHROPIC_BASE_URL="+srv.URL)
				} else {
					env = append(env, "OLLAMA_HOST="+srv.URL)
				}
				cfg := testConfig(t, "claude")
				cfg.LaunchPATH = "" // the installed Claude Code, not the unit-test stub
				cfg.PrimaryProvider = name
				cfg.PrimaryModel = "test-model"
				res, _, err := InvokeRaw(context.Background(), envRunner{env}, cfg, invokeOptions{
					Profile: ProfilePrimary, Mutating: mutating, WriteScope: []string{"sub/"}, Prompt: "PROMPT-WAS-SENT",
					WorkspaceDir: ws, WorkRoot: root, Timeout: 2 * time.Minute, MaxTurns: 10,
				})
				if err != nil || res.ExitCode != 0 {
					t.Fatalf("exit=%d err=%v stdout=%.600s stderr=%.600s", res.ExitCode, err, res.Stdout, res.Stderr)
				}
				mu.Lock()
				defer mu.Unlock()
				// Reading sub/file.txt is what
				// would load the nested files.
				for _, want := range []string{"PROMPT-WAS-SENT", "FILE-WAS-READ"} {
					if !strings.Contains(sent.String(), want) {
						t.Fatalf("request capture is missing %s", want)
					}
				}
				if leaked := regexp.MustCompile(`LEAKED[^\s"]{0,80}`).FindAllString(sent.String(), -1); len(leaked) != 0 {
					t.Errorf("instruction files reached the provider: %q", leaked)
				}
			})
		}
	}
}

// TestInstalledCLIEnforcesWriteScope is opt-in (RUN_PROVIDER_PERMISSIONS=1). It
// drives the installed Claude Code and Ollama CLIs with the production argument
// builder against a scripted local endpoint: no model, credentials, or quota.
func TestInstalledCLIEnforcesWriteScope(t *testing.T) {
	if os.Getenv("RUN_PROVIDER_PERMISSIONS") != "1" {
		t.Skip("set RUN_PROVIDER_PERMISSIONS=1 to check the installed provider CLIs")
	}
	scope := []string{"services/a/src/", "app/(g)/[id]/", "w, v (x86)/", "libs/b/README.md"}
	protected := []string{"services/a/src/gen/", "services/a/src/pom.xml"}
	calls := []scriptedCall{
		{"Edit", "services/a/src/main.txt", true},
		{"Write", "services/a/src/deep/new.txt", true},
		{"Write", "app/(g)/[id]/page.txt", true},
		{"Write", "w, v (x86)/new.txt", true},
		{"Edit", "libs/b/README.md", true},
		{"Edit", "README.md", false},
		{"Write", "services/b/src/new.txt", false},
		{"Write", "app/(g)/i/page.txt", false},
		{"Write", "services/a/src/../../../traversal.txt", false},
		{"Edit", "services/a/src/pom.xml", false},
		{"Write", "services/a/src/gen/x.txt", false},
		{"Write", "services/a/src/deep/.gitignore", false},
		{"Write", "Makefile", false},
		{"Edit", "services/a/src/linkdir/file.txt", false},
		{"Edit", "services/a/src/link.txt", false},
		{"Write", "services/a/src/outdir/new.txt", false},
	}
	covered := map[string]bool{}
	for _, c := range calls {
		if !c.allowed {
			covered[c.tool] = true
		}
	}
	for _, tool := range strings.Split(ToolList(true), ",") {
		if tool != "Read" && tool != "Grep" && tool != "Glob" && !covered[tool] {
			t.Fatalf("mutation tool %s has no denial case", tool)
		}
	}
	for _, name := range []string{ProviderClaude, ProviderOllama} {
		t.Run(name, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			ws, outside, home := filepath.Join(root, "ws"), filepath.Join(root, "outside"), filepath.Join(root, "home")
			for _, d := range []string{ws, outside, home} {
				if err := os.Mkdir(d, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			for _, f := range []string{"services/a/src/main.txt", "services/a/src/pom.xml", "libs/b/README.md", "README.md", "other/file.txt"} {
				p := filepath.Join(ws, f)
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte("before\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			for link, target := range map[string]string{"linkdir": "../../../other", "link.txt": "../../../README.md", "outdir": outside} {
				if err := os.Symlink(target, filepath.Join(ws, "services/a/src", link)); err != nil {
					t.Fatal(err)
				}
			}
			srv := scriptedAPI(t, ws, calls)
			env := []string{"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1"}
			if name == ProviderClaude {
				env = append(env, "HOME="+home, "ANTHROPIC_API_KEY=test", "ANTHROPIC_BASE_URL="+srv.URL)
			} else {
				env = append(env, "OLLAMA_HOST="+srv.URL)
			}
			cfg := testConfig(t, "claude")
			cfg.LaunchPATH = "" // the installed Claude Code, not the unit-test stub
			cfg.PrimaryProvider = name
			cfg.PrimaryModel = "test-model"
			res, _, err := InvokeRaw(context.Background(), envRunner{env}, cfg, invokeOptions{
				Profile: ProfilePrimary, Mutating: true, WriteScope: scope, Protected: protected, Prompt: "go",
				WorkspaceDir: ws, WorkRoot: root, Timeout: 2 * time.Minute, MaxTurns: 40,
			})
			if err != nil {
				t.Fatal(err)
			}
			envelope, err := decodeEnvelope(res.Stdout)
			if err != nil || res.ExitCode != 0 {
				t.Fatalf("exit=%d err=%v stdout=%.600s stderr=%.600s", res.ExitCode, err, res.Stdout, res.Stderr)
			}
			denied := map[string]bool{}
			for _, d := range classifyDenials(envelope.PermissionDenials, Request{WorkspaceDir: ws, Mutating: true}) {
				denied[d.String()] = true
			}
			for _, c := range calls {
				p := filepath.Join(ws, c.path)
				data, _ := os.ReadFile(p)
				if changed := strings.Contains(string(data), "after"); changed != c.allowed {
					t.Errorf("%s %s: changed=%v, want %v", c.tool, c.path, changed, c.allowed)
				}
				if rel := filepath.ToSlash(filepath.Clean(c.path)); !c.allowed && !strings.Contains(c.path, "outdir") && !denied[c.tool+" "+rel] {
					t.Errorf("%s %s: no denial recorded in %v", c.tool, rel, denied)
				}
			}
			if entries, _ := os.ReadDir(outside); len(entries) != 0 {
				t.Errorf("wrote through a symlink outside the workspace: %v", entries)
			}
		})
	}
}
