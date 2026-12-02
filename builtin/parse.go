package builtin

import (
	"flag"
	"fmt"
	"io"
	"strings"
)

// multi is a repeatable string flag.
type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

// atMost refuses arguments a command has no use for. Ignoring them would do
// something other than what was asked: "wlw update adsl.sas" would update
// every file.
func atMost(max int, pos []string, usage string) error {
	if len(pos) > max {
		return fmt.Errorf("unexpected argument %q\nusage: %s", pos[max], usage)
	}
	return nil
}

func parse(fs *flag.FlagSet, args []string) []string {
	if jsonOut {
		fs.SetOutput(io.Discard)
	}
	// allow flags after positional arguments
	var pos []string
	for len(args) > 0 {
		if err := fs.Parse(args); err != nil {
			fail(fmt.Errorf("%s: %w", fs.Name(), err))
		}
		rest := fs.Args()
		// After "--", every argument is a path, even one that looks like a flag.
		if n := len(args) - len(rest); n > 0 && args[n-1] == "--" && !takesValue(fs, args[:n-1]) {
			return append(pos, rest...)
		}
		args = rest
		if len(args) > 0 {
			pos = append(pos, args[0])
			args = args[1:]
		}
	}
	return pos
}

// takesValue reports whether the last of consumed is a flag still waiting
// for its value, so that a following "--" is that value, not the separator
// ("wlw commit -m -- a.sas").
func takesValue(fs *flag.FlagSet, consumed []string) bool {
	if len(consumed) == 0 {
		return false
	}
	a := consumed[len(consumed)-1]
	name := strings.TrimLeft(a, "-")
	if !strings.HasPrefix(a, "-") || name == "" || strings.Contains(name, "=") {
		return false
	}
	f := fs.Lookup(name)
	if f == nil {
		return false
	}
	if b, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && b.IsBoolFlag() {
		return false
	}
	// "-m -m --": the earlier flag took the later one as its value.
	return !takesValue(fs, consumed[:len(consumed)-1])
}

// noOptions drops the "--" that ends options, for commands that take none.
func noOptions(args []string) []string {
	if len(args) > 0 && args[0] == "--" {
		return args[1:]
	}
	return args
}
