package builtin

import (
	"flag"
	"reflect"
	"testing"
)

func TestParseHonoursDoubleDash(t *testing.T) {
	for _, c := range []struct {
		args []string
		pos  []string
		msg  string
		rel  bool
	}{
		{[]string{"a.sas", "--release"}, []string{"a.sas"}, "", true},
		{[]string{"--", "a.sas", "--release"}, []string{"a.sas", "--release"}, "", false},
		{[]string{"-m", "--", "a.sas", "--release"}, []string{"a.sas"}, "--", true},
		{[]string{"-m", "x", "--", "--release"}, []string{"--release"}, "x", false},
	} {
		fs := flag.NewFlagSet("commit", flag.ContinueOnError)
		msg := fs.String("m", "", "")
		rel := fs.Bool("release", false, "")
		pos := parse(fs, c.args)
		if !reflect.DeepEqual(pos, c.pos) || *msg != c.msg || *rel != c.rel {
			t.Errorf("parse(%q) = %q, -m %q, --release %v; want %q, %q, %v", c.args, pos, *msg, *rel, c.pos, c.msg, c.rel)
		}
	}
}
