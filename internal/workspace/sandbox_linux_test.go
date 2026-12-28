//go:build linux

package workspace

import (
	"encoding/json"
	"runtime"
	"strings"
	"testing"
)

func TestLinuxSandboxProfileShape(t *testing.T) {
	if got, want := sandboxBackendID(), linuxBackendID(runtime.GOARCH); got != want {
		t.Errorf("backend ID = %q, want %q", got, want)
	}
	raw := SandboxProfile("/ws", "/cache", "/cache/tmp")
	if strings.Contains(raw, "sandbox-exec") {
		t.Fatalf("Linux profile must not reference sandbox-exec: %s", raw)
	}
	var spec linuxSandboxSpec
	if err := json.Unmarshal([]byte(raw), &spec); err != nil {
		t.Fatalf("unmarshal profile: %v", err)
	}
	if spec.Version != linuxSandboxSpecVersion || spec.Network != linuxSandboxNetworkPolicy {
		t.Fatalf("unexpected spec header: %+v", spec)
	}
	for _, want := range []string{"/ws", "/cache", "/cache/tmp"} {
		found := false
		for _, p := range spec.ReadWrite {
			if p == want {
				found = true
			}
		}
		if !found {
			t.Fatalf("read-write paths %v missing %q", spec.ReadWrite, want)
		}
	}
	for _, want := range []string{"/usr", "/etc", "/opt", "/proc/self"} {
		found := false
		for _, p := range spec.ReadOnly {
			if p == want {
				found = true
			}
		}
		if !found {
			t.Fatalf("read-only paths %v missing %q", spec.ReadOnly, want)
		}
	}
	hasNull := false
	for _, p := range spec.Devices {
		if p == "/dev/null" {
			hasNull = true
		}
	}
	if !hasNull {
		t.Fatalf("device paths %v missing /dev/null", spec.Devices)
	}
}

func TestLinuxSandboxSpecValidation(t *testing.T) {
	valid := SandboxProfile("/ws", "/cache", "/cache/tmp")
	if _, err := parseLinuxSandboxSpec(valid); err != nil {
		t.Fatalf("valid profile rejected: %v", err)
	}
	for _, raw := range []string{
		`{}`,
		`{"version":1,"network":"allow","read_write":["/ws","/cache"]}`,
		`{"version":1,"network":"deny_tcp_udp","read_write":["relative"]}`,
		`{"version":1,"network":"deny_tcp_udp","read_write":["/ws"],"unknown":true}`,
		`{"version":1,"network":"deny_tcp_udp","read_write":["/ws","/cache"]} trailing`,
	} {
		if _, err := parseLinuxSandboxSpec(raw); err == nil {
			t.Errorf("invalid profile accepted: %s", raw)
		}
	}
}

func TestLinuxSandboxSupportedReportsCapabilities(t *testing.T) {
	if err := SandboxSupported(); err != nil {
		t.Logf("verification sandbox unavailable on this host: %v", err)
	}
}
