package ui

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestReleaseComparison(t *testing.T) {
	for _, tc := range []struct {
		latest string
		want   bool
	}{{"v0.1", false}, {"v0.1.0", false}, {"v0.1.1", true}, {"v0.2", true}, {"v0.10", true}, {"v1.0", true}, {"v0.0.9", false}, {"v0.2-beta", false}, {"", false}, {"garbage", false}} {
		if got := newerRelease(tc.latest, "v0.1"); got != tc.want {
			t.Errorf("%s newer than v0.1: %v", tc.latest, got)
		}
	}
}
func TestVersionFileMatchesApplication(t *testing.T) {
	b, err := os.ReadFile("../../VERSION")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(b)) != Version {
		t.Fatal("VERSION and app version differ")
	}
}

func TestVersionLabel(t *testing.T) {
	for _, tag := range []string{"", "other"} {
		if got := versionLabel(tag); got != Version+"+source" {
			t.Errorf("source version with tag %q = %q", tag, got)
		}
	}
	if got := versionLabel(Version); got != Version {
		t.Errorf("release version = %q", got)
	}
}

func TestVersionInfoMatchesBuild(t *testing.T) {
	// Supply a cached result so this test never needs GitHub.
	releases.checked = time.Now()
	releases.latest = "v999.0.0"
	defer func() { releases.checked, releases.latest = time.Time{}, "" }()
	w := httptest.NewRecorder()
	VersionInfo(w, httptest.NewRequest("GET", "/api/version", nil))
	var result struct {
		Version         string
		UpdateAvailable bool
	}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	want := Version + "+source"
	if releaseTag == Version {
		want = Version
	}
	if result.Version != want || !result.UpdateAvailable {
		t.Fatalf("version response = %+v, want %s with update", result, want)
	}
}
