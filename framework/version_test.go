package framework

import (
	"runtime/debug"
	"testing"
)

func TestResolveVersion(t *testing.T) {
	info := func(main debug.Module, deps ...*debug.Module) func() (*debug.BuildInfo, bool) {
		return func() (*debug.BuildInfo, bool) { return &debug.BuildInfo{Main: main, Deps: deps}, true }
	}
	local := &debug.Module{Path: Module, Version: "v0.0.0", Replace: &debug.Module{Path: "../.."}}
	tests := []struct {
		name     string
		injected string
		read     func() (*debug.BuildInfo, bool)
		want     string
	}{
		{"release build flag wins", "v1.2.3", info(debug.Module{Path: Module, Version: "(devel)"}), "v1.2.3"},
		{"go install of a tag", "", info(debug.Module{Path: Module, Version: "v0.4.0"}), "v0.4.0"},
		{"go install of a commit", "", info(debug.Module{Path: Module, Version: "v0.0.0-20261204120000-abcdef123456"}), "v0.0.0-20261204120000-abcdef123456"},
		{"working copy", "", info(debug.Module{Path: Module, Version: "(devel)"}), DevVersion},
		{"modified working copy", "", info(debug.Module{Path: Module, Version: "v0.4.0+dirty"}), DevVersion},
		{"application requiring a release", "", info(debug.Module{Path: "app"}, &debug.Module{Path: "other", Version: "v9.9.9"}, &debug.Module{Path: Module, Version: "v0.5.1"}), "v0.5.1"},
		{"application using a local checkout", "", info(debug.Module{Path: "app"}, local), DevVersion},
		{"no build information", "", func() (*debug.BuildInfo, bool) { return nil, false }, DevVersion},
		{"unrelated binary", "", info(debug.Module{Path: "app", Version: "v3.0.0"}), DevVersion},
	}
	for _, tt := range tests {
		if got := resolveVersion(tt.injected, tt.read); got != tt.want {
			t.Errorf("%s: got %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestIsReleaseVersion(t *testing.T) {
	for v, want := range map[string]bool{
		"v0.1.0": true, "v1.20.3": true, "v1.0.0-rc.1": true, "v0.0.0-20261204120000-abcdef123456": true,
		"": false, "dev": false, "(devel)": false, "0.1.0": false, "v1": false, "v1.2": false, "v1.2.x": false,
		"v1..3": false, "v0.1.0+dirty": false, "latest": false, "v1.2.3.4": false,
	} {
		if got := IsReleaseVersion(v); got != want {
			t.Errorf("IsReleaseVersion(%q) = %v, want %v", v, got, want)
		}
	}
}
