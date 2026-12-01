package store

import (
	"database/sql/driver"

	"modernc.org/sqlite"

	"github.com/ryanbarlow97/willow/core"
)

// pathFold is the form two spellings of a path share when Windows or macOS
// would open the same file for both: Unicode case folding (NTFS compares
// names in upper case for every script, not only ASCII) and canonical
// normalisation (macOS treats é and e plus a combining accent as one name).
// Folding fully also equates a few pairs NTFS keeps apart, such as ß and ss;
// refusing those as well is the safe side.
func pathFold(p string) string { return core.FoldPath(p) }

// willow_fold exposes pathFold to SQL, because SQLite's lower() folds ASCII
// letters only: lower('Ä') is 'Ä'.
func init() {
	sqlite.MustRegisterDeterministicScalarFunction("willow_fold", 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		switch v := args[0].(type) {
		case string:
			return pathFold(v), nil
		case []byte:
			return pathFold(string(v)), nil
		}
		return args[0], nil
	})
}
