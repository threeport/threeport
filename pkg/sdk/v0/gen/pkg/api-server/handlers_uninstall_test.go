package apiserver

import (
	"fmt"
	"strings"
	"testing"

	. "github.com/dave/jennifer/jen"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestModuleCreatesCheckForAnUninstallInTheInsertsTransaction covers the check
// that keeps an uninstall from dropping an object created after it looked. It
// is only safe inside the insert's transaction, so it must use that handle and
// come first, for objects with a controller and without one.
func TestModuleCreatesCheckForAnUninstallInTheInsertsTransaction(t *testing.T) {
	const name = "widget.example.com/widget-module-api"

	for _, test := range []struct {
		name   string
		notify *Statement
	}{
		{"object with a controller", Return(Id("notification"), Nil())},
		{"object without a controller", nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			generated := fmt.Sprintf("%#v", wrapCreateRetry(name, "widget", test.notify))

			assert.True(t, strings.HasPrefix(generated, "h.Handler.WriteNotify("),
				"WriteNotify runs what it is given in one transaction: %s", generated)
			check := strings.Index(generated, fmt.Sprintf(`RefuseCreateDuringUninstall(db, %q)`, name))
			insert := strings.Index(generated, "db.Create(&widget)")
			require.Positive(t, check, "the create checks for an uninstall: %s", generated)
			require.Positive(t, insert)
			assert.Less(t, check, insert, "the check comes before the insert")
		})
	}
}

// TestCoreCreatesDoNotCheckForAnUninstall covers core Threeport, which can't be
// uninstalled as a module.
func TestCoreCreatesDoNotCheckForAnUninstall(t *testing.T) {
	for _, notify := range []*Statement{nil, Return(Id("notification"), Nil())} {
		generated := fmt.Sprintf("%#v", wrapCreateRetry("", "widget", notify))
		assert.NotContains(t, generated, "RefuseCreateDuringUninstall")
		assert.NotContains(t, generated, "h.Handler.")
	}
}
