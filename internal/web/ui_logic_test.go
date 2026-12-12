package web

import (
	"os/exec"
	"testing"
)

func TestWebUILogic(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("node is required to check Web UI timezone, token, and agent logic")
	}
	out, err := exec.Command(node, "logic_test.js").CombinedOutput()
	if err != nil {
		t.Fatalf("logic_test.js: %v\n%s", err, out)
	}
}
