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
}

type TaskProvider interface {
	RunTask(ctx context.Context, req Request) (Response, error)
}

const ProviderClaude = "claude"
const ProviderMock = "mock"
