// Package github provides a minimal, least-privilege GitHub Issues and pull
// request API client for resolving explicit references, publishing authorized
// workflow updates, and delivering explicitly approved workflow pull requests.
package github

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var (
	ownerPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,37}[A-Za-z0-9])?$`)
	repoPattern  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
)

// Ref is an explicit GitHub repository and issue identifier.
type Ref struct {
	Owner  string
	Repo   string
	Number int
}

// ParseRef parses an explicit issue reference in the form
// <owner>/<repo>#<number> or https://github.com/<owner>/<repo>/issues/<number>.
func ParseRef(raw string) (Ref, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return Ref{}, fmt.Errorf("github: issue reference is required (want <owner>/<repo>#<number> or https://github.com/<owner>/<repo>/issues/<number>)")
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == ' ' || r == '\t' {
			return Ref{}, fmt.Errorf("github: issue reference contains whitespace or control characters")
		}
	}
	const urlPrefix = "https://github.com/"
	if strings.HasPrefix(s, urlPrefix) {
		rest := strings.TrimPrefix(s, urlPrefix)
		parts := strings.Split(rest, "/")
		if len(parts) != 4 || parts[2] != "issues" {
			return Ref{}, fmt.Errorf("github: issue URL must be https://github.com/<owner>/<repo>/issues/<number>")
		}
		return newRef(parts[0], parts[1], parts[3])
	}
	hash := strings.LastIndexByte(s, '#')
	if hash <= 0 || hash == len(s)-1 {
		return Ref{}, fmt.Errorf("github: issue reference must be <owner>/<repo>#<number>")
	}
	repoPart := s[:hash]
	numPart := s[hash+1:]
	parts := strings.Split(repoPart, "/")
	if len(parts) != 2 {
		return Ref{}, fmt.Errorf("github: issue reference must be <owner>/<repo>#<number>")
	}
	return newRef(parts[0], parts[1], numPart)
}

// NewRef validates a repository and issue number.
func NewRef(repository string, number int) (Ref, error) {
	parts := strings.Split(repository, "/")
	if len(parts) != 2 {
		return Ref{}, fmt.Errorf("github: repository must be <owner>/<repo>")
	}
	ref, err := newRef(parts[0], parts[1], strconv.Itoa(number))
	if err != nil {
		return Ref{}, err
	}
	if ref.Number != number {
		return Ref{}, fmt.Errorf("github: issue number %d is invalid", number)
	}
	return ref, nil
}

func newRef(owner, repo, number string) (Ref, error) {
	if !ownerPattern.MatchString(owner) || strings.Contains(owner, "--") {
		return Ref{}, fmt.Errorf("github: invalid repository owner %q", owner)
	}
	if !repoPattern.MatchString(repo) || repo == "." || repo == ".." {
		return Ref{}, fmt.Errorf("github: invalid repository name %q", repo)
	}
	if number == "" || number[0] == '0' {
		return Ref{}, fmt.Errorf("github: issue number must be a positive integer without leading zeros")
	}
	for _, r := range number {
		if r < '0' || r > '9' {
			return Ref{}, fmt.Errorf("github: issue number %q must be digits", number)
		}
	}
	n, err := strconv.Atoi(number)
	if err != nil || n <= 0 {
		return Ref{}, fmt.Errorf("github: issue number %q must be a positive integer", number)
	}
	return Ref{Owner: owner, Repo: repo, Number: n}, nil
}

// Validate reports whether the reference is complete and syntactically valid.
func (r Ref) Validate() error {
	if r.Owner == "" || r.Repo == "" || r.Number <= 0 {
		return fmt.Errorf("github: incomplete issue reference")
	}
	_, err := NewRef(r.Repository(), r.Number)
	return err
}

// IsZero reports whether the reference is unset.
func (r Ref) IsZero() bool {
	return r.Owner == "" && r.Repo == "" && r.Number == 0
}

// Repository returns owner/repo.
func (r Ref) Repository() string {
	return r.Owner + "/" + r.Repo
}

// String returns the canonical owner/repo#number form.
func (r Ref) String() string {
	return r.Repository() + "#" + strconv.Itoa(r.Number)
}

// URL returns the canonical GitHub issue URL without trusting API responses.
func (r Ref) URL() string {
	return "https://github.com/" + r.Repository() + "/issues/" + strconv.Itoa(r.Number)
}

// APIPath returns the issue REST API path.
func (r Ref) APIPath() string {
	return "/repos/" + r.Repository() + "/issues/" + strconv.Itoa(r.Number)
}

// Equal reports whether two references identify the same issue. Owner and
// repository names compare case-insensitively as GitHub does.
func (r Ref) Equal(other Ref) bool {
	return strings.EqualFold(r.Owner, other.Owner) && strings.EqualFold(r.Repo, other.Repo) && r.Number == other.Number
}
