package state

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestOpenEventsRepairsTornTail(t *testing.T) {
	for name, tail := range map[string]string{"partial": `{"seq":2,"ty`, "unterminated": `{"seq":2,"type":"retry"}`} {
		path := filepath.Join(t.TempDir(), "events.jsonl")
		if err := os.WriteFile(path, []byte("{\"seq\":1,\"type\":\"retry\"}\n"+tail), 0o644); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			log, err := OpenEvents(path, nil)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if _, err := log.Append(Event{Type: EventRetry}); err != nil {
				t.Fatal(err)
			}
			log.Close()
		}
		if _, err := ReadEvents(path); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

func TestStoreLockIsExclusive(t *testing.T) {
	store := NewStore(t.TempDir(), "wf")
	unlock, err := store.Lock()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Lock(); err == nil {
		t.Fatal("second lock succeeded")
	}
	unlock()
	again, err := store.Lock()
	if err != nil {
		t.Fatal(err)
	}
	again()
}

func TestStoreLockReleasesInheritedDescriptor(t *testing.T) {
	store := NewStore(t.TempDir(), "wf")
	unlock, err := store.Lock()
	if err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(store.Dir(), "lock")
	dupFD, err := syscall.Dup(findOpenFD(t, lockPath))
	if err != nil {
		unlock()
		t.Fatal(err)
	}
	defer syscall.Close(dupFD)
	unlock()

	reopened, err := os.OpenFile(lockPath, os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if err := syscall.Flock(int(reopened.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("lock still held after unlock with inherited descriptor open: %v", err)
	}
	_ = syscall.Flock(int(reopened.Fd()), syscall.LOCK_UN)
}

func findOpenFD(t *testing.T, path string) int {
	t.Helper()
	want, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	wantStat, ok := want.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatalf("unsupported Stat_t for %s", path)
	}
	for fd := 3; fd < 1024; fd++ {
		var got syscall.Stat_t
		if err := syscall.Fstat(fd, &got); err != nil {
			continue
		}
		if got.Dev == wantStat.Dev && got.Ino == wantStat.Ino {
			return fd
		}
	}
	t.Fatalf("no open descriptor found for %s", path)
	return -1
}

func TestLatestArtifactsPrefersLastStoredWithinRevision(t *testing.T) {
	st := NewState("wf", "r", "mock", OriginMock, time.Now())
	st.AddArtifact(ArtifactRef{Task: "requirements", Name: "r.md", Revision: 1, Attempt: 2, Digest: "old"})
	st.AddArtifact(ArtifactRef{Task: "requirements", Name: "r.md", Revision: 1, Attempt: 1, Digest: "new"})
	if got := st.LatestArtifacts("requirements", 1); len(got) != 1 || got[0].Digest != "new" {
		t.Fatalf("got %+v", got)
	}
}
