package provider

import (
	"os"
	"testing"
)

// Failing tests print provider commands, environment included. Keep a real key
// out of them; only the opt-in smoke test needs it.
func TestMain(m *testing.M) {
	if os.Getenv("RUN_PROVIDER_SMOKE") != "1" {
		os.Unsetenv("OLLAMA_API_KEY")
	}
	os.Exit(m.Run())
}
