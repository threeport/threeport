package machineworkload

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	logr "github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"

	wlstatus "github.com/threeport/threeport/internal/kubernetes-workload/status"
	"github.com/threeport/threeport/internal/machinetest"
	apiserver_lib "github.com/threeport/threeport/pkg/api-server/lib/v0"
	v0 "github.com/threeport/threeport/pkg/api/v0"
	controller "github.com/threeport/threeport/pkg/controller/v0"
	"github.com/threeport/threeport/pkg/encryption/v0"
	tp_errors "github.com/threeport/threeport/pkg/errors/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

// dialSSH opens an ssh.Client against addr with insecure host key
// verification (test only) and password auth. Local to the workload test
// package, since the runtime reconciler tests build their client through
// machine.GetClient, so this dialer is workload only and lives here
// rather than in the shared machinetest package.
func dialSSH(t *testing.T, addr, user, password string) *ssh.Client {
	t.Helper()
	cfg := &ssh.ClientConfig{
		User:            user,
		Auth:            []ssh.AuthMethod{ssh.Password(password)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         3 * time.Second,
	}
	client, err := ssh.Dial("tcp", addr, cfg)
	require.NoError(t, err)
	return client
}

// TestBuildScript covers the script-assembly behavior: set -e prefix, optional
// cd, export of KEY=VALUE entries with value quoting, and trailing newline
// when the user script doesn't end with one.
func TestBuildScript(t *testing.T) {
	cases := []struct {
		name       string
		script     string
		workingDir string
		env        []string
		wantHas    []string
		wantNotHas []string
	}{
		{
			name:    "minimal",
			script:  "echo hi",
			wantHas: []string{"set -e\n", "echo hi\n"},
		},
		{
			name:       "with working dir",
			script:     "ls\n",
			workingDir: "/var/log",
			wantHas:    []string{"cd '/var/log'\n", "ls\n"},
		},
		{
			name:    "exports env entries with value quoting",
			script:  "true",
			env:     []string{"KEY=plain", "QUOTED=a b c"},
			wantHas: []string{"export KEY='plain'\n", "export QUOTED='a b c'\n"},
		},
		{
			name:    "env with single quote in value is shell-safe",
			script:  "true",
			env:     []string{"K=val'ue"},
			wantHas: []string{`export K='val'\''ue'`},
		},
		{
			name:       "empty env entries are skipped",
			script:     "true",
			env:        []string{"", "OK=1"},
			wantHas:    []string{"export OK='1'\n"},
			wantNotHas: []string{"export =", "export ''"},
		},
		{
			name:    "env without = exports bare name",
			script:  "true",
			env:     []string{"NOEQUALS"},
			wantHas: []string{"export NOEQUALS\n"},
		},
		{
			name:    "appends trailing newline when script has none",
			script:  "echo done",
			wantHas: []string{"echo done\n"},
		},
		{
			name:       "preserves existing trailing newline without doubling",
			script:     "echo done\n",
			wantHas:    []string{"echo done\n"},
			wantNotHas: []string{"echo done\n\n"},
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := buildScript(c.script, c.workingDir, c.env)
			for _, want := range c.wantHas {
				assert.Contains(t, got, want, "buildScript output should contain %q", want)
			}
			for _, notWant := range c.wantNotHas {
				assert.NotContains(t, got, notWant, "buildScript output should NOT contain %q", notWant)
			}
		})
	}
}

// TestShellQuote covers single-quote wrapping and embedded-quote escaping.
func TestShellQuote(t *testing.T) {
	cases := map[string]string{
		"plain":      "'plain'",
		"":           "''",
		"a b c":      "'a b c'",
		"don't":      `'don'\''t'`,
		"''":         `''\'''\'''`,
		"$VAR `cmd`": "'$VAR `cmd`'",
	}
	for in, want := range cases {
		assert.Equal(t, want, shellQuote(in), "shellQuote(%q)", in)
	}
}

// TestTruncateMessage covers the under/over-threshold behavior and the
// truncation marker.
func TestTruncateMessage(t *testing.T) {
	short := strings.Repeat("a", 10)
	assert.Equal(t, short, truncateMessage(short), "short message should pass through unchanged")

	overLimit := strings.Repeat("b", maxEventMessageChars+50)
	got := truncateMessage(overLimit)
	assert.Less(t, len(got), len(overLimit), "overlong message should be shorter after truncation")
	assert.True(t, strings.HasSuffix(got, "...[truncated]"), "truncation marker should be appended")

	// boundary: exactly maxEventMessageChars stays untouched
	exact := strings.Repeat("c", maxEventMessageChars)
	assert.Equal(t, exact, truncateMessage(exact), "exactly-at-limit message should pass through unchanged")
}

// TestSanitizeScriptOutput covers ANSI escape stripping and carriage-return
// progress-redraw collapse.
func TestSanitizeScriptOutput(t *testing.T) {
	assert.Equal(t, "", sanitizeScriptOutput(""))

	withAnsi := "before \x1b[31mred text\x1b[0m after"
	assert.Equal(t, "before red text after", sanitizeScriptOutput(withAnsi))

	progressLine := "10%\r50%\r100% done\nnext line"
	got := sanitizeScriptOutput(progressLine)
	assert.Contains(t, got, "100% done", "the final state of a carriage-return-redrawn line should survive")
	assert.NotContains(t, got, "10%", "intermediate progress states should be collapsed")
	assert.NotContains(t, got, "50%", "intermediate progress states should be collapsed")
	assert.Contains(t, got, "next line")
}

// TestRunRemoteScript_ConnectionError covers the NewSession-failed branch
// using a closed SSH client.
func TestRunRemoteScript_ConnectionError(t *testing.T) {
	// stand up a server briefly, dial it, then close the connection to
	// force NewSession to fail
	signer := machinetest.NewSigner(t)
	addr, stop := machinetest.StartSSHServer(t, signer, "u", "p", machinetest.SSHOpts{ExitCode: 0})
	defer stop()

	client := dialSSH(t, addr, "u", "p")
	require.NoError(t, client.Close(), "manual close to invalidate the client before runRemoteScript")

	stdout, stderr, exitCode, timedOut, err := runRemoteScript(
		client,
		"true",
		"sh",
		"",
		nil,
		nil,
	)
	assert.Error(t, err, "runRemoteScript should surface the NewSession failure as a connection error")
	assert.Equal(t, -1, exitCode)
	assert.False(t, timedOut)
	assert.Empty(t, stdout)
	assert.Empty(t, stderr)
}

// TestRunRemoteScript_HappyPath confirms exit 0 returns no error and the
// expected exit code.
func TestRunRemoteScript_HappyPath(t *testing.T) {
	signer := machinetest.NewSigner(t)
	addr, stop := machinetest.StartSSHServer(t, signer, "u", "p", machinetest.SSHOpts{ExitCode: 0})
	defer stop()

	client := dialSSH(t, addr, "u", "p")
	defer client.Close()

	_, _, exitCode, timedOut, err := runRemoteScript(client, "echo ok\n", "sh", "", nil, nil)
	require.NoError(t, err, "happy-path script must return no transport error")
	assert.Equal(t, 0, exitCode)
	assert.False(t, timedOut)
}

// TestRunRemoteScript_ScriptFailed confirms a non-zero exit code is returned
// without a transport error.
func TestRunRemoteScript_ScriptFailed(t *testing.T) {
	signer := machinetest.NewSigner(t)
	addr, stop := machinetest.StartSSHServer(t, signer, "u", "p", machinetest.SSHOpts{ExitCode: 7})
	defer stop()

	client := dialSSH(t, addr, "u", "p")
	defer client.Close()

	_, _, exitCode, timedOut, err := runRemoteScript(client, "false\n", "sh", "", nil, nil)
	require.NoError(t, err, "non-zero exit is not a transport error")
	assert.Equal(t, 7, exitCode)
	assert.False(t, timedOut)
}

// TestRunRemoteScript_Timeout confirms a long-running script gets killed and
// timedOut is reported.
func TestRunRemoteScript_Timeout(t *testing.T) {
	signer := machinetest.NewSigner(t)
	addr, stop := machinetest.StartSSHServer(t, signer, "u", "p", machinetest.SSHOpts{HoldSession: 2 * time.Second})
	defer stop()

	client := dialSSH(t, addr, "u", "p")
	defer client.Close()

	one := 1
	start := time.Now()
	_, _, exitCode, timedOut, err := runRemoteScript(client, "sleep 30\n", "sh", "", nil, &one)
	elapsed := time.Since(start)

	assert.True(t, timedOut, "expected timedOut=true when session exceeds timeout")
	assert.Equal(t, -1, exitCode)
	assert.Less(t, elapsed, 5*time.Second, "runRemoteScript should return shortly after the 1s deadline, not wait the full 30s")
	// err is allowed to be nil or non-nil depending on whether the server
	// returned an exit status before being killed; the timedOut flag is the
	// authoritative signal here
	_ = err
}

// ===== reconciler-level tests =====

// fixture wires up an httptest API stub, in-process SSH server, MWD/MWI
// fixtures, and a Reconciler. The returned helpers let each test customize
// per-endpoint behavior and stop the SSH server when done.
type fixture struct {
	t         *testing.T
	api       *machinetest.APIStub
	recorder  *machinetest.FakeRecorder
	r         *controller.Reconciler
	mri       *v0.MachineRuntimeInstance
	mwd       *v0.MachineWorkloadDefinition
	mwi       *v0.MachineWorkloadInstance
	patches   [][]byte
	patchesMu sync.Mutex
	stopSSH   func()
}

// newFixture spins up the SSH server with opts and registers stub handlers
// for the three endpoints the reconciler hits: GET MWD, GET MRI, and
// PATCH MWI. Tests can mutate f.mwd/f.mri/f.mwi before invoking the
// reconciler to drive specific branches.
func newFixture(t *testing.T, opts machinetest.SSHOpts) *fixture {
	t.Helper()
	key := machinetest.NewEncryptionKey(t)
	signer := machinetest.NewSigner(t)
	addr, stopSSH := machinetest.StartSSHServer(t, signer, "u", "p", opts)

	mri := machinetest.MRIFromAddr(t, 100, "mri-fixture", addr, "u", "p", key)
	mwd := &v0.MachineWorkloadDefinition{
		Common:       v0.Common{ID: util.Ptr(uint(200))},
		Definition:   v0.Definition{Name: util.Ptr("mwd-fixture")},
		CreateScript: util.Ptr("echo create"),
		UpdateScript: util.Ptr("echo update"),
		DeleteScript: util.Ptr("echo delete"),
	}
	mwi := &v0.MachineWorkloadInstance{
		Common:                      v0.Common{ID: util.Ptr(uint(300))},
		Instance:                    v0.Instance{Name: util.Ptr("mwi-fixture")},
		MachineRuntimeInstanceID:    util.Ptr(uint(100)),
		MachineWorkloadDefinitionID: util.Ptr(uint(200)),
	}

	f := &fixture{
		t:        t,
		api:      machinetest.NewAPIStub(t),
		recorder: machinetest.NewFakeRecorder(),
		mri:      mri,
		mwd:      mwd,
		mwi:      mwi,
		stopSSH:  stopSSH,
	}
	t.Cleanup(stopSSH)

	// GET /v0/machine-workload-definitions/200
	f.api.Mux.HandleFunc(
		fmt.Sprintf("%s/%d", v0.PathMachineWorkloadDefinitions, *mwd.ID),
		func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, http.MethodGet, r.Method)
			machinetest.WriteResponse(t, w, http.StatusOK, []apiserver_lib.Object{*f.mwd})
		},
	)

	// GET /v0/machine-runtime-instances/100
	f.api.Mux.HandleFunc(
		fmt.Sprintf("%s/%d", v0.PathMachineRuntimeInstances, *mri.ID),
		func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, http.MethodGet, r.Method)
			machinetest.WriteResponse(t, w, http.StatusOK, []apiserver_lib.Object{*f.mri})
		},
	)

	// PATCH /v0/machine-workload-instances/300
	f.api.Mux.HandleFunc(
		fmt.Sprintf("%s/%d", v0.PathMachineWorkloadInstances, *mwi.ID),
		func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, http.MethodPatch, r.Method)
			body, _ := io.ReadAll(r.Body)
			f.patchesMu.Lock()
			f.patches = append(f.patches, body)
			f.patchesMu.Unlock()
			var updated v0.MachineWorkloadInstance
			require.NoError(t, json.Unmarshal(body, &updated))
			updated.ID = util.Ptr(uint(*f.mwi.ID))
			machinetest.WriteResponse(t, w, http.StatusOK, []apiserver_lib.Object{updated})
		},
	)

	f.r = &controller.Reconciler{
		APIClient:      f.api.Client,
		APIServer:      f.api.Addr,
		EncryptionKey:  key,
		EventsRecorder: f.recorder,
	}
	return f
}

// patchedStatuses returns the Status value of every PATCH body received, in
// order. Tests assert the final status the reconciler persisted.
func (f *fixture) patchedStatuses() []string {
	f.patchesMu.Lock()
	defer f.patchesMu.Unlock()
	out := make([]string, 0, len(f.patches))
	for _, body := range f.patches {
		var mwi v0.MachineWorkloadInstance
		require.NoError(f.t, json.Unmarshal(body, &mwi))
		if mwi.Status != nil {
			out = append(out, *mwi.Status)
		} else {
			out = append(out, "")
		}
	}
	return out
}

// patchedReconciled returns the Reconciled pointer sent in every PATCH body
// received, in order. Tests use it to assert the honesty invariant: a failed
// script must not flip Reconciled to true.
func (f *fixture) patchedReconciled() []*bool {
	f.patchesMu.Lock()
	defer f.patchesMu.Unlock()
	out := make([]*bool, 0, len(f.patches))
	for _, body := range f.patches {
		var mwi v0.MachineWorkloadInstance
		require.NoError(f.t, json.Unmarshal(body, &mwi))
		out = append(out, mwi.Reconciled)
	}
	return out
}

// TestMachineWorkloadInstanceCreated_HappyPath confirms the Created
// reconciler runs the create script, persists Reconciled=true with a
// Healthy status, and logs the successful completion. The wrapper's
// SuccessfulCreate event carries the outcome, so the reconciler emits
// no Normal event of its own.
func TestMachineWorkloadInstanceCreated_HappyPath(t *testing.T) {
	f := newFixture(t, machinetest.SSHOpts{ExitCode: 0})
	log := logr.Discard()

	// drive the Created reconciler with a script that exits zero
	result := v0MachineWorkloadInstanceCreated(f.r, f.mwi, &log)

	// success path returns (0, nil): no requeue and no error
	require.NoError(t, result.Err())
	assert.Equal(t, int64(0), result.Delay())

	// status persists as Healthy so consumers see the current state
	assert.Equal(t, []string{string(wlstatus.WorkloadInstanceStatusHealthy)}, f.patchedStatuses())

	// Reconciled flips to true only on the success path, keeping the
	// owner-wait chain honest
	reconciled := f.patchedReconciled()
	require.Len(t, reconciled, 1)
	require.NotNil(t, reconciled[0])
	assert.True(t, *reconciled[0], "successful create should mark Reconciled=true")

	// successful script emits no event; the wrapper's SuccessfulCreate
	// event carries the outcome and the log line covers the diagnostic
	// detail
	assert.Empty(t, f.recorder.GetReasons(), "successful script emits no event; the wrapper's SuccessfulCreate event carries the outcome and the log line covers the diagnostic detail")
}

// TestMachineWorkloadInstanceCreated_RuntimeNotReconciled covers the early
// requeue path when the MRI hasn't finished its own Created reconcile yet.
// No script runs, no PATCH happens.
func TestMachineWorkloadInstanceCreated_RuntimeNotReconciled(t *testing.T) {
	f := newFixture(t, machinetest.SSHOpts{ExitCode: 0})
	f.mri.Reconciled = util.Ptr(false)
	log := logr.Discard()

	result := v0MachineWorkloadInstanceCreated(f.r, f.mwi, &log)
	require.NoError(t, result.Err())
	assert.Equal(t, int64(30), result.Delay(), "should requeue after 30s while runtime is unreconciled")
	assert.Empty(t, f.patchedStatuses(), "should not have PATCHed any status")
	assert.Empty(t, f.recorder.GetReasons(), "should not have recorded any events")
}

// TestMachineWorkloadInstanceCreated_ScriptFails covers the non-zero exit
// path: status persisted as Unhealthy, the reconciler returns an
// ErrWithEvent whose Reason is ScriptFailed so the wrapper substitutes it
// for the generic FailedCreate row.
func TestMachineWorkloadInstanceCreated_ScriptFails(t *testing.T) {
	f := newFixture(t, machinetest.SSHOpts{ExitCode: 1})
	log := logr.Discard()

	// drive the Created reconciler with a script that exits non-zero
	result := v0MachineWorkloadInstanceCreated(f.r, f.mwi, &log)

	// reconciler surfaces the failure for retry
	require.Error(t, result.Err())
	assert.Equal(t, controller.KindRetry, result.Kind())

	// status persists as Unhealthy so consumers see the last-known state
	assert.Equal(t, []string{string(wlstatus.WorkloadInstanceStatusUnhealthy)}, f.patchedStatuses())

	// Reconciled stays unset so upstream owner-wait chains do not treat a
	// failed create as complete
	reconciled := f.patchedReconciled()
	require.Len(t, reconciled, 1)
	assert.False(t, *reconciled[0], "failed create must patch Reconciled=false")

	// error carries the specific-reason event the wrapper will substitute
	// for the generic FailedCreate row
	var errWithEvent *tp_errors.ErrWithEvent
	require.ErrorAs(t, result.Err(), &errWithEvent, "reconciler should return *tp_errors.ErrWithEvent so the wrapper can substitute the specific reason")
	require.NotNil(t, errWithEvent.Event.Reason)
	assert.Equal(t, "ScriptFailed", *errWithEvent.Event.Reason)

	// failure path defers emission to the wrapper, so the reconciler itself
	// records no events
	assert.Empty(t, f.recorder.GetReasons(), "failure path should not call RecordEvent directly; the wrapper substitutes the event")
}

// TestMachineWorkloadInstanceCreated_GetDefinitionFails covers the
// pre-script-failure branch where the MWD lookup itself fails: no SSH, no
// PATCH, no events.
func TestMachineWorkloadInstanceCreated_GetDefinitionFails(t *testing.T) {
	f := newFixture(t, machinetest.SSHOpts{ExitCode: 0})
	// override the MWD handler to return 500
	f.api.Mux.HandleFunc(
		fmt.Sprintf("%s/", v0.PathMachineWorkloadDefinitions),
		func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "boom", http.StatusInternalServerError)
		},
	)
	// point the MWI at an ID we haven't registered a handler for so the
	// catch-all 500 handler picks it up
	f.mwi.MachineWorkloadDefinitionID = util.Ptr(uint(999))
	log := logr.Discard()

	result := v0MachineWorkloadInstanceCreated(f.r, f.mwi, &log)
	require.Error(t, result.Err())
	assert.Equal(t, int64(0), result.Delay())
	assert.Empty(t, f.patchedStatuses())
	assert.Empty(t, f.recorder.GetReasons())
}

// TestMachineWorkloadInstanceUpdated_HappyPath confirms Updated runs the
// update script with healthy result, persists Reconciled=true with a
// Healthy status, and logs the successful completion. The wrapper's
// SuccessfulUpdate event carries the outcome, so the reconciler emits
// no Normal event of its own.
func TestMachineWorkloadInstanceUpdated_HappyPath(t *testing.T) {
	f := newFixture(t, machinetest.SSHOpts{ExitCode: 0})
	log := logr.Discard()

	// drive the Updated reconciler with a script that exits zero
	result := v0MachineWorkloadInstanceUpdated(f.r, f.mwi, &log)

	// success path returns (0, nil): no requeue and no error
	require.NoError(t, result.Err())
	assert.Equal(t, int64(0), result.Delay())

	// status persists as Healthy so consumers see the current state
	assert.Equal(t, []string{string(wlstatus.WorkloadInstanceStatusHealthy)}, f.patchedStatuses())

	// Reconciled flips to true only on the success path, keeping the
	// owner-wait chain honest
	reconciled := f.patchedReconciled()
	require.Len(t, reconciled, 1)
	require.NotNil(t, reconciled[0])
	assert.True(t, *reconciled[0], "successful update should mark Reconciled=true")

	// successful script emits no event; the wrapper's SuccessfulUpdate
	// event carries the outcome and the log line covers the diagnostic
	// detail
	assert.Empty(t, f.recorder.GetReasons(), "successful script emits no event; the wrapper's SuccessfulUpdate event carries the outcome and the log line covers the diagnostic detail")
}

// TestMachineWorkloadInstanceUpdated_ScriptFails covers the non-zero exit
// path for update: status persisted as Unhealthy, Reconciled left unset so
// the owner-wait chain holds Provisioning, the reconciler returns an
// ErrWithEvent whose Reason is ScriptFailed so the wrapper substitutes it
// for the generic FailedUpdate row.
func TestMachineWorkloadInstanceUpdated_ScriptFails(t *testing.T) {
	f := newFixture(t, machinetest.SSHOpts{ExitCode: 1})
	log := logr.Discard()

	// drive the Updated reconciler with a script that exits non-zero
	result := v0MachineWorkloadInstanceUpdated(f.r, f.mwi, &log)

	// reconciler surfaces the failure for retry
	require.Error(t, result.Err())
	assert.Equal(t, controller.KindRetry, result.Kind())

	// status persists as Unhealthy so consumers see the last-known state
	assert.Equal(t, []string{string(wlstatus.WorkloadInstanceStatusUnhealthy)}, f.patchedStatuses())

	// Reconciled stays unset so upstream owner-wait chains do not treat a
	// failed update as complete
	reconciled := f.patchedReconciled()
	require.Len(t, reconciled, 1)
	assert.False(t, *reconciled[0], "failed update must patch Reconciled=false")

	// error carries the specific-reason event the wrapper will substitute
	// for the generic FailedUpdate row
	var errWithEvent *tp_errors.ErrWithEvent
	require.ErrorAs(t, result.Err(), &errWithEvent, "reconciler should return *tp_errors.ErrWithEvent so the wrapper can substitute the specific reason")
	require.NotNil(t, errWithEvent.Event.Reason)
	assert.Equal(t, "ScriptFailed", *errWithEvent.Event.Reason)

	// failure path defers emission to the wrapper, so the reconciler itself
	// records no events
	assert.Empty(t, f.recorder.GetReasons(), "failure path should not call RecordEvent directly; the wrapper substitutes the event")
}

// TestMachineWorkloadInstanceUpdated_NoUpdateScript covers the early-return
// path when the definition has no UpdateScript: returns (0, nil), no SSH,
// no PATCH, no events.
func TestMachineWorkloadInstanceUpdated_NoUpdateScript(t *testing.T) {
	f := newFixture(t, machinetest.SSHOpts{ExitCode: 0})
	f.mwd.UpdateScript = nil
	log := logr.Discard()

	result := v0MachineWorkloadInstanceUpdated(f.r, f.mwi, &log)
	require.NoError(t, result.Err())
	assert.Equal(t, int64(0), result.Delay())
	assert.Empty(t, f.patchedStatuses())
	assert.Empty(t, f.recorder.GetReasons())
}

// TestMachineWorkloadInstanceDeleted_HappyPath confirms Deleted runs the
// delete script and returns (0, nil), logging the successful completion.
// Deleted does not PATCH the MWI (the generated reconciler removes the
// row); the wrapper's SuccessfulDelete event carries the outcome, so the
// reconciler emits no Normal event of its own.
func TestMachineWorkloadInstanceDeleted_HappyPath(t *testing.T) {
	f := newFixture(t, machinetest.SSHOpts{ExitCode: 0})
	log := logr.Discard()

	// drive the Deleted reconciler with a script that exits zero
	result := v0MachineWorkloadInstanceDeleted(f.r, f.mwi, &log)

	// success path returns (0, nil): no requeue and no error
	require.NoError(t, result.Err())
	assert.Equal(t, int64(0), result.Delay())

	// Deleted does not PATCH the MWI; the generated reconciler removes
	// the row
	assert.Empty(t, f.patchedStatuses(), "Deleted should not PATCH the MWI; the generated reconciler handles removal")

	// successful script emits no event; the wrapper's SuccessfulDelete
	// event carries the outcome and the log line covers the diagnostic
	// detail
	assert.Empty(t, f.recorder.GetReasons(), "successful script emits no event; the wrapper's SuccessfulDelete event carries the outcome and the log line covers the diagnostic detail")
}

// TestMachineWorkloadInstanceDeleted_ScriptFails covers the non-zero exit
// path for delete: the reconciler returns an ErrWithEvent whose Reason is
// ScriptFailed so the wrapper substitutes it for the generic FailedDelete
// row.
func TestMachineWorkloadInstanceDeleted_ScriptFails(t *testing.T) {
	f := newFixture(t, machinetest.SSHOpts{ExitCode: 1})
	log := logr.Discard()

	// drive the Deleted reconciler with a script that exits non-zero
	result := v0MachineWorkloadInstanceDeleted(f.r, f.mwi, &log)

	// reconciler surfaces the failure for retry
	require.Error(t, result.Err())
	assert.Equal(t, controller.KindRetry, result.Kind())

	// error carries the specific-reason event the wrapper will substitute
	// for the generic FailedDelete row
	var errWithEvent *tp_errors.ErrWithEvent
	require.ErrorAs(t, result.Err(), &errWithEvent, "reconciler should return *tp_errors.ErrWithEvent so the wrapper can substitute the specific reason")
	require.NotNil(t, errWithEvent.Event.Reason)
	assert.Equal(t, "ScriptFailed", *errWithEvent.Event.Reason)

	// failure path defers emission to the wrapper, so the reconciler itself
	// records no events
	assert.Empty(t, f.recorder.GetReasons(), "failure path should not call RecordEvent directly; the wrapper substitutes the event")
}

// TestMachineWorkloadInstanceDeleted_ScriptFailsPastGracePeriod covers the
// reachable-but-failing grace cap: the host is reachable, the delete script
// keeps failing, and deletion was scheduled longer ago than the grace period.
// The handler confirms the deletion anyway - returns (0, nil) so a delete
// script that can never succeed does not strand the upstream machine - and
// records a DeleteScriptFailedGraceExceeded warning.
func TestMachineWorkloadInstanceDeleted_ScriptFailsPastGracePeriod(t *testing.T) {
	// reachable host whose delete script exits non-zero
	f := newFixture(t, machinetest.SSHOpts{ExitCode: 1})
	// schedule deletion far enough in the past to exceed the grace period
	f.mwi.DeletionScheduled = util.Ptr(time.Now().Add(-2 * unreachableDeleteGracePeriod))
	log := logr.Discard()

	result := v0MachineWorkloadInstanceDeleted(f.r, f.mwi, &log)
	// past the grace period the failing delete confirms rather than requeues
	require.NoError(t, result.Err())
	assert.Equal(t, int64(0), result.Delay())
	// the script ran and failed before the grace cap fired, so both reasons land
	assert.Equal(t, []string{"ScriptFailed", "DeleteScriptFailedGraceExceeded"}, f.recorder.GetReasons())
}

// TestSshDialFailed covers TCP-level connect failures versus auth and
// decrypt errors that must not trip the unreachable grace path.
func TestSshDialFailed(t *testing.T) {
	refused := &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
	timeout := &net.OpError{Op: "dial", Net: "tcp", Err: timeoutErr{}}
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil", err: nil, want: false},
		{name: "decrypt", err: errors.New("failed to decrypt ssh password"), want: false},
		{name: "auth", err: fmt.Errorf("failed to dial ssh 127.0.0.1:22: %w", errors.New("unable to authenticate")), want: false},
		{name: "host key", err: fmt.Errorf("failed to dial ssh 127.0.0.1:22: %w", errors.New("host key mismatch")), want: false},
		{name: "refused", err: fmt.Errorf("failed to dial ssh 127.0.0.1:22: %w", refused), want: true},
		{name: "timeout", err: fmt.Errorf("failed to dial ssh 192.0.2.1:22: %w", timeout), want: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assert.Equal(t, c.want, sshDialFailed(c.err))
		})
	}
}

// timeoutErr is a net.Error that reports Timeout.
type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

// TestMachineWorkloadInstanceDeleted_AuthFailPastGracePeriod covers a
// reachable host with a wrong password after the grace period: sshDialFailed
// is false, so delete does not confirm.
func TestMachineWorkloadInstanceDeleted_AuthFailPastGracePeriod(t *testing.T) {
	f := newFixture(t, machinetest.SSHOpts{ExitCode: 0})
	wrong, err := encryption.Encrypt(f.r.EncryptionKey, "wrong")
	require.NoError(t, err)
	f.mri.SSHPassword = util.Ptr(wrong)
	f.mwi.DeletionScheduled = util.Ptr(time.Now().Add(-2 * unreachableDeleteGracePeriod))
	log := logr.Discard()

	result := v0MachineWorkloadInstanceDeleted(f.r, f.mwi, &log)
	require.Error(t, result.Err())
	assert.Equal(t, controller.KindRetry, result.Kind())
	assert.NotContains(t, f.recorder.GetReasons(), "DeleteScriptSkipped")
}

// TestMachineWorkloadInstanceDeleted_EventRecordFailsPastGrace covers a
// RecordEvent failure after grace: the handler still returns (0, nil) so
// a failed event write cannot pin the delete.
func TestMachineWorkloadInstanceDeleted_EventRecordFailsPastGrace(t *testing.T) {
	f := newFixture(t, machinetest.SSHOpts{ExitCode: 1})
	f.recorder.RecordErr = errors.New("nats down")
	f.mwi.DeletionScheduled = util.Ptr(time.Now().Add(-2 * unreachableDeleteGracePeriod))
	log := logr.Discard()

	result := v0MachineWorkloadInstanceDeleted(f.r, f.mwi, &log)
	require.NoError(t, result.Err())
	assert.Equal(t, int64(0), result.Delay())
}

// patchedDigests returns the UpdateScriptDigest sent in every PATCH body
// received, in order.
func (f *fixture) patchedDigests() []*string {
	f.patchesMu.Lock()
	defer f.patchesMu.Unlock()
	out := make([]*string, 0, len(f.patches))
	for _, body := range f.patches {
		var mwi v0.MachineWorkloadInstance
		require.NoError(f.t, json.Unmarshal(body, &mwi))
		out = append(out, mwi.UpdateScriptDigest)
	}
	return out
}

// The update script is operator-authored code run against a live machine, and
// Threeport cannot tell whether running it twice is safe. These cover when it
// runs and when it does not.

// TestMachineWorkloadInstanceUpdated_RecordsWhatItRanWith covers the first run:
// the script runs and the inputs it ran with are recorded, so a later
// invocation has something to compare against.
func TestMachineWorkloadInstanceUpdated_RecordsWhatItRanWith(t *testing.T) {
	f := newFixture(t, machinetest.SSHOpts{ExitCode: 0})
	log := logr.Discard()

	result := v0MachineWorkloadInstanceUpdated(f.r, f.mwi, &log)
	require.NoError(t, result.Err())

	digests := f.patchedDigests()
	require.Len(t, digests, 1)
	require.NotNil(t, digests[0], "a successful run must record what it ran with")
	assert.Equal(t, f.digest(), *digests[0])
}

// TestMachineWorkloadInstanceUpdated_SameInputsDoNotRerun is the case this
// change exists for: a resync against an instance whose inputs have not moved
// must not re-execute the operator's script on the machine.
func TestMachineWorkloadInstanceUpdated_SameInputsDoNotRerun(t *testing.T) {
	f := newFixture(t, machinetest.SSHOpts{ExitCode: 0})
	log := logr.Discard()

	// the instance carries the digest of the inputs it last ran with
	f.mwi.UpdateScriptDigest = util.Ptr(f.digest())

	result := v0MachineWorkloadInstanceUpdated(f.r, f.mwi, &log)
	require.NoError(t, result.Err())
	assert.Equal(t, int64(0), result.Delay())

	// nothing was written, because nothing was run
	assert.Empty(t, f.patchedStatuses(), "an unchanged instance should not be patched")
}

// a changed environment is a real change to what the script does, so it runs
func TestMachineWorkloadInstanceUpdated_ChangedEnvReruns(t *testing.T) {
	f := newFixture(t, machinetest.SSHOpts{ExitCode: 0})
	log := logr.Discard()

	f.mwi.UpdateScriptDigest = util.Ptr(f.digest())
	f.mwi.Env = f.encryptedEnv("MODE=maintenance")

	result := v0MachineWorkloadInstanceUpdated(f.r, f.mwi, &log)
	require.NoError(t, result.Err())

	assert.Equal(t, []string{string(wlstatus.WorkloadInstanceStatusHealthy)}, f.patchedStatuses())
}

// so is a changed script
func TestMachineWorkloadInstanceUpdated_ChangedScriptReruns(t *testing.T) {
	f := newFixture(t, machinetest.SSHOpts{ExitCode: 0})
	log := logr.Discard()

	f.mwi.UpdateScriptDigest = util.Ptr(f.digest())
	f.mwd.UpdateScript = util.Ptr("echo something else")

	result := v0MachineWorkloadInstanceUpdated(f.r, f.mwi, &log)
	require.NoError(t, result.Err())

	assert.Equal(t, []string{string(wlstatus.WorkloadInstanceStatusHealthy)}, f.patchedStatuses())
}

// a failed run must not be recorded as done, or the retry would be skipped and
// the machine left in whatever state the failure put it
func TestMachineWorkloadInstanceUpdated_FailedRunRecordsNothing(t *testing.T) {
	f := newFixture(t, machinetest.SSHOpts{ExitCode: 1})
	log := logr.Discard()

	result := v0MachineWorkloadInstanceUpdated(f.r, f.mwi, &log)
	require.Error(t, result.Err())

	digests := f.patchedDigests()
	require.Len(t, digests, 1)
	assert.Nil(t, digests[0], "a failed run must not record its inputs as applied")
}

// TestUpdateScriptDigest covers what counts as a change to the script's inputs.
func TestUpdateScriptDigest(t *testing.T) {
	f := newFixture(t, machinetest.SSHOpts{ExitCode: 0})

	digest := func(script string, env ...string) string {
		mwd := &v0.MachineWorkloadDefinition{UpdateScript: util.Ptr(script)}
		mwi := &v0.MachineWorkloadInstance{}
		if len(env) > 0 {
			mwi.Env = f.encryptedEnv(env...)
		}
		value, err := updateScriptDigest(f.r, mwd, mwi)
		require.NoError(t, err)
		return value
	}

	t.Run("the same inputs give the same digest", func(t *testing.T) {
		assert.Equal(t, digest("echo hi", "A=1", "B=2"), digest("echo hi", "A=1", "B=2"))
	})

	// the order entries arrive in says nothing about what the script sees
	t.Run("environment order does not matter", func(t *testing.T) {
		assert.Equal(t, digest("echo hi", "A=1", "B=2"), digest("echo hi", "B=2", "A=1"))
	})

	t.Run("a changed script changes the digest", func(t *testing.T) {
		assert.NotEqual(t, digest("echo hi", "A=1"), digest("echo bye", "A=1"))
	})

	t.Run("a changed environment changes the digest", func(t *testing.T) {
		assert.NotEqual(t, digest("echo hi", "A=1"), digest("echo hi", "A=2"))
	})

	// without a separator, text moved from the script into the environment
	// would leave the digest unchanged
	t.Run("text moved between script and environment changes the digest", func(t *testing.T) {
		assert.NotEqual(t, digest("echo hiA=1"), digest("echo hi", "A=1"))
	})

	// the stored environment is encrypted, and encrypting the same values twice
	// does not give the same bytes - digesting those would report a change
	// whenever the instance was written
	t.Run("re-encrypting the same environment keeps the digest", func(t *testing.T) {
		mwd := &v0.MachineWorkloadDefinition{UpdateScript: util.Ptr("echo hi")}
		first := &v0.MachineWorkloadInstance{Env: f.encryptedEnv("A=1")}
		second := &v0.MachineWorkloadInstance{Env: f.encryptedEnv("A=1")}

		firstDigest, err := updateScriptDigest(f.r, mwd, first)
		require.NoError(t, err)
		secondDigest, err := updateScriptDigest(f.r, mwd, second)
		require.NoError(t, err)

		assert.Equal(t, firstDigest, secondDigest)
	})
}

// encryptedEnv returns env entries stored the way the API stores them, with the
// value of each KEY=VALUE encrypted under the reconciler's key.
func (f *fixture) encryptedEnv(entries ...string) *[]string {
	f.t.Helper()
	encrypted := make([]string, 0, len(entries))
	for _, entry := range entries {
		key, value, ok := strings.Cut(entry, "=")
		require.True(f.t, ok, "%q is not in KEY=VALUE format", entry)
		ciphertext, err := encryption.Encrypt(f.r.EncryptionKey, value)
		require.NoError(f.t, err)
		encrypted = append(encrypted, key+"="+ciphertext)
	}

	return &encrypted
}

// digest returns the digest of the fixture's current definition and instance.
func (f *fixture) digest() string {
	f.t.Helper()
	value, err := updateScriptDigest(f.r, f.mwd, f.mwi)
	require.NoError(f.t, err)

	return value
}

// TestMachineWorkloadInstanceUpdated_MovedRuntimeReruns covers an instance
// pointed at a different machine. The script and its environment are unchanged,
// but the new machine has never run it, so skipping would leave that machine
// without the workload the instance says is on it.
func TestMachineWorkloadInstanceUpdated_MovedRuntimeReruns(t *testing.T) {
	f := newFixture(t, machinetest.SSHOpts{ExitCode: 0})
	log := logr.Discard()

	// the digest of where it is now, before the move
	f.mwi.UpdateScriptDigest = util.Ptr(f.digest())

	// serve the machine it moves to, so the move is reached rather than failing
	// on a lookup before the decision this covers
	movedTo := *f.mri.ID + 1
	f.api.Mux.HandleFunc(
		fmt.Sprintf("%s/%d", v0.PathMachineRuntimeInstances, movedTo),
		func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, http.MethodGet, r.Method)
			moved := *f.mri
			moved.ID = util.Ptr(movedTo)
			machinetest.WriteResponse(t, w, http.StatusOK, []apiserver_lib.Object{moved})
		},
	)
	f.mwi.MachineRuntimeInstanceID = util.Ptr(movedTo)

	result := v0MachineWorkloadInstanceUpdated(f.r, f.mwi, &log)
	require.NoError(t, result.Err())

	// the script ran on the machine it moved to
	assert.Equal(t, []string{string(wlstatus.WorkloadInstanceStatusHealthy)}, f.patchedStatuses())
}

// TestUpdateScriptDigest_ShellDefaultIsCanonical covers the difference between
// leaving the shell unset and setting it to the default it resolves to. Both run
// the same command, so re-running operator-authored code over that is exactly
// what this digest is here to avoid.
func TestUpdateScriptDigest_ShellDefaultIsCanonical(t *testing.T) {
	f := newFixture(t, machinetest.SSHOpts{ExitCode: 0})

	unset := &v0.MachineWorkloadDefinition{UpdateScript: util.Ptr("echo hi")}
	explicit := &v0.MachineWorkloadDefinition{
		UpdateScript: util.Ptr("echo hi"),
		Shell:        util.Ptr(defaultShell),
	}
	mwi := &v0.MachineWorkloadInstance{}

	unsetDigest, err := updateScriptDigest(f.r, unset, mwi)
	require.NoError(t, err)
	explicitDigest, err := updateScriptDigest(f.r, explicit, mwi)
	require.NoError(t, err)

	assert.Equal(t, unsetDigest, explicitDigest)
}

// a different shell is a different command, so it is a real change
func TestUpdateScriptDigest_AnotherShellChangesTheDigest(t *testing.T) {
	f := newFixture(t, machinetest.SSHOpts{ExitCode: 0})

	bash := &v0.MachineWorkloadDefinition{UpdateScript: util.Ptr("echo hi")}
	sh := &v0.MachineWorkloadDefinition{
		UpdateScript: util.Ptr("echo hi"),
		Shell:        util.Ptr("/bin/sh"),
	}
	mwi := &v0.MachineWorkloadInstance{}

	bashDigest, err := updateScriptDigest(f.r, bash, mwi)
	require.NoError(t, err)
	shDigest, err := updateScriptDigest(f.r, sh, mwi)
	require.NoError(t, err)

	assert.NotEqual(t, bashDigest, shDigest)
}

// the machine is part of what the script runs against
func TestUpdateScriptDigest_AnotherRuntimeChangesTheDigest(t *testing.T) {
	f := newFixture(t, machinetest.SSHOpts{ExitCode: 0})

	mwd := &v0.MachineWorkloadDefinition{UpdateScript: util.Ptr("echo hi")}
	here := &v0.MachineWorkloadInstance{MachineRuntimeInstanceID: util.Ptr(uint(100))}
	there := &v0.MachineWorkloadInstance{MachineRuntimeInstanceID: util.Ptr(uint(101))}

	hereDigest, err := updateScriptDigest(f.r, mwd, here)
	require.NoError(t, err)
	thereDigest, err := updateScriptDigest(f.r, mwd, there)
	require.NoError(t, err)

	assert.NotEqual(t, hereDigest, thereDigest)
}
