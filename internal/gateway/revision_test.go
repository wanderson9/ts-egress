package gateway

import "testing"

func TestRevisionRejectsPreRestartEdits(t *testing.T) {
	old := []Route{{Domain: "app.example.com", Upstream: "http://old:3000", Enabled: true}}
	current := []Route{{Domain: "app.example.com", Upstream: "http://new:3000", Enabled: true}}
	first := New(nil)
	first.Replace(old)
	stale := first.Revision()
	first.Replace(current)
	restarted := New(nil)
	restarted.Replace(current)
	if restarted.ReplaceAtRevision(old, stale) {
		t.Fatal("pre-restart revision accepted")
	}
	if restarted.Revision() > 1<<53 {
		t.Fatal("revision not JavaScript-safe")
	}
}
