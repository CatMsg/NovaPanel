package config

import "testing"

func TestRuntimeEnv(t *testing.T) {
	t.Setenv("NOVAS_TEST", "current")
	if got := RuntimeEnv("TEST"); got != "current" {
		t.Fatal(got)
	}
	t.Setenv("NOVAS_TEST", "")
	if got := RuntimeEnv("TEST"); got != "" {
		t.Fatal(got)
	}
}

func TestDevelopmentSafeModeRequiresExplicitDataPlaneOptIn(t *testing.T) {
	t.Setenv("NOVAS_DEVELOPMENT_DEFAULT_ADMIN", "")
	t.Setenv("NOVAS_DEVELOPMENT_ENABLE_DATA_PLANE", "")
	if IsDevelopmentSafeMode() {
		t.Fatal("production mode must not be treated as development safe mode")
	}

	t.Setenv("NOVAS_DEVELOPMENT_DEFAULT_ADMIN", "1")
	if !IsDevelopmentSafeMode() {
		t.Fatal("development mode should isolate the data plane by default")
	}

	t.Setenv("NOVAS_DEVELOPMENT_ENABLE_DATA_PLANE", "1")
	if IsDevelopmentSafeMode() {
		t.Fatal("explicit data-plane opt-in should disable development safe mode")
	}
}
