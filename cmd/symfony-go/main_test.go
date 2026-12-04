package main

import (
	"strings"
	"testing"
)

func TestFrameworkSource(t *testing.T) {
	tests := []struct {
		name                             string
		path, version, installer, source string
		wantPath, wantVersion, wantErr   string
	}{
		{name: "a release requires its own version", installer: "v0.3.0", wantVersion: "v0.3.0"},
		{name: "a release ignores the sources it was built from", installer: "v0.3.0", source: "/src/symfony-go", wantVersion: "v0.3.0"},
		{name: "a development build uses its checkout", installer: "dev", source: "/src/symfony-go", wantPath: "/src/symfony-go"},
		{name: "an explicit version wins", version: "v0.2.0", installer: "v0.3.0", wantVersion: "v0.2.0"},
		{name: "an explicit path wins", path: "../fw", installer: "v0.3.0", wantPath: "../fw"},
		{name: "both options", path: "../fw", version: "v0.2.0", wantErr: "cannot be used together"},
		{name: "a development build without its sources", installer: "dev", wantErr: "--framework-version=vX.Y.Z"},
	}
	for _, tt := range tests {
		opts, err := frameworkSource(tt.path, tt.version, tt.installer, tt.source)
		if tt.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("%s: err = %v, want it to mention %q", tt.name, err, tt.wantErr)
			}
			continue
		}
		if err != nil || opts.FrameworkPath != tt.wantPath || opts.FrameworkVersion != tt.wantVersion {
			t.Errorf("%s: got %+v, %v", tt.name, opts, err)
		}
	}
}
