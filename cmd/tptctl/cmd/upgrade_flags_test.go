package cmd

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"

	api_v0 "github.com/threeport/threeport/pkg/api/v0"
)

// runUpgradeFlags parses args on a fresh blue-green command and returns the new
// name it resolves, with everything the command printed.
func runUpgradeFlags(args ...string) (newName string, output string, err error) {
	// registering the flags again resets the variables they are bound to
	parent := &cobra.Command{Use: "control-plane", SilenceUsage: true, SilenceErrors: true}
	child := &cobra.Command{
		Use: "blue-green",
		RunE: func(cmd *cobra.Command, args []string) error {
			var err error
			newName, err = newControlPlaneName(cmd)
			return err
		},
	}
	parent.AddCommand(child)
	addChildControlPlaneFlags(parent)
	addNewControlPlaneFlags(child)

	var printed bytes.Buffer
	parent.SetOut(&printed)
	parent.SetErr(&printed)
	parent.SetArgs(append([]string{"blue-green"}, args...))
	err = parent.Execute()
	return newName, printed.String(), err
}

// TestBlueGreenNewNameFlags covers which new-name flag each source takes, and
// the deprecated child flag.
func TestBlueGreenNewNameFlags(t *testing.T) {
	const (
		oldWarning = "Flag --old-control-plane-name has been deprecated, use --child-control-plane-name instead"
		newWarning = "Flag --new-control-plane-name has been deprecated for a child, use --new-child-control-plane-name instead"
	)
	rows := []struct {
		name     string
		args     []string
		child    string
		want     string
		warnings []string
		refused  string
	}{
		{
			name: "connected",
			args: []string{"--new-control-plane-name", "prod-2"},
			want: "prod-2",
		},
		{
			name:    "connected without a new name",
			refused: "--new-control-plane-name is required",
		},
		{
			name:    "connected with a new child name",
			args:    []string{"--new-child-control-plane-name", "team-a-2"},
			refused: "--new-child-control-plane-name needs --child-control-plane-name",
		},
		{
			name:  "child",
			args:  []string{"--child-control-plane-name", "team-a", "--new-child-control-plane-name", "team-a-2"},
			child: "team-a",
			want:  "team-a-2",
		},
		{
			name:    "child without a new name",
			args:    []string{"--child-control-plane-name", "team-a"},
			refused: "--new-child-control-plane-name is required",
		},
		{
			name:    "child with the connected control plane's new name flag",
			args:    []string{"--child-control-plane-name", "team-a", "--new-control-plane-name", "team-a-2"},
			refused: "use --new-child-control-plane-name",
		},
		{
			name:     "deprecated child flag with the new name flag it was released with",
			args:     []string{"--old-control-plane-name", "team-a", "--new-control-plane-name", "team-a-2"},
			child:    "team-a",
			want:     "team-a-2",
			warnings: []string{oldWarning, newWarning},
		},
		{
			name:     "deprecated child flag with a new child name",
			args:     []string{"--old-control-plane-name", "team-a", "--new-child-control-plane-name", "team-a-2"},
			child:    "team-a",
			want:     "team-a-2",
			warnings: []string{oldWarning},
		},
		{
			name:    "both child flags",
			args:    []string{"--old-control-plane-name", "a", "--child-control-plane-name", "b", "--new-child-control-plane-name", "c"},
			refused: "none of the others can be",
		},
		{
			name:    "both new name flags",
			args:    []string{"--child-control-plane-name", "a", "--new-control-plane-name", "b", "--new-child-control-plane-name", "c"},
			refused: "none of the others can be",
		},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			got, output, err := runUpgradeFlags(row.args...)
			if row.refused != "" {
				require.ErrorContains(t, err, row.refused)
				return
			}
			require.NoError(t, err)
			require.Equal(t, row.want, got)
			require.Equal(t, row.child, upgradeChildControlPlaneName)
			require.Equal(t, len(row.warnings), strings.Count(output, "deprecated"), output)
			for _, warning := range row.warnings {
				require.Contains(t, output, warning)
			}
		})
	}
}

// moduleUpgradeServer is the API of a control plane named root that has one
// child, team-a, and one control plane it does not manage, stranger. It accepts
// every write and records it.
func moduleUpgradeServer(t *testing.T) (*httptest.Server, *[]string) {
	t.Helper()

	var server *httptest.Server
	var writes []string
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		endpoint := strings.TrimPrefix(server.URL, "http://")
		root := `{"ID":1,"Name":"root","IsSelf":true}`
		rows := map[string]string{
			"root":     root,
			"team-a":   fmt.Sprintf(`{"ID":2,"Name":"team-a","IsSelf":false,"ParentControlPlaneInstanceID":1,"AuthEnabled":false,"ApiServerEndpoint":%q}`, endpoint),
			"stranger": fmt.Sprintf(`{"ID":3,"Name":"stranger","IsSelf":false,"AuthEnabled":false,"ApiServerEndpoint":%q}`, endpoint),
		}

		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodGet {
			body, _ := io.ReadAll(r.Body)
			writes = append(writes, r.Method+" "+r.URL.Path)
			fmt.Fprintf(w, `{"Data":[%s]}`, body)
			return
		}
		switch {
		case strings.HasPrefix(r.URL.Path, api_v0.PathModuleApis):
			fmt.Fprint(w, `{"Data":[{"ID":7,"Name":"nuxt","ImageNamespace":"registry.example/repo"}]}`)
		case r.URL.Query().Get("name") != "":
			fmt.Fprintf(w, `{"Data":[%s]}`, rows[r.URL.Query().Get("name")])
		default:
			fmt.Fprintf(w, `{"Data":[%s]}`, root)
		}
	}))
	t.Cleanup(server.Close)

	return server, &writes
}

// TestModuleUpgradeRefusesANameThatIsNotAChild checks a module upgrade saves
// nothing when the child flag names the connected control plane itself, or one
// it does not manage.
func TestModuleUpgradeRefusesANameThatIsNotAChild(t *testing.T) {
	moduleUpgradeName, moduleUpgradeImageTag = "nuxt", "v0.3.0"
	t.Cleanup(func() { moduleUpgradeName, moduleUpgradeImageTag = "", "" })

	for _, name := range []string{"root", "stranger"} {
		t.Run(name, func(t *testing.T) {
			server, writes := moduleUpgradeServer(t)
			endpoint := strings.TrimPrefix(server.URL, "http://")

			err := upgradeModuleImage(server.Client(), endpoint, "", name)
			require.ErrorContains(t, err, name+" is not a child of the connected control plane root")
			require.Empty(t, *writes)

			// blue-green resolves its source with the same check
			_, err = runningControlPlane(server.Client(), endpoint, name)
			require.ErrorContains(t, err, "is not a child of the connected control plane")
		})
	}

	// the connected control plane and a real child are still upgraded
	for _, name := range []string{"", "team-a"} {
		t.Run("accepts "+name, func(t *testing.T) {
			server, writes := moduleUpgradeServer(t)
			endpoint := strings.TrimPrefix(server.URL, "http://")

			require.NoError(t, upgradeModuleImage(server.Client(), endpoint, "", name))
			require.Len(t, *writes, 2)
		})
	}
}
