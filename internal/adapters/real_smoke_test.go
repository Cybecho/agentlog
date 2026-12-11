package adapters

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// TestRealMachineSmoke parses the real runtime directories of the current user.
// It is opt-in (AGENTLOG_REAL_SMOKE=1) and prints aggregate counts only.
func TestRealMachineSmoke(t *testing.T) {
	if os.Getenv("AGENTLOG_REAL_SMOKE") != "1" {
		t.Skip("set AGENTLOG_REAL_SMOKE=1 to scan this machine's runtimes")
	}
	home, _ := os.UserHomeDir()
	for _, a := range All(Options{Home: home}) {
		res, err := a.Scan(context.Background(), 0)
		if err != nil {
			t.Errorf("%s: %v", a.Name(), err)
			continue
		}
		var total int64
		for _, e := range res.Events {
			total += e.Tokens.Total()
			if err := e.Validate(); err != nil {
				t.Errorf("%s invalid event: %v", a.Name(), err)
				break
			}
		}
		b, _ := json.Marshal(res.Sessions)
		if strings.Contains(string(b), home+"/") {
			t.Errorf("%s: home path leaked", a.Name())
		}
		t.Logf("%-12s installed=%v mode=%s sessions=%d/%d events=%d parse_errors=%d tokens=%d last_error=%q",
			a.Name(), res.Health.Installed, res.Health.Mode, len(res.Sessions), res.Health.SessionCount, len(res.Events), res.Health.ParseErrors, total, TruncateRunes(res.Health.LastError, 100))
	}
}
