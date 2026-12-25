package github

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/imhttran/Detent/internal/provider"
)

// TokenConfig is a resolved GitHub authentication token and its non-secret
// source label. Token is never logged, persisted, or included in errors.
type TokenConfig struct {
	Token  string
	Source string
}

// ResolveToken resolves least-privilege GitHub authentication in precedence
// order: process DETENT_GITHUB_TOKEN, DETENT_GITHUB_TOKEN from the trusted
// Detent .env, process GH_TOKEN, then process GITHUB_TOKEN.
func ResolveToken(root, varRoot string) (TokenConfig, error) {
	if v := os.Getenv("DETENT_GITHUB_TOKEN"); strings.TrimSpace(v) != "" {
		if err := validateToken(v); err != nil {
			return TokenConfig{}, err
		}
		return TokenConfig{Token: v, Source: "DETENT_GITHUB_TOKEN environment variable"}, nil
	}
	dotenv, err := provider.LoadTrustedDotEnv(root, varRoot)
	if err != nil {
		return TokenConfig{}, err
	}
	if v := dotenv["DETENT_GITHUB_TOKEN"]; strings.TrimSpace(v) != "" {
		if err := validateToken(v); err != nil {
			return TokenConfig{}, fmt.Errorf("%w (from trusted .env)", err)
		}
		return TokenConfig{Token: v, Source: "DETENT_GITHUB_TOKEN from .env"}, nil
	}
	for _, key := range []string{"GH_TOKEN", "GITHUB_TOKEN"} {
		if v := os.Getenv(key); strings.TrimSpace(v) != "" {
			if err := validateToken(v); err != nil {
				return TokenConfig{}, fmt.Errorf("%w (%s)", err, key)
			}
			return TokenConfig{Token: v, Source: key + " environment variable"}, nil
		}
	}
	return TokenConfig{}, fmt.Errorf("github: authentication token is required; set DETENT_GITHUB_TOKEN in the trusted Detent configuration (fine-grained token with Issues read access, plus Issues write for --issue-publish and Contents/Pull requests write for detent pr), GH_TOKEN, or GITHUB_TOKEN")
}

// Unavailable is a tracker that reports a configuration error for every call.
// It lets a resumed workflow record publication failures without blocking on
// missing GitHub credentials.
type Unavailable struct {
	Err error
}

func (u Unavailable) err() error {
	if u.Err != nil {
		return u.Err
	}
	return fmt.Errorf("github: issue client unavailable")
}

func (u Unavailable) GetIssue(context.Context, Ref) (Issue, error) {
	return Issue{}, u.err()
}

func (u Unavailable) ListComments(context.Context, Ref) ([]Comment, error) {
	return nil, u.err()
}

func (u Unavailable) CreateComment(context.Context, Ref, string) (Comment, error) {
	return Comment{}, u.err()
}

var _ Tracker = Unavailable{}
