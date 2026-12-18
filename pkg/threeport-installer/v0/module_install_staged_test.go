package v0

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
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
	// request is the install request the control plane instance stores
	request string
}

// examplePluginRequest returns the install request of the example module for a tag.
func examplePluginRequest(tag string) string {
	return ModuleInstallRequest(&v0.ModuleApi{
		Name:           util.Ptr("example.com/example-module-api"),
		ImageNamespace: util.Ptr("registry.example"),
		ImageTag:       util.Ptr(tag),
	})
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
		request:    examplePluginRequest(tag),
	}
}

// stage writes the install config a request carries, the way a delegated install does.
func (s *stagedInstall) stage(request, region string) {
	s.t.Helper()

	require.NoError(s.t, StageModuleInstallInputs(
		s.kubeClient, inputsSecretMapper(), installControlPlaneNamespace, "example", request, &widgetInputs{Region: region},
	))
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
	staged := func(request string) string {
		return ModuleInstallInputsSecretName("example", installControlPlaneNamespace, request)
	}

	t.Run("the request's own config wins over the stored one", func(t *testing.T) {
		s := newStagedInstall(t, "abc")
		s.store("stored")
		s.stage(s.request, "staged")

		_, err := s.run()
		require.NoError(t, err)

		assert.Equal(t, staged(s.request), s.mountedInputs())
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

// TestInstallJobNeverMountsAnotherRequestsConfig covers two installs of one
// module that name different images.  The server accepted one, and the other
// staged its config before it was refused.  The accepted request's job must not
// mount the refused one's settings or token, whether or not it has config of its own.
func TestInstallJobNeverMountsAnotherRequestsConfig(t *testing.T) {
	refused := examplePluginRequest("refused")

	t.Run("the accepted request staged its own", func(t *testing.T) {
		s := newStagedInstall(t, "accepted")
		s.stage(refused, "refused-token")
		s.stage(s.request, "accepted-token")

		_, err := s.run()
		require.NoError(t, err)

		assert.Equal(t, ModuleInstallInputsSecretName("example", installControlPlaneNamespace, s.request), s.mountedInputs())
	})

	t.Run("the accepted request staged none", func(t *testing.T) {
		s := newStagedInstall(t, "accepted")
		s.store("stored")
		s.stage(refused, "refused-token")

		_, err := s.run()
		require.NoError(t, err)

		assert.Equal(t, ModuleInputsSecretName("example"), s.mountedInputs())
	})
}

// TestTheStagedConfigGoesWhenTheRequestEnds covers the Secret a request staged:
// the job's retries keep using it, it is removed when the install succeeds or
// the controller gives up, and the module's stored config stays either way.
func TestTheStagedConfigGoesWhenTheRequestEnds(t *testing.T) {
	jobs := func(s *stagedInstall) dynamicJobs { return dynamicJobs{s} }
	stagedName := func(s *stagedInstall) string {
		return ModuleInstallInputsSecretName("example", installControlPlaneNamespace, s.request)
	}
	exists := func(s *stagedInstall, name string) bool {
		return resourceExists(t, s.kubeClient, secretsResource, installControlPlaneNamespace, name)
	}

	t.Run("a failed attempt keeps it for the retry", func(t *testing.T) {
		s := newStagedInstall(t, "abc")
		s.stage(s.request, "staged")
		_, err := s.run()
		require.NoError(t, err)

		jobs(s).setFailed()
		_, err = s.run()
		require.NoError(t, err)

		assert.True(t, exists(s, stagedName(s)), "the retry needs the config")
		assert.Equal(t, stagedName(s), s.mountedInputs(), "the retry mounts it")
	})

	t.Run("success removes it and keeps the stored config", func(t *testing.T) {
		s := newStagedInstall(t, "abc")
		s.store("stored")
		s.stage(s.request, "staged")
		_, err := s.run()
		require.NoError(t, err)

		jobs(s).setSucceeded()
		finished, err := s.run()
		require.NoError(t, err)
		require.True(t, finished)

		assert.False(t, exists(s, stagedName(s)), "the staged config was kept")
		assert.True(t, exists(s, ModuleInputsSecretName("example")), "the stored config must stay")
	})

	t.Run("giving up removes it and keeps the stored config", func(t *testing.T) {
		s := newStagedInstall(t, "abc")
		s.store("stored")
		s.stage(s.request, "staged")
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

		assert.False(t, exists(s, stagedName(s)), "the staged config was kept")
		assert.True(t, exists(s, ModuleInputsSecretName("example")), "the stored config must stay")
	})

	t.Run("another request's staged config is left alone", func(t *testing.T) {
		s := newStagedInstall(t, "abc")
		other := examplePluginRequest("other")
		s.stage(other, "other")
		s.stage(s.request, "staged")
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
		ImageTag:       util.Ptr(imageTagOf(s.request)),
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

// imageTagOf returns the image tag of an install request: name, image namespace, tag.
func imageTagOf(request string) string {
	parts := strings.Split(request, " ")

	return parts[2]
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
	stagedName := ModuleInstallInputsSecretName("example", installControlPlaneNamespace, s.request)
	exists := func() bool {
		return resourceExists(t, s.kubeClient, secretsResource, installControlPlaneNamespace, stagedName)
	}

	// the repair job ran with no config and succeeded, and nothing removed it
	s.repair()
	require.Empty(t, s.mountedInputs())
	require.Empty(t, s.jobAnnotation(moduleInstallInputsAnnotation))
	dynamicJobs{s}.setSucceeded()

	// a request for the same image stages a config
	s.stage(s.request, "new")
	finished, err := s.run()
	require.NoError(t, err)

	// the request isn't finished by the repair job, which was replaced by one that mounts the config
	require.False(t, finished, "the repair job's success completed a request it didn't run")
	require.True(t, exists(), "the staged config was deleted without being applied")
	require.Equal(t, stagedName, s.mountedInputs())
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
	s.stage(s.request, "new")

	finished, err := s.run()
	require.NoError(t, err)
	require.False(t, finished)
	require.Empty(t, s.mountedInputs(), "a running job is left alone")

	dynamicJobs{s}.setSucceeded()
	finished, err = s.run()
	require.NoError(t, err)
	require.False(t, finished)
	require.Equal(t, ModuleInstallInputsSecretName("example", installControlPlaneNamespace, s.request), s.mountedInputs())
}

// TestAJobThatRanTheRequestsConfigCompletesIt covers the usual order: the request
// stages a config, the job runs it, and the job's success finishes the request.
// A config staged again with other values is another request's, so it runs again.
func TestAJobThatRanTheRequestsConfigCompletesIt(t *testing.T) {
	s := newStagedInstall(t, "abc")
	s.stage(s.request, "first")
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
	s.stage(s.request, "first")
	_, err = s.run()
	require.NoError(t, err)
	dynamicJobs{s}.setSucceeded()
	s.stage(s.request, "second")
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
	s.stage(s.request, "staged")
	stagedName := ModuleInstallInputsSecretName("example", installControlPlaneNamespace, s.request)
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
	s.stage(s.request, "staged")
	stagedName := ModuleInstallInputsSecretName("example", installControlPlaneNamespace, s.request)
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
