package agent

import (
	"encoding/json"
	"testing"
)

// The warning Codex sends when fazai keeps its log database closed is accepted there and nowhere
// else, and no other warning is.
func TestCodexLogsBlockedWarning(t *testing.T) {
	quoted, err := json.Marshal(codexLogsBlockedWarning)
	if err != nil {
		t.Fatal(err)
	}
	expected := `{"threadId":null,"message":` + string(quoted) + `}`
	for _, tc := range []struct {
		name    string
		blocked bool
		params  string
		want    bool
	}{
		{"expected", true, expected, true},
		{"without a thread field", true, `{"message":` + string(quoted) + `}`, true},
		{"logs not blocked", false, expected, false},
		{"other text", true, `{"threadId":null,"message":"something else"}`, false},
		{"for a thread", true, `{"threadId":"t","message":` + string(quoted) + `}`, false},
		{"no message", true, `{"threadId":null}`, false},
		{"repeated message", true, `{"message":"x","message":` + string(quoted) + `}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &codexStartup{logsBlocked: tc.blocked}
			err := c.notification(rpcMessage{Method: "warning", Params: json.RawMessage(tc.params)})
			if (err == nil) != tc.want {
				t.Errorf("during startup: %v, want accepted %v", err, tc.want)
			}
		})
	}
}
