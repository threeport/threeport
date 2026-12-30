package v0

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubetesting "k8s.io/client-go/testing"

	v0 "github.com/threeport/threeport/pkg/api/v0"
	"github.com/threeport/threeport/pkg/encryption/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

// stagedInstall is an install of the example module on a fake control plane.
type stagedInstall struct {
	t          *testing.T
	kubeClient *dynamicfake.FakeDynamicClient
	// tag is the image tag the module installs
	tag string
	// inputsID is the ID of the config the stored request staged, or empty
	inputsID string
	// request is the install request the control plane instance stores
	request string
	// attempts counts the IDs handed out
	attempts int
}

// exampleModule returns the example module at a tag.
func exampleModule(tag string) *v0.ModuleApi {
	return &v0.ModuleApi{
		Name:           util.Ptr("example.com/example-module-api"),
		ImageNamespace: util.Ptr("registry.example"),
		ImageTag:       util.Ptr(tag),
	}
}

func newStagedInstall(t *testing.T, tag string) *stagedInstall {
	t.Helper()

	keySecret := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata": map[string]interface{}{
			"name":      EncryptionKeySecret,
			"namespace": installControlPlaneNamespace,
		},
		"data": map[string]interface{}{
			encryption.KeyEnvVar: base64.StdEncoding.EncodeToString([]byte("example-key")),
		},
	}}

	return &stagedInstall{
		t:          t,
		kubeClient: dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), keySecret),
		tag:        tag,
		request:    ModuleInstallRequest(exampleModule(tag)),
	}
}

// nextID returns an ID no earlier attempt of this install used.
func (s *stagedInstall) nextID() string {
	s.attempts++

	return fmt.Sprintf("attempt-%d", s.attempts)
}

// stage stages the install config of a new attempt and makes the stored request
// the one that attempt recorded, the way a delegated install does.
func (s *stagedInstall) stage(region string) {
	s.t.Helper()

	s.inputsID = s.nextID()
	s.request = ModuleInstallRequestWithInputs(exampleModule(s.tag), "", s.inputsID)
	require.NoError(s.t, StageModuleInstallInputs(
		s.kubeClient, inputsSecretMapper(), installControlPlaneNamespace, "example", s.inputsID, &widgetInputs{Region: region},
	))
}

// stageUnrecorded stages the install config of an attempt whose request was never
// recorded, because it was refused, or the CLI was interrupted or couldn't reach
// the API.  The stored request doesn't change, and it returns the attempt's ID.
func (s *stagedInstall) stageUnrecorded(region string) string {
	s.t.Helper()

	id := s.nextID()
	require.NoError(s.t, StageModuleInstallInputs(
		s.kubeClient, inputsSecretMapper(), installControlPlaneNamespace, "example", id, &widgetInputs{Region: region},
	))

	return id
}

// stagedName returns the name of the Secret the stored request's config is in.
func (s *stagedInstall) stagedName() string {
	return ModuleInstallInputsSecretName("example", installControlPlaneNamespace, s.inputsID)
}

// store writes the install config the module last installed with.
func (s *stagedInstall) store(region string) {
	s.t.Helper()

	require.NoError(s.t, StoreModuleInstallInputs(
		s.kubeClient, inputsSecretMapper(), installControlPlaneNamespace, "example", &widgetInputs{Region: region},
	))
}

// run drives the controller once for the stored request.
func (s *stagedInstall) run() (bool, error) {
	s.t.Helper()

	mapper := WorkloadRESTMapper()
	name := installControlPlaneNamespace
	namespace := installControlPlaneNamespace
	endpoint := "https://api.example"

	return InstallRequestedModule(
		s.kubeClient,
		&mapper,
		&v0.ControlPlaneInstance{
			Name:              &name,
			Namespace:         &namespace,
			ApiServerEndpoint: &endpoint,
			ModuleInstall:     &s.request,
		},
		NewInstaller(Namespace(namespace)),
	)
}

// installJob returns the job the controller created.
func (s *stagedInstall) installJob() *unstructured.Unstructured {
	s.t.Helper()

	job, err := s.kubeClient.Resource(schema.GroupVersionResource{Group: "batch", Version: "v1", Resource: "jobs"}).
		Namespace(installControlPlaneNamespace).Get(context.Background(), installJobName, metav1.GetOptions{})
	require.NoError(s.t, err)

	return job
}

// mountedInputs returns the name of the Secret the job mounts as the install
// config, or an empty string when it mounts none.
func (s *stagedInstall) mountedInputs() string {
	s.t.Helper()

	job := s.installJob()
	volumes, _, err := unstructured.NestedSlice(job.Object, "spec", "template", "spec", "volumes")
	require.NoError(s.t, err)
	for _, raw := range volumes {
		volume := raw.(map[string]interface{})
		if volume["name"] == "install-config" {
			return volume["secret"].(map[string]interface{})["secretName"].(string)
		}
	}
	assert.NotContains(s.t, installContainerArgs(s.t, job), "--install-config", "a job with no install config volume must not name one")

	return ""
}

// TestInstallJobMountsTheConfigItsRequestStaged covers the order the job looks in:
// the config its own request staged, then the config the module last installed
// with, and then none, which is a job as it was before install configs.
func TestInstallJobMountsTheConfigItsRequestStaged(t *testing.T) {
	t.Run("the request's own config wins over the stored one", func(t *testing.T) {
		s := newStagedInstall(t, "abc")
		s.store("stored")
		s.stage("staged")

		_, err := s.run()
		require.NoError(t, err)

		assert.Equal(t, s.stagedName(), s.mountedInputs())
	})

	t.Run("a request with none starts from the stored one", func(t *testing.T) {
		s := newStagedInstall(t, "abc")
		s.store("stored")

		_, err := s.run()
		require.NoError(t, err)

		assert.Equal(t, ModuleInputsSecretName("example"), s.mountedInputs())
	})

	t.Run("a module with neither gets a job without one", func(t *testing.T) {
		s := newStagedInstall(t, "abc")

		_, err := s.run()
		require.NoError(t, err)

		assert.Empty(t, s.mountedInputs())
	})
}

// TestInstallJobNeverMountsAnotherAttemptsConfig covers install attempts whose
// request the API never recorded: one it refused because another request held
// the row, and one the CLI staged a config for and then couldn't record, because
// it was interrupted or the update didn't reach the server.  The attempts name
// the same module and image as the request that is recorded, or another image.
// The recorded request's job must not mount their settings or token, whether or
// not the request staged a config of its own.
func TestInstallJobNeverMountsAnotherAttemptsConfig(t *testing.T) {
	t.Run("the recorded request staged its own", func(t *testing.T) {
		s := newStagedInstall(t, "abc")
		s.stageUnrecorded("refused-token")
		s.stage("accepted-token")
		s.stageUnrecorded("failed-token")

		_, err := s.run()
		require.NoError(t, err)

		assert.Equal(t, s.stagedName(), s.mountedInputs())
	})

	t.Run("the recorded request staged none, and an earlier attempt for the same image left one", func(t *testing.T) {
		s := newStagedInstall(t, "abc")
		s.store("stored")
		s.stageUnrecorded("failed-token")

		_, err := s.run()
		require.NoError(t, err)

		assert.Equal(t, ModuleInputsSecretName("example"), s.mountedInputs(), "the failed command's config was mounted")
	})

	t.Run("the recorded request staged none, and no stored config exists", func(t *testing.T) {
		s := newStagedInstall(t, "abc")
		s.stageUnrecorded("failed-token")

		_, err := s.run()
		require.NoError(t, err)

		assert.Empty(t, s.mountedInputs(), "the failed command's config was mounted")
	})
}

// TestTheStagedConfigGoesWhenTheRequestEnds covers the Secret a request staged:
// the job's retries keep using it, it is removed when the install succeeds or
// the controller gives up, and the module's stored config stays either way.
func TestTheStagedConfigGoesWhenTheRequestEnds(t *testing.T) {
	jobs := func(s *stagedInstall) dynamicJobs { return dynamicJobs{s} }
	exists := func(s *stagedInstall, name string) bool {
		return resourceExists(t, s.kubeClient, secretsResource, installControlPlaneNamespace, name)
	}

	t.Run("a failed attempt keeps it for the retry", func(t *testing.T) {
		s := newStagedInstall(t, "abc")
		s.stage("staged")
		_, err := s.run()
		require.NoError(t, err)

		jobs(s).setFailed()
		_, err = s.run()
		require.NoError(t, err)

		assert.True(t, exists(s, s.stagedName()), "the retry needs the config")
		assert.Equal(t, s.stagedName(), s.mountedInputs(), "the retry mounts it")
	})

	t.Run("success removes it and keeps the stored config", func(t *testing.T) {
		s := newStagedInstall(t, "abc")
		s.store("stored")
		s.stage("staged")
		_, err := s.run()
		require.NoError(t, err)

		jobs(s).setSucceeded()
		finished, err := s.run()
		require.NoError(t, err)
		require.True(t, finished)

		assert.False(t, exists(s, s.stagedName()), "the staged config was kept")
		assert.True(t, exists(s, ModuleInputsSecretName("example")), "the stored config must stay")
	})

	t.Run("giving up removes it and keeps the stored config", func(t *testing.T) {
		s := newStagedInstall(t, "abc")
		s.store("stored")
		s.stage("staged")
		_, err := s.run()
		require.NoError(t, err)
		for i := 0; i < moduleInstallMaxAttempts-1; i++ {
			jobs(s).setFailed()
			_, err = s.run()
			require.NoError(t, err)
		}

		jobs(s).setFailed()
		_, err = s.run()
		require.ErrorIs(t, err, ErrModuleInstallFailed)

		assert.False(t, exists(s, s.stagedName()), "the staged config was kept")
		assert.True(t, exists(s, ModuleInputsSecretName("example")), "the stored config must stay")
	})

	t.Run("another attempt's staged config is left alone", func(t *testing.T) {
		s := newStagedInstall(t, "abc")
		other := s.stageUnrecorded("other")
		s.stage("staged")
		_, err := s.run()
		require.NoError(t, err)

		jobs(s).setSucceeded()
		_, err = s.run()
		require.NoError(t, err)

		assert.True(t, exists(s, ModuleInstallInputsSecretName("example", installControlPlaneNamespace, other)))
	})
}

// dynamicJobs sets the status of the example install job.
type dynamicJobs struct{ s *stagedInstall }

func (d dynamicJobs) update(set func(job *unstructured.Unstructured)) {
	d.s.t.Helper()

	jobs := d.s.kubeClient.Resource(schema.GroupVersionResource{Group: "batch", Version: "v1", Resource: "jobs"}).
		Namespace(installControlPlaneNamespace)
	job := d.s.installJob()
	set(job)
	_, err := jobs.Update(context.Background(), job, metav1.UpdateOptions{})
	require.NoError(d.s.t, err)
}

func (d dynamicJobs) setFailed() {
	d.update(func(job *unstructured.Unstructured) {
		require.NoError(d.s.t, unstructured.SetNestedSlice(job.Object, failedConditions(), "status", "conditions"))
	})
}

func (d dynamicJobs) setSucceeded() {
	d.update(func(job *unstructured.Unstructured) {
		require.NoError(d.s.t, unstructured.SetNestedField(job.Object, int64(1), "status", "succeeded"))
	})
}

// repair runs the install job the way the repair of a module's missing API
// deployment does: with the module's record, and no install request stored.
func (s *stagedInstall) repair() {
	s.t.Helper()

	mapper := WorkloadRESTMapper()
	name := installControlPlaneNamespace
	namespace := installControlPlaneNamespace
	endpoint := "https://api.example"
	module := &v0.ModuleApi{
		Name:           util.Ptr("example.com/example-module-api"),
		ImageNamespace: util.Ptr("registry.example"),
		ImageTag:       util.Ptr(s.tag),
	}

	finished, err := EnsureModuleInstallJob(
		s.kubeClient,
		&mapper,
		&v0.ControlPlaneInstance{Name: &name, Namespace: &namespace, ApiServerEndpoint: &endpoint},
		NewInstaller(Namespace(namespace)),
		module,
		"",
	)
	require.NoError(s.t, err)
	require.False(s.t, finished)
}

// jobAnnotation returns one annotation of the install job.
func (s *stagedInstall) jobAnnotation(key string) string {
	s.t.Helper()

	return s.installJob().GetAnnotations()[key]
}

// TestARepairJobDoesNotCompleteARequestWithNewInputs covers a repair that
// installed a module's image and left its succeeded job behind, and a later
// request for the same image that carries a config of its own.  The repair job
// ran other inputs, so its success must not finish the request: the job is
// replaced and runs with the staged config, which stays until that job succeeds.
func TestARepairJobDoesNotCompleteARequestWithNewInputs(t *testing.T) {
	s := newStagedInstall(t, "abc")
	exists := func() bool {
		return resourceExists(t, s.kubeClient, secretsResource, installControlPlaneNamespace, s.stagedName())
	}

	// the repair job ran with no config and succeeded, and nothing removed it
	s.repair()
	require.Empty(t, s.mountedInputs())
	require.Empty(t, s.jobAnnotation(moduleInstallInputsAnnotation))
	dynamicJobs{s}.setSucceeded()

	// a request for the same image stages a config
	s.stage("new")
	finished, err := s.run()
	require.NoError(t, err)

	// the request isn't finished by the repair job, which was replaced by one that mounts the config
	require.False(t, finished, "the repair job's success completed a request it didn't run")
	require.True(t, exists(), "the staged config was deleted without being applied")
	require.Equal(t, s.stagedName(), s.mountedInputs())
	require.NotEmpty(t, s.jobAnnotation(moduleInstallInputsAnnotation), "the new job records the config it mounts")
	require.Equal(t, "1", s.jobAnnotation(moduleInstallAttemptsAnnotation))

	// the new job's success finishes the request and removes the config
	dynamicJobs{s}.setSucceeded()
	finished, err = s.run()
	require.NoError(t, err)
	require.True(t, finished)
	require.False(t, exists(), "the staged config was kept")
}

// TestARepairJobStillCompletesARequestThatStagedNothing covers the same leftover
// job and a request with no config of its own.  It starts from the module's
// stored config, which the job used, so the job's success finishes the request as it did.
func TestARepairJobStillCompletesARequestThatStagedNothing(t *testing.T) {
	s := newStagedInstall(t, "abc")
	s.store("stored")
	s.repair()
	dynamicJobs{s}.setSucceeded()

	finished, err := s.run()

	require.NoError(t, err)
	require.True(t, finished)
}

// TestARunningRepairJobIsReplacedOnceItSucceedsForAnotherConfig covers a request
// that stages a config while a repair job for the same image is still running.
// The running job is left to finish, and its success then doesn't count as the
// request's.
func TestARunningRepairJobIsReplacedOnceItSucceedsForAnotherConfig(t *testing.T) {
	s := newStagedInstall(t, "abc")
	s.repair()
	s.stage("new")

	finished, err := s.run()
	require.NoError(t, err)
	require.False(t, finished)
	require.Empty(t, s.mountedInputs(), "a running job is left alone")

	dynamicJobs{s}.setSucceeded()
	finished, err = s.run()
	require.NoError(t, err)
	require.False(t, finished)
	require.Equal(t, s.stagedName(), s.mountedInputs())
}

// TestAJobThatRanTheRequestsConfigCompletesIt covers the usual order: the request
// stages a config, the job runs it, and the job's success finishes the request.
// A config staged again with other values is another request's, so it runs again.
func TestAJobThatRanTheRequestsConfigCompletesIt(t *testing.T) {
	s := newStagedInstall(t, "abc")
	s.stage("first")
	_, err := s.run()
	require.NoError(t, err)
	first := s.jobAnnotation(moduleInstallInputsAnnotation)
	require.NotEmpty(t, first)
	dynamicJobs{s}.setSucceeded()

	// the same config completes the request
	finished, err := s.run()
	require.NoError(t, err)
	require.True(t, finished)

	// a later request for the same image with another config doesn't match a job that ran the first
	s.stage("first")
	_, err = s.run()
	require.NoError(t, err)
	dynamicJobs{s}.setSucceeded()
	s.stage("second")
	finished, err = s.run()
	require.NoError(t, err)
	require.False(t, finished, "a job that ran one config completed a request staged with another")
	require.NotEqual(t, first, s.jobAnnotation(moduleInstallInputsAnnotation))
}

// TestAFailedCleanupAfterGivingUpDoesNotRestartTheInstall covers the controller
// giving up on an install and failing to remove the staged config.  The
// credentials Secret is what shows a later pass that the cleanup isn't done, so
// it has to outlive the staged config.  If it went first, the next pass would
// take the abandoned job for a new request, reset its attempts and run the same
// failed install again.
func TestAFailedCleanupAfterGivingUpDoesNotRestartTheInstall(t *testing.T) {
	s := newStagedInstall(t, "abc")
	s.stage("staged")
	stagedName := s.stagedName()
	exists := func(name string) bool {
		return resourceExists(t, s.kubeClient, secretsResource, installControlPlaneNamespace, name)
	}

	// the staged config can't be deleted until the failure is lifted
	failing := true
	s.kubeClient.PrependReactor("delete", "secrets", func(action kubetesting.Action) (bool, runtime.Object, error) {
		if failing && action.(kubetesting.DeleteAction).GetName() == stagedName {
			return true, nil, errors.New("apiserver unavailable")
		}

		return false, nil, nil
	})

	// fail every attempt, until the controller gives up
	_, err := s.run()
	require.NoError(t, err)
	for i := 0; i < moduleInstallMaxAttempts-1; i++ {
		dynamicJobs{s}.setFailed()
		_, err = s.run()
		require.NoError(t, err)
	}
	dynamicJobs{s}.setFailed()
	require.Equal(t, "3", s.jobAnnotation(moduleInstallAttemptsAnnotation))

	// each pass reports the failed delete, and none of them starts the install over
	for pass := 0; pass < 3; pass++ {
		_, err = s.run()
		require.ErrorContains(t, err, "apiserver unavailable", "pass %d", pass)
		require.Equal(t, "3", s.jobAnnotation(moduleInstallAttemptsAnnotation), "pass %d restarted the install", pass)
		require.Equal(t, "true", s.jobAnnotation(moduleInstallAbandonedAnnotation), "pass %d", pass)
		require.True(t, exists(installSecretName), "the credentials must stay while the staged config does, pass %d", pass)
	}

	// once the delete works, the controller stops at the retry limit and removes both
	failing = false
	_, err = s.run()
	require.ErrorIs(t, err, ErrModuleInstallFailed)
	require.False(t, exists(stagedName))
	require.False(t, exists(installSecretName))
	require.Equal(t, "3", s.jobAnnotation(moduleInstallAttemptsAnnotation))
}

// TestAFailedCleanupAfterSuccessKeepsTheFinishedJobForARetry covers a succeeded
// install whose staged config can't be removed: the request stays pending with
// the job and the credentials in place, and finishes on the pass that can remove them.
func TestAFailedCleanupAfterSuccessKeepsTheFinishedJobForARetry(t *testing.T) {
	s := newStagedInstall(t, "abc")
	s.stage("staged")
	stagedName := s.stagedName()
	exists := func(name string) bool {
		return resourceExists(t, s.kubeClient, secretsResource, installControlPlaneNamespace, name)
	}
	failing := true
	s.kubeClient.PrependReactor("delete", "secrets", func(action kubetesting.Action) (bool, runtime.Object, error) {
		if failing && action.(kubetesting.DeleteAction).GetName() == stagedName {
			return true, nil, errors.New("apiserver unavailable")
		}

		return false, nil, nil
	})
	_, err := s.run()
	require.NoError(t, err)
	dynamicJobs{s}.setSucceeded()

	finished, err := s.run()
	require.ErrorContains(t, err, "apiserver unavailable")
	require.False(t, finished)
	require.NotNil(t, s.installJob(), "the finished job must stay for the retry")
	require.True(t, exists(installSecretName), "the credentials must stay while the staged config does")

	failing = false
	finished, err = s.run()
	require.NoError(t, err)
	require.True(t, finished)
	require.False(t, exists(stagedName))
	require.False(t, exists(installSecretName))
}

// TestInstallRequestsCarryTheIDOfTheirStagedConfig covers the request the API
// records: the ID is a token after the image tag and any module namespace, a
// request with no ID is the request it was before install configs, and a request
// reads back the module, namespace and ID it was built from.
func TestInstallRequestsCarryTheIDOfTheirStagedConfig(t *testing.T) {
	module := exampleModule("abc")

	// no ID is the old request, byte for byte
	require.Equal(t, ModuleInstallRequest(module), ModuleInstallRequestWithInputs(module, "", ""))
	require.Equal(t, "example.com/example-module-api registry.example abc", ModuleInstallRequest(module))
	require.Equal(t, "example.com/example-module-api registry.example abc inputs=a1b2", ModuleInstallRequestWithInputs(module, "", "a1b2"))
	require.Equal(t,
		"example.com/example-module-api registry.example abc custom-ns inputs=a1b2",
		ModuleInstallRequestWithInputs(module, "custom-ns", "a1b2"),
	)

	for name, test := range map[string]struct {
		request   string
		namespace string
		id        string
	}{
		"neither":      {"example.com/example-module-api registry.example abc", "", ""},
		"an ID":        {"example.com/example-module-api registry.example abc inputs=a1b2", "", "a1b2"},
		"a namespace":  {"example.com/example-module-api registry.example abc custom-ns", "custom-ns", ""},
		"both":         {"example.com/example-module-api registry.example abc custom-ns inputs=a1b2", "custom-ns", "a1b2"},
		"both, either": {"example.com/example-module-api registry.example abc inputs=a1b2 custom-ns", "custom-ns", "a1b2"},
	} {
		t.Run("reads "+name, func(t *testing.T) {
			parsed, namespace, id, err := parseInstallRequest(test.request)
			require.NoError(t, err)
			require.Equal(t, "example.com/example-module-api", util.DerefString(parsed.Name))
			require.Equal(t, "registry.example", util.DerefString(parsed.ImageNamespace))
			require.Equal(t, "abc", util.DerefString(parsed.ImageTag))
			require.Equal(t, test.namespace, namespace)
			require.Equal(t, test.id, id)

			// the module and namespace read the way they did before IDs
			_, plainNamespace, err := moduleFromInstallRequest(test.request)
			require.NoError(t, err)
			require.Equal(t, test.namespace, plainNamespace)
		})
	}

	for name, request := range map[string]string{
		"an empty ID":    "example.com/example-module-api registry.example abc inputs=",
		"two IDs":        "example.com/example-module-api registry.example abc inputs=a inputs=b",
		"a missing tag":  "example.com/example-module-api registry.example inputs=a1b2",
		"extra fields":   "example.com/example-module-api registry.example abc one two inputs=a1b2",
		"only an ID":     "inputs=a1b2",
		"a blank module": " registry.example abc inputs=a1b2",
	} {
		t.Run("rejects "+name, func(t *testing.T) {
			_, _, _, err := parseInstallRequest(request)
			require.Error(t, err)
		})
	}
}

// TestARequestWithAnIDIsOneInstallToTheModuleLifecycle covers what reads a request
// for the module it installs: the namespace it replaces in a blue-green upgrade
// doesn't depend on the ID.
func TestARequestWithAnIDIsOneInstallToTheModuleLifecycle(t *testing.T) {
	scales := []ModuleDeploymentScale{{Namespace: "threeport-example"}, {Namespace: "threeport-other"}}

	replaced, others := SplitModuleScales(ModuleInstallRequestWithInputs(exampleModule("abc"), "", "a1b2"), scales)

	require.Equal(t, []ModuleDeploymentScale{{Namespace: "threeport-example"}}, replaced)
	require.Equal(t, []ModuleDeploymentScale{{Namespace: "threeport-other"}}, others)
}

// TestTheControllerFindsTheConfigNamedInTheRequest covers the request's own ID
// reaching the Secret the job mounts, end to end: a delegated install's request,
// parsed by the controller, picks the Secret that ID names.
func TestTheControllerFindsTheConfigNamedInTheRequest(t *testing.T) {
	s := newStagedInstall(t, "abc")
	s.stage("staged")
	require.Contains(t, s.request, " inputs="+s.inputsID)

	_, err := s.run()
	require.NoError(t, err)

	require.Equal(t, ModuleInstallInputsSecretName("example", installControlPlaneNamespace, s.inputsID), s.mountedInputs())
}

// TestTheFingerprintOfAStagedConfigIsTheWholeDigest covers the value a job records
// for the config it mounted and a later pass compares: it is the full SHA-256 of
// the Secret's config, not part of it, so whether a finished job's success counts
// for a request, and so whether that request's staged config is deleted, never
// rests on a truncated hash.
func TestTheFingerprintOfAStagedConfigIsTheWholeDigest(t *testing.T) {
	s := newStagedInstall(t, "abc")
	s.stage("first")
	first := s.stagedName()
	s.stage("second")
	second := s.stagedName()

	fingerprint := func(name string) string {
		value, err := moduleInputsFingerprint(s.kubeClient, installControlPlaneNamespace, name)
		require.NoError(t, err)

		return value
	}
	one, two := fingerprint(first), fingerprint(second)

	// the whole SHA-256, as hex, of the config as the Secret holds it
	secret, err := s.kubeClient.Resource(secretsResource).Namespace(installControlPlaneNamespace).
		Get(context.Background(), first, metav1.GetOptions{})
	require.NoError(t, err)
	contents, _, err := unstructured.NestedString(secret.Object, "data", ModuleInputsKey)
	require.NoError(t, err)
	sum := sha256.Sum256([]byte(contents))
	require.Equal(t, hex.EncodeToString(sum[:]), one)
	require.Len(t, one, 64)

	// another config has another fingerprint, and the same one the same
	require.NotEqual(t, one, two)
	require.Equal(t, one, fingerprint(first))

	// there is none for a request that staged nothing or for a Secret that isn't there
	require.Empty(t, fingerprint(""))
	require.Empty(t, fingerprint("module-install-example-00000000-inputs"))
}
