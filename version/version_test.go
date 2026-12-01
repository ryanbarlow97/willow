package version

import (
	"runtime/debug"
	"testing"
)

// build is what the go command records in a Willow program built in a
// checkout at the given version.
func build(version, time string) *debug.BuildInfo {
	info := &debug.BuildInfo{Main: debug.Module{Path: modulePath, Version: version}}
	if time != "" {
		info.Settings = []debug.BuildSetting{
			{Key: "vcs", Value: "git"},
			{Key: "vcs.time", Value: time},
		}
	}
	return info
}

// The version of a Willow program is the tag it was built from without its
// "v", and its date is the day of that commit. A commit after a tag, and
// uncommitted changes, stay visible in the version.
func TestVersionOfWillowProgram(t *testing.T) {
	for _, c := range []struct {
		name, module, time string
		version, date      string
	}{
		{"release", "v0.1.0", "2026-12-01T21:01:57Z", "0.1.0", "2026-12-01"},
		{"after a release", "v0.1.1-0.20261201210555-356c963bfe53", "2026-12-01T21:05:55Z",
			"0.1.1-0.20261201210555-356c963bfe53", "2026-12-01"},
		{"uncommitted changes", "v0.1.0+dirty", "2026-12-01T21:01:57Z", "0.1.0+dirty", "2026-12-01"},
		{"no tag yet", "v0.0.0-20261201210157-f8f274e5e148", "2026-12-01T21:01:57Z",
			"0.0.0-20261201210157-f8f274e5e148", "2026-12-01"},
		{"date is the day in UTC", "v0.1.0", "2026-12-01T23:30:00-05:00", "0.1.0", "2026-12-02"},
		{"go install of a release", "v0.1.0", "", "0.1.0", ""},
		{"source archive", "(devel)", "", Devel, ""},
		{"test binary", "", "", Devel, ""},
	} {
		version, date := fromBuild(build(c.module, c.time), true)
		if version != c.version || date != c.date {
			t.Errorf("%s: got version %q date %q, want %q %q", c.name, version, date, c.version, c.date)
		}
	}
}

// A program built on Willow reports the Willow in its go.mod, not its own
// version, and a replaced Willow is a working copy of unknown version.
func TestVersionOfProgramBuiltOnWillow(t *testing.T) {
	other := func(dep *debug.Module) *debug.BuildInfo {
		info := &debug.BuildInfo{
			Main:     debug.Module{Path: "example.org/tracker", Version: "v3.2.0"},
			Settings: []debug.BuildSetting{{Key: "vcs.time", Value: "2027-03-04T10:00:00Z"}},
			Deps:     []*debug.Module{{Path: "golang.org/x/net", Version: "v0.63.0"}},
		}
		if dep != nil {
			info.Deps = append(info.Deps, dep)
		}
		return info
	}
	for _, c := range []struct {
		name    string
		dep     *debug.Module
		version string
	}{
		{"release", &debug.Module{Path: modulePath, Version: "v0.1.0"}, "0.1.0"},
		{"commit", &debug.Module{Path: modulePath, Version: "v0.1.1-0.20261201210555-356c963bfe53"},
			"0.1.1-0.20261201210555-356c963bfe53"},
		{"replaced", &debug.Module{Path: modulePath, Version: "v0.1.0",
			Replace: &debug.Module{Path: "../willow"}}, Devel},
		{"not a dependency", nil, Devel},
	} {
		version, date := fromBuild(other(c.dep), true)
		if version != c.version || date != "" {
			t.Errorf("%s: got version %q date %q, want %q and no date", c.name, version, date, c.version)
		}
	}
}

// A program with no build information at all still has a version to print.
func TestVersionWithoutBuildInfo(t *testing.T) {
	if version, date := fromBuild(nil, false); version != Devel || date != "" {
		t.Errorf("got version %q date %q, want %q and no date", version, date, Devel)
	}
}
