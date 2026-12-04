package framework

import (
	"runtime/debug"
	"strings"
)

// Module is the Go module path of the framework.
const Module = "github.com/MakFly/symfony-go"

// DevVersion is the version reported by a build that is not a release: a
// working copy, or a `replace` directive pointing at one.
const DevVersion = "dev"

// version is set by release builds:
//
//	go build -ldflags "-X github.com/MakFly/symfony-go/framework.version=v0.1.0"
var version string

// Version is the version of the framework compiled into this binary: a
// module version such as "v0.1.0" for a release, or DevVersion.
//
// It comes from the linker flag of a release build, otherwise from the
// build information Go records: the version of the framework module as
// required by the application, or as installed with `go install`.
var Version = resolveVersion(version, debug.ReadBuildInfo)

func resolveVersion(injected string, readBuildInfo func() (*debug.BuildInfo, bool)) string {
	if injected != "" {
		return injected
	}
	info, ok := readBuildInfo()
	if !ok {
		return DevVersion
	}
	candidate := ""
	if info.Main.Path == Module {
		candidate = info.Main.Version
	}
	for _, dep := range info.Deps {
		if dep.Path == Module {
			candidate = dep.Version
			if dep.Replace != nil {
				// Replaced by a local directory: not a published version.
				candidate = ""
			}
		}
	}
	if !IsReleaseVersion(candidate) {
		return DevVersion
	}
	return candidate
}

// IsReleaseVersion reports whether v names a version that can be fetched
// as a Go module: "v1.2.3", a pre-release, or a pseudo-version. Builds from
// a modified working copy ("+dirty") and "(devel)" are not.
func IsReleaseVersion(v string) bool {
	if !strings.HasPrefix(v, "v") || strings.Contains(v, "+dirty") {
		return false
	}
	core, _, _ := strings.Cut(strings.TrimPrefix(v, "v"), "-")
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return false
	}
	for _, part := range parts {
		if part == "" {
			return false
		}
		for _, c := range part {
			if c < '0' || c > '9' {
				return false
			}
		}
	}
	return true
}
