// Package version reports which Willow a program was built from, to wlw,
// willow and the documentation.
//
// Nothing in the source says which release it is, so there is nothing to
// edit when one is made: a release is the commit a tag such as v0.1.0 names.
// The go command records what it builds from in every program. In a
// checkout that is the tag on the commit, or for a commit after a tag a
// pseudo-version that names the commit (v0.1.1-0.20261201210555-356c963bfe53),
// with "+dirty" when files were changed and not committed.
package version

import (
	"runtime/debug"
	"strings"
	"time"
)

// modulePath is the Willow module, as go.mod names it.
const modulePath = "github.com/ryanbarlow97/willow"

// devel is the Version of a program that was not told what it was built
// from: one built from a source archive instead of a checkout, or with
// -buildvcs=false, and every test.
const devel = "devel"

// Version is the Willow release the program was built from, without the "v"
// of its tag ("0.1.0"), or "devel" when that is not known.
//
// Date is the day that commit was made, as YYYY-MM-DD in UTC, which for a
// release is the commit its tag names. It is empty when the program was not
// built in a checkout.
var Version, Date = fromBuild(debug.ReadBuildInfo())

// fromBuild finds Willow in what the go command recorded in the program.
// Willow is the main module of its own programs and a dependency of a
// program built on it, which reports the Willow it was built with.
func fromBuild(info *debug.BuildInfo, ok bool) (version, date string) {
	if !ok {
		return devel, ""
	}
	if info.Main.Path != modulePath {
		for _, dep := range info.Deps {
			if dep.Path != modulePath {
				continue
			}
			// A replaced module is somebody's working copy, and the
			// version beside it is not what was built.
			if dep.Replace != nil {
				return devel, ""
			}
			return release(dep.Version), ""
		}
		return devel, ""
	}
	version = release(info.Main.Version)
	if version == devel {
		return devel, ""
	}
	for _, s := range info.Settings {
		if s.Key != "vcs.time" {
			continue
		}
		if t, err := time.Parse(time.RFC3339, s.Value); err == nil {
			date = t.UTC().Format("2006-01-02")
		}
	}
	return version, date
}

// release turns a module version into a Willow version. The go command
// writes "(devel)", or nothing, when it does not know the version.
func release(v string) string {
	if len(v) < 2 || v[0] != 'v' || v[1] < '0' || v[1] > '9' {
		return devel
	}
	return strings.TrimPrefix(v, "v")
}
