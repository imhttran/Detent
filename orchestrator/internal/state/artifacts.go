package state

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

var artifactNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
var taskKeyRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

func ValidateArtifactName(name string) error {
	if !artifactNameRE.MatchString(name) || name == "." || name == ".." {
		return fmt.Errorf("artifact: invalid name %q (allowed: letters, digits, dot, underscore, hyphen)", name)
	}
	return nil
}

func ValidateTaskKey(key string) error {
	if !taskKeyRE.MatchString(key) || key == "." || key == ".." {
		return fmt.Errorf("artifact: invalid task key %q", key)
	}
	return nil
}

func Digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// StoreArtifact writes an artifact below the workflow artifacts directory and
// returns its metadata. The path is derived only from validated components.
func StoreArtifact(store *Store, task, name string, revision, attempt int, content []byte, now time.Time) (ArtifactRef, error) {
	if err := ValidateTaskKey(task); err != nil {
		return ArtifactRef{}, err
	}
	if err := ValidateArtifactName(name); err != nil {
		return ArtifactRef{}, err
	}
	if revision < 0 || attempt < 0 {
		return ArtifactRef{}, fmt.Errorf("artifact: invalid revision/attempt (%d/%d)", revision, attempt)
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	base := store.ArtifactsDir()
	dir := filepath.Join(base, fmt.Sprintf("r%d", revision), task, fmt.Sprintf("a%d", attempt))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return ArtifactRef{}, fmt.Errorf("artifact: create dir: %w", err)
	}
	full := filepath.Join(dir, name)
	if _, err := os.Stat(full); err == nil {
		for n := 2; ; n++ {
			candidateDir := filepath.Join(dir, fmt.Sprintf("v%d", n))
			candidate := filepath.Join(candidateDir, name)
			if _, err := os.Stat(candidate); os.IsNotExist(err) {
				if err := os.MkdirAll(candidateDir, 0o755); err != nil {
					return ArtifactRef{}, fmt.Errorf("artifact: create dir: %w", err)
				}
				full = candidate
				break
			}
		}
	}
	if err := ensureWithin(base, full); err != nil {
		return ArtifactRef{}, err
	}
	tmp, err := os.CreateTemp(dir, ".artifact-*.tmp")
	if err != nil {
		return ArtifactRef{}, fmt.Errorf("artifact: temp: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(content); err != nil {
		tmp.Close()
		return ArtifactRef{}, fmt.Errorf("artifact: write: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return ArtifactRef{}, fmt.Errorf("artifact: sync: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return ArtifactRef{}, fmt.Errorf("artifact: close: %w", err)
	}
	if err := os.Rename(tmpName, full); err != nil {
		return ArtifactRef{}, fmt.Errorf("artifact: rename: %w", err)
	}
	rel, err := filepath.Rel(store.Dir(), full)
	if err != nil {
		return ArtifactRef{}, fmt.Errorf("artifact: relative path: %w", err)
	}
	return ArtifactRef{
		Task:      task,
		Name:      name,
		Revision:  revision,
		Attempt:   attempt,
		Path:      filepath.ToSlash(rel),
		Digest:    Digest(content),
		Size:      int64(len(content)),
		CreatedAt: now.UTC(),
	}, nil
}

// ReadArtifact reads a workflow artifact reference, rejecting paths that escape
// the workflow directory.
func ReadArtifact(store *Store, ref ArtifactRef) ([]byte, error) {
	if err := ValidateArtifactName(ref.Name); err != nil {
		return nil, err
	}
	full := filepath.Join(store.Dir(), filepath.FromSlash(ref.Path))
	if err := ensureWithin(store.Dir(), full); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(full)
	if err != nil {
		return nil, fmt.Errorf("artifact: read %s: %w", ref.Path, err)
	}
	if ref.Digest != "" && Digest(data) != ref.Digest {
		return nil, fmt.Errorf("artifact: %s digest mismatch", ref.Path)
	}
	return data, nil
}

func ensureWithin(base, target string) error {
	cleanBase := filepath.Clean(base)
	cleanTarget := filepath.Clean(target)
	rel, err := filepath.Rel(cleanBase, cleanTarget)
	if err != nil {
		return fmt.Errorf("artifact: path check: %w", err)
	}
	if rel == ".." || len(rel) >= 3 && rel[:3] == ".."+string(filepath.Separator) || filepath.IsAbs(rel) {
		return fmt.Errorf("artifact: path %q escapes artifact root", target)
	}
	return nil
}
