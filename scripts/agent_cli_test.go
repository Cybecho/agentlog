package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

// TestAgentEntrypoint runs the official file-less collector CLI tests.
// python3 is part of CI (ubuntu-latest) and of `go test ./...`.
func TestAgentEntrypoint(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal("python3 is required to test scripts/agentlog-agent.py")
	}
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("locate scripts package")
	}
	dir := filepath.Dir(file)
	cmd := exec.Command(py, filepath.Join(dir, "agentlog_agent_test.py"))
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "PYTHONDONTWRITEBYTECODE=1", "PYTHONIOENCODING=utf-8")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("agentlog-agent tests failed: %v\n%s", err, out)
	}
}
