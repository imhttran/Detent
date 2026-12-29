package provider

import (
	"context"

	"github.com/imhttran/Detent/internal/skill"
)

type Request struct {
	TaskKey      string
	Skill        string
	Prompt       string
	WorkspaceDir string
	WorkRoot     string
	OutputDir    string
	Attempt      int
	Revision     int
	Mutating     bool
	Profile      string
	// ModelOverride selects a model for this attempt instead of the profile
	// default; used for ordered reviewer model cycling.
	ModelOverride string
	// WriteScope and ProtectedPaths bound the file changes of a mutating task.
	WriteScope     []string
	ProtectedPaths []string
}

type Response struct {
	Result     skill.Result
	Provider   string
	Profile    string
	Model      string
	Duration   int64 // milliseconds
	RawStdout  string
	RawStderr  string
	StdoutPath string
	StderrPath string
	// Usage is what the provider reported, if anything; nil means unavailable.
	Usage *Usage
	// PermissionDenials lists refused tool calls, also when the task succeeds.
	PermissionDenials []PermissionDenial
}

type TaskProvider interface {
	RunTask(ctx context.Context, req Request) (Response, error)
}

// Provider identity constants. Claude Code and Ollama-hosted Claude can each be
// bound to either the primary or fallback execution role.
const (
	ProviderClaude = "claude"
	ProviderOllama = "ollama"
	ProviderMock   = "mock"
)
