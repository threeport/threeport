package v0

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"time"

	"github.com/gertd/go-pluralize"
	"github.com/iancoleman/strcase"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"

	api "github.com/threeport/threeport/pkg/api/v0"
	client_lib "github.com/threeport/threeport/pkg/client/lib/v0"
	client "github.com/threeport/threeport/pkg/client/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

// ErrModuleUninstalling is returned when an install of a module is refused
// because an uninstall of it hasn't finished.
var ErrModuleUninstalling = errors.New("module is being uninstalled")

// ErrModuleHasObjects is returned when an uninstall is refused because objects
// the module serves still exist.
var ErrModuleHasObjects = errors.New("module objects still exist")

// ErrModuleNamespaceShared is returned when an uninstall is refused because the
// module's namespace holds something other than the module.
var ErrModuleNamespaceShared = errors.New("module namespace is shared")

const (
	// KeepDataFlag is the uninstall flag that leaves the module's tables in the
	// control plane database.
	KeepDataFlag = "keep-data"

	// moduleUninstallLabel marks the ConfigMap that records an uninstall's
	// progress.  Its value is the module name in kebab case.
	moduleUninstallLabel = "threeport.io/module-uninstall"

	// the keys of the ConfigMap that records an uninstall's progress
	uninstallNamespaceKey    = "moduleNamespace"
	uninstallNamespaceUIDKey = "moduleNamespaceUID"
	uninstallImageRepoKey    = "imageNamespace"
	uninstallImageTagKey     = "imageTag"
	uninstallCheckedKey      = "checked"
	uninstallTablesKey       = "tables"
	uninstallHooksKey        = "postUninstall"

	// what an uninstall did with the module's tables
	uninstallTablesDropping = "dropping"
	uninstallTablesDropped  = "dropped"
	uninstallTablesKept     = "kept"
	uninstallTablesSkipped  = "skipped"

	// uninstallDone is the value of a step that has finished.
	uninstallDone = "true"

	// moduleTablesDeadlineSeconds is how long the Job that drops a module's
	// tables may run.  A migrator that was killed leaves its lock on the
	// database for five minutes, which the next one waits out.
	moduleTablesDeadlineSeconds = int64(900)
)

// These are variables so a test need not wait them out.
var (
	// moduleUninstallSettle is how long an uninstall waits after it sets
	// UninstallStarted before it looks for objects.  See start.
	moduleUninstallSettle = 5 * time.Second

	// moduleTablesPollInterval is how often the Job that drops a module's
	// tables is checked.
	moduleTablesPollInterval = 3 * time.Second
)

// podDisruptionBudgetGVR is the policy/v1 poddisruptionbudgets resource.
var podDisruptionBudgetGVR = schema.GroupVersionResource{
	Group:    "policy",
	Version:  "v1",
	Resource: "poddisruptionbudgets",
}

// ModuleObjectType lists the objects of one type that a module serves.
type ModuleObjectType struct {
	// The version and name of the type, such as v0.WidgetInstance.
	Type string

	// List returns a description of each object of the type.
	List func(apiClient *http.Client, apiEndpoint string) ([]string, error)
}

// ModuleObjects returns the ModuleObjectType for a type, from the function in
// the module's generated client that gets every object of it.
func ModuleObjects[T any](
	typeName string,
	getAll func(apiClient *http.Client, apiEndpoint string) (*[]T, error),
) ModuleObjectType {
	return ModuleObjectType{
		Type: typeName,
		List: func(apiClient *http.Client, apiEndpoint string) ([]string, error) {
			objects, err := getAll(apiClient, apiEndpoint)
			if err != nil {
				return nil, err
			}
			if objects == nil {
				return nil, nil
			}
			var described []string
			for i := range *objects {
				described = append(described, describeModuleObject(&(*objects)[i]))
			}

			return described, nil
		},
	}
}

// describeModuleObject returns an object's name, or its ID when it has no name,
// and says when the object is waiting for its controller to delete it.
func describeModuleObject(object any) string {
	value := reflect.Indirect(reflect.ValueOf(object))
	if value.Kind() != reflect.Struct {
		return "unnamed"
	}

	described := "unnamed"
	if name, ok := pointerField[string](value, "Name"); ok && name != "" {
		described = name
	} else if id, ok := pointerField[uint](value, "ID"); ok {
		described = fmt.Sprintf("ID %d", id)
	}
	if _, ok := pointerField[time.Time](value, "DeletionScheduled"); ok {
		described += " (being deleted)"
	}

	return described
}

// pointerField returns what a struct's pointer field points to.  It reports
// false when the struct has no such field or the field is nil.
func pointerField[T any](value reflect.Value, name string) (T, bool) {
	var none T
	field := value.FieldByName(name)
	if !field.IsValid() || !field.CanInterface() {
		return none, false
	}
	pointer, ok := field.Interface().(*T)
	if !ok || pointer == nil {
		return none, false
	}

	return *pointer, true
}

// ModuleUninstall holds what UninstallModule needs.  A module's generated
// installer fills it in.
type ModuleUninstall struct {
	// The module name in kebab case.
	Module string

	// The name the module registers its API with, such as
	// module.example.io/my-module-module-api.
	ModuleApiName string

	// The name of the module's API deployment and service.
	ApiServerName string

	// The names of the module's controller deployments.
	ControllerNames []string

	// The types of object the module serves, in every version, that the plugin
	// has.  The uninstall adds those a newer installed version registered, and
	// passes over those the installed version doesn't have.
	Objects []ModuleObjectType

	// If true, the module's tables stay in the control plane database.
	KeepData bool

	// The module's install hooks.
	Hooks ModuleInstallHooks

	// What the hooks are given, which also has the clients and the control
	// plane namespace the uninstall uses.  The uninstall finds the module's
	// namespace, images and install config, and sets them here.
	Context *ModuleInstallContext
}

// moduleUninstallRun is one run of an uninstall.
type moduleUninstallRun struct {
	ModuleUninstall

	// The module's registration, or nil when it has none.
	moduleApi *api.ModuleApi

	// Whether the module's namespace exists and is this module's.
	namespacePresent bool

	// What earlier runs, and this one, have recorded.
	progress map[string]string

	// What keeps another run from overlapping this one, once it has started.
	hold *moduleUninstallHold
}

// UninstallModule removes a module from a control plane: its deployments, its
// tables unless KeepData is set, its namespace, its database network policy, its
// registration and its stored install config.
//
// It refuses, and changes nothing, while objects the module serves exist or when
// the PreUninstall hook returns an error.  After that it only goes forward.
// Progress is recorded in a ConfigMap in the control plane's namespace, so an
// uninstall that was interrupted finishes when it is run again.  Only one run of a
// module's uninstall goes ahead at a time.  Uninstalling a module that isn't
// installed succeeds.
func UninstallModule(uninstall ModuleUninstall) error {
	run, err := prepareModuleUninstall(uninstall)
	if err != nil {
		return err
	}
	if run == nil {
		fmt.Printf("Info: module %s is not installed, so there is nothing to uninstall\n", uninstall.Module)

		return nil
	}
	defer run.release()
	if err := run.start(); err != nil {
		return err
	}

	// an earlier run that passed the checks may have stopped the module, so
	// they can't be made again
	if run.progress[uninstallCheckedKey] != uninstallDone {
		if err := run.check(); err != nil {
			return run.refuse(err)
		}
	}

	for _, step := range []func() error{
		run.stopDroppingTables,
		run.stop,
		run.dropTables,
		run.deleteNamespace,
		run.deleteRegistration,
		run.finish,
	} {
		// stop here if another run has taken over
		err := run.hold.record(nil)
		if err == nil {
			err = step()
		}
		if err != nil {
			return fmt.Errorf("the uninstall did not finish, run it again to continue: %w", err)
		}
	}

	return nil
}

// prepareModuleUninstall finds what there is to remove and checks that it can be
// removed.  It changes nothing.  It returns nil when the module isn't installed.
func prepareModuleUninstall(uninstall ModuleUninstall) (*moduleUninstallRun, error) {
	if uninstall.Context == nil || uninstall.Context.ControlPlaneNamespace == "" {
		return nil, errors.New("failed to uninstall module: no control plane namespace")
	}
	if uninstall.Context.KubeClient == nil || uninstall.Context.KubeRestMapper == nil ||
		uninstall.Context.ApiClient == nil || uninstall.Context.ApiEndpoint == "" {
		return nil, errors.New("failed to uninstall module: no connection to the control plane")
	}
	if uninstall.Module == "" || uninstall.ModuleApiName == "" || uninstall.ApiServerName == "" {
		return nil, errors.New("failed to uninstall module: the module is not named")
	}
	if uninstall.Hooks == nil {
		uninstall.Hooks = &ModuleInstallHooksBase{}
	}
	run := &moduleUninstallRun{ModuleUninstall: uninstall}
	kubeClient := run.Context.KubeClient

	// read what an earlier run recorded
	progress, err := readModuleUninstall(kubeClient, run.Context.ControlPlaneNamespace, run.Module)
	if err != nil {
		return nil, err
	}
	run.progress = progress

	// find the module's registration, and which other modules share its namespace
	moduleApis, err := client.GetModuleApis(run.Context.ApiClient, run.Context.ApiEndpoint)
	if err != nil {
		return nil, fmt.Errorf("failed to list module APIs: %w", err)
	}
	for i := range *moduleApis {
		moduleApi := (*moduleApis)[i]
		if util.DerefString(moduleApi.Name) == run.ModuleApiName {
			run.moduleApi = &moduleApi
		}
	}
	if err := run.findNamespace(); err != nil {
		return nil, err
	}
	if err := run.checkNamespace(*moduleApis); err != nil {
		return nil, err
	}
	if run.moduleApi == nil && run.progress == nil && !run.namespacePresent {
		return nil, nil
	}

	// a different choice about the tables can't be honored once they are gone
	switch tables := run.progress[uninstallTablesKey]; {
	case tables == uninstallTablesDropped && run.KeepData:
		return nil, fmt.Errorf(
			"an earlier run of this uninstall dropped the tables of module %s: run it again without --%s to finish",
			run.Module, KeepDataFlag,
		)
	case tables == uninstallTablesKept && !run.KeepData:
		return nil, fmt.Errorf(
			"an earlier run of this uninstall kept the tables of module %s: run it again with --%s to finish",
			run.Module, KeepDataFlag,
		)
	}

	// an install job would put back what the uninstall removes
	name := moduleInstallJobName(run.Module, run.Context.ControlPlaneNamespace)
	job, err := kubeClient.Resource(jobGVR).Namespace(run.Context.ControlPlaneNamespace).Get(
		context.Background(), name, metav1.GetOptions{},
	)
	if err != nil && !k8serrors.IsNotFound(err) {
		return nil, fmt.Errorf("failed to get module install job %s: %w", name, err)
	}
	if err == nil && !jobFinished(job) {
		return nil, fmt.Errorf("%w: job %s in namespace %s", ErrModuleInstallRunning, name, run.Context.ControlPlaneNamespace)
	}

	// give the hooks what the module was installed with.  The registration has the
	// images, and once that is deleted, the recorded progress does
	run.Context.ImageNamespace, run.Context.ImageTag = recordedModuleImages(run.moduleApi)
	if run.moduleApi == nil {
		run.Context.ImageNamespace = run.progress[uninstallImageRepoKey]
		run.Context.ImageTag = run.progress[uninstallImageTagKey]
	}
	run.Context.InstallConfig, err = loadStoredModuleInputs(
		kubeClient, run.Context.ControlPlaneNamespace, run.Module, run.Hooks,
	)
	if err != nil {
		return nil, err
	}

	return run, nil
}

// findNamespace sets the module's namespace.  The registration has it, and once
// that is deleted, the recorded progress does.  An install that failed before
// the module registered has neither, but has a database network policy that
// names the namespace.
func (run *moduleUninstallRun) findNamespace() error {
	if run.moduleApi != nil {
		run.Context.ModuleNamespace = moduleWorkloadNamespace(run.moduleApi)

		return nil
	}
	if recorded := run.progress[uninstallNamespaceKey]; recorded != "" {
		run.Context.ModuleNamespace = recorded

		return nil
	}

	run.Context.ModuleNamespace = moduleWorkloadPrefix + run.Module
	cpi := &ControlPlaneInstaller{Opts: Options{Namespace: run.Context.ControlPlaneNamespace}}
	servers, err := cpi.moduleApiServersFromPolicies(run.Context.KubeClient)
	if err != nil {
		return err
	}
	var found []string
	for _, server := range servers {
		if server.Service == run.ApiServerName {
			found = append(found, server.Namespace)
		}
	}
	if len(found) == 1 {
		run.Context.ModuleNamespace = found[0]
	}

	return nil
}

// checkNamespace sets namespacePresent, and returns an error when the module's
// namespace can't be deleted because it holds something else.
func (run *moduleUninstallRun) checkNamespace(moduleApis []api.ModuleApi) error {
	namespace := run.Context.ModuleNamespace
	controlPlaneNamespace := run.Context.ControlPlaneNamespace
	if namespace == controlPlaneNamespace {
		return fmt.Errorf(
			"%w: module %s is in the control plane's namespace %s, which the uninstall would delete",
			ErrModuleNamespaceShared, run.Module, namespace,
		)
	}

	live, err := run.Context.KubeClient.Resource(namespaceGVR).Get(
		context.Background(), namespace, metav1.GetOptions{},
	)
	if k8serrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("failed to get namespace %s: %w", namespace, err)
	}

	if run.progress != nil {
		// an earlier run checked the namespace it recorded.  One with the same
		// name and another UID was created since that one was deleted
		run.namespacePresent = string(live.GetUID()) == run.progress[uninstallNamespaceUIDKey]
		if !run.namespacePresent {
			return nil
		}
	} else {
		// a blue-green upgrade moves a module to a new control plane without
		// relabelling its namespace, so the deployment counts whatever the label is
		owned := live.GetLabels()[ModuleNamespaceOwnerLabel] == controlPlaneNamespace
		if !owned {
			owned, err = namespaceHoldsAPIDeployment(
				run.Context.KubeClient, namespace, run.ApiServerName, controlPlaneNamespace,
			)
			if err != nil {
				return err
			}
		}
		if !owned && run.moduleApi == nil {
			// another control plane's module, and this one has none
			return nil
		}
		if !owned {
			return fmt.Errorf(
				"namespace %s of module %s was not installed by the control plane in %s, so the uninstall will not delete it",
				namespace, run.Module, controlPlaneNamespace,
			)
		}
		run.namespacePresent = true
	}

	// deleting the namespace would remove the other module's deployments
	for i := range moduleApis {
		other := moduleApis[i]
		if boolSet(other.Core) || util.DerefString(other.Name) == run.ModuleApiName {
			continue
		}
		if moduleWorkloadNamespace(&other) == namespace {
			return fmt.Errorf(
				"%w: %s holds module %s and module %s, and the uninstall would delete both",
				ErrModuleNamespaceShared, namespace, run.Module, moduleKebab(util.DerefString(other.Name)),
			)
		}
	}

	return nil
}

// start records that the uninstall started and has the API refuse to create
// objects on the module's routes.  The ConfigMap is written first, so there is
// no time when the flag is set and nothing says why.
func (run *moduleUninstallRun) start() error {
	hold := newModuleUninstallHold(run.Context.KubeClient, run.Context.ControlPlaneNamespace, run.Module)
	if run.progress == nil {
		if err := run.createProgress(hold); err != nil {
			return err
		}
		run.hold = hold
	} else {
		if err := hold.take(); err != nil {
			return err
		}
		run.hold = hold

		// the run that had it may have gone on after this one read its progress
		current, err := prepareModuleUninstall(run.ModuleUninstall)
		if err != nil {
			return err
		}
		if current == nil || current.progress == nil {
			return hold.lost()
		}
		current.hold = hold
		*run = *current
	}
	hold.keep()

	wasSet, err := run.ensureStarted()
	if err != nil {
		if run.progress[uninstallCheckedKey] == uninstallDone {
			return err
		}

		return run.refuse(err)
	}

	// this wait isn't what stops a create the API let through before the flag was
	// set, which may take any time to reach the module.  The module's API server
	// checks the flag again in the transaction that inserts the object, see
	// RefuseCreateDuringUninstall in the API server library.  The wait puts the
	// check for objects after the flag by more than the database nodes' clocks
	// can differ, and gives a module built before that check time to finish
	if !wasSet && run.moduleApi != nil && run.progress[uninstallCheckedKey] != uninstallDone {
		time.Sleep(moduleUninstallSettle)
	}

	return nil
}

// ensureStarted sets UninstallStarted on the module's registration, and reports
// whether it was set already.
func (run *moduleUninstallRun) ensureStarted() (bool, error) {
	if run.moduleApi == nil {
		return true, nil
	}
	current, err := client.GetModuleApiByID(run.Context.ApiClient, run.Context.ApiEndpoint, *run.moduleApi.ID)
	if err != nil {
		return false, fmt.Errorf("failed to get module API %s: %w", run.ModuleApiName, err)
	}
	if boolSet(current.UninstallStarted) {
		return true, nil
	}

	updated, err := run.setStarted(true)
	if err != nil {
		return false, err
	}

	// an API server that predates the field accepts the update and drops it
	if !boolSet(updated.UninstallStarted) {
		return false, errors.New(
			"the control plane did not record that the uninstall started: upgrade it to a version that supports module uninstalls",
		)
	}

	return false, nil
}

// setStarted sets UninstallStarted on the module's registration to the given
// value.  It sends no other field, so it can't undo a change made since the
// registration was read.
func (run *moduleUninstallRun) setStarted(started bool) (*api.ModuleApi, error) {
	updated, err := client.UpdateModuleApi(
		run.Context.ApiClient,
		run.Context.ApiEndpoint,
		&api.ModuleApi{
			Common:           api.Common{ID: run.moduleApi.ID},
			UninstallStarted: &started,
		},
	)
	if err != nil {
		return nil, fmt.Errorf("failed to set UninstallStarted to %t on module API %s: %w", started, run.ModuleApiName, err)
	}

	return updated, nil
}

// requireStarted returns an error when UninstallStarted is no longer set.  A
// module API server that starts reads its registration and writes all of it back,
// which clears the flag if it was set in between.
func (run *moduleUninstallRun) requireStarted() error {
	wasSet, err := run.ensureStarted()
	if err != nil {
		return err
	}
	if !wasSet {
		return fmt.Errorf(
			"module %s registered again during the check, so objects may have been created: run the uninstall again",
			run.Module,
		)
	}

	return nil
}

// check returns an error when the module can't be uninstalled, because objects
// it serves exist or its PreUninstall hook refuses, and otherwise records that
// it can.  Nothing has been removed yet.
func (run *moduleUninstallRun) check() error {
	// with no registration the API serves none of the module's routes, so
	// there are no objects anyone could list or delete
	if run.moduleApi != nil {
		found, err := run.findObjects()
		if err != nil {
			return err
		}
		if len(found) > 0 {
			return fmt.Errorf(
				"%w: delete the objects of module %s, wait until they are gone, and uninstall it again:\n%s",
				ErrModuleHasObjects, run.Module, strings.Join(found, "\n"),
			)
		}
		if err := run.requireStarted(); err != nil {
			return err
		}
	}

	if err := run.Hooks.PreUninstall(run.Context); err != nil {
		return fmt.Errorf("pre-uninstall hook failed: %w", err)
	}

	// the module is stopped next, and a stopped module can't be checked again
	if err := run.requireStarted(); err != nil {
		return err
	}

	return run.record(uninstallCheckedKey, uninstallDone)
}

// findObjects returns a description of each object the module serves.  It lists
// the types the plugin has and those the installed module registered, which
// differ when the two are different versions.
//
// A type the API has no path for is passed over when the installed module can't
// have objects of it.  One the module never registered had no path to create them
// through.  One it registered may have been dropped by a later version, since the
// registration stays, which confirmDropped makes sure of.
func (run *moduleUninstallRun) findObjects() ([]string, error) {
	paths, installed, err := run.installedObjectTypes()
	if err != nil {
		return nil, err
	}

	var found []string
	for _, objectType := range append(run.Objects[:len(run.Objects):len(run.Objects)], installed...) {
		objects, err := objectType.List(run.Context.ApiClient, run.Context.ApiEndpoint)
		if errors.Is(err, client_lib.ErrObjectNotFound) {
			path, registered := paths[objectType.Type]
			if !registered {
				continue
			}
			if path != "" {
				if err := run.confirmDropped(objectType.Type, path); err != nil {
					return nil, err
				}
				fmt.Printf(
					"Warning: module %s registered objects of type %s and no longer serves them, so they were not checked for\n",
					run.Module, objectType.Type,
				)

				continue
			}
		}
		if err != nil {
			return nil, fmt.Errorf("failed to check for objects of type %s: %w", objectType.Type, err)
		}
		for _, object := range objects {
			found = append(found, fmt.Sprintf("  %s: %s", objectType.Type, object))
		}
	}

	return found, nil
}

// confirmDropped returns an error unless the installed module itself answers that
// it doesn't serve a type it registered.  Objects of the type may exist when the
// 404 came from anything else: a Threeport API server that hasn't loaded the
// module's route yet, which another one may have created objects through, or a pod
// of the module that an upgrade has yet to replace.
func (run *moduleUninstallRun) confirmDropped(typeName, path string) error {
	unconfirmed := func(reason string) error {
		return fmt.Errorf(
			"objects of type %s, which module %s registered, could not be checked for because %s: wait a minute, and uninstall it again",
			typeName, run.Module, reason,
		)
	}

	// before the request, so no pod from before an upgrade can answer it
	deployment, err := run.Context.KubeClient.Resource(deploymentGVR).Namespace(run.Context.ModuleNamespace).Get(
		context.Background(), run.ApiServerName, metav1.GetOptions{},
	)
	if err != nil {
		return fmt.Errorf("failed to get deployment %s/%s: %w", run.Context.ModuleNamespace, run.ApiServerName, err)
	}
	generation, _, _ := util.NestedInt64OrFloat64(deployment.Object, "metadata", "generation")
	observed, _, _ := util.NestedInt64OrFloat64(deployment.Object, "status", "observedGeneration")
	updated, _, _ := util.NestedInt64OrFloat64(deployment.Object, "status", "updatedReplicas")
	total, _, _ := util.NestedInt64OrFloat64(deployment.Object, "status", "replicas")
	if observed < generation || total > updated {
		return unconfirmed("an upgrade of the module's API server has not finished")
	}

	response, err := run.Context.ApiClient.Get(
		client_lib.ApiUrl(run.Context.ApiClient, run.Context.ApiEndpoint+path),
	)
	if err != nil {
		return fmt.Errorf("failed to check for objects of type %s: %w", typeName, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusNotFound || response.Header.Get(api.ModuleAnsweredHeader) == "" {
		return unconfirmed("the control plane has not loaded the module's routes")
	}

	return nil
}

// registeredObject is what an uninstall reads of an object whose type the plugin
// that runs it doesn't have.
type registeredObject struct {
	ID                *uint
	Name              *string
	DeletionScheduled *time.Time
}

// installedObjectTypes returns the path of each type the installed module
// registered, which is empty when it registered no route for the type, and how to
// list those that aren't in Objects.  Objects comes from the plugin that runs the
// uninstall, and a newer version of the module may be installed, whose migrator
// drops the tables of the types it added.
func (run *moduleUninstallRun) installedObjectTypes() (map[string]string, []ModuleObjectType, error) {
	moduleObjects, err := client.GetModuleObjects(run.Context.ApiClient, run.Context.ApiEndpoint)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to list the object types module %s registered: %w", run.Module, err)
	}
	routes, err := client.GetModuleApiRoutes(run.Context.ApiClient, run.Context.ApiEndpoint)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to list the API routes module %s registered: %w", run.Module, err)
	}

	known := map[string]bool{}
	for _, objectType := range run.Objects {
		known[objectType.Type] = true
	}
	paths := map[string]string{}
	var objectTypes []ModuleObjectType
	for _, object := range *moduleObjects {
		if object.ModuleApiID == nil || *object.ModuleApiID != *run.moduleApi.ID {
			continue
		}
		version, name := util.DerefString(object.Version), util.DerefString(object.Name)
		typeName := fmt.Sprintf("%s.%s", version, name)
		if _, seen := paths[typeName]; seen {
			continue
		}

		// the SDK generates the path as /<API namespace>/<version>/<plural name>
		suffix := fmt.Sprintf("/%s/%s", version, pluralize.NewClient().Pluralize(strcase.ToKebab(name), 2, false))
		path := ""
		for _, route := range *routes {
			if route.ModuleApiID != nil && *route.ModuleApiID == *run.moduleApi.ID &&
				strings.HasSuffix(util.DerefString(route.Path), suffix) {
				path = *route.Path
			}
		}
		paths[typeName] = path
		if known[typeName] {
			continue
		}
		if path == "" {
			return nil, nil, fmt.Errorf(
				"module %s registered objects of type %s, which this plugin does not have and cannot check for: uninstall it with the plugin of the version that is installed",
				run.Module, typeName,
			)
		}

		objectTypes = append(objectTypes, ModuleObjects(
			typeName,
			func(apiClient *http.Client, apiEndpoint string) (*[]registeredObject, error) {
				return listRegisteredObjects(apiClient, apiEndpoint, path)
			},
		))
	}

	return paths, objectTypes, nil
}

// listRegisteredObjects returns every object served at a path, as a generated
// client does for a type it has.
func listRegisteredObjects(apiClient *http.Client, apiEndpoint, path string) (*[]registeredObject, error) {
	var data []interface{}
	query := ""
	for {
		response, err := client_lib.GetResponse(
			apiClient,
			apiEndpoint+path+query,
			http.MethodGet,
			new(bytes.Buffer),
			map[string]string{},
			http.StatusOK,
		)
		if err != nil {
			return nil, fmt.Errorf("call to threeport API returned unexpected response: %w", err)
		}
		for _, object := range response.Data {
			data = append(data, object)
		}
		page := response.Meta.Pagination
		if !page.HasMore {
			break
		}
		query = fmt.Sprintf("?queryid=%s&cursor=%d", url.QueryEscape(page.QueryId), page.NextCursor)
	}

	encoded, err := json.Marshal(data)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal response data from threeport API: %w", err)
	}
	var objects []registeredObject
	if err := json.Unmarshal(encoded, &objects); err != nil {
		return nil, fmt.Errorf("failed to decode object in response data from threeport API: %w", err)
	}

	return &objects, nil
}

// release lets another run of the uninstall start.
func (run *moduleUninstallRun) release() {
	if run.hold != nil {
		run.hold.release()
	}
}

// refuse ends an uninstall that removed nothing, so the module works as it did
// before, and returns the reason.  The flag is cleared before the ConfigMap is
// deleted, so a failure between the two leaves a record of the uninstall that a
// rerun continues from.
//
// If another run has taken over it may have passed the checks and started to
// remove the module, which the flag and the ConfigMap protect, so both are left.
func (run *moduleUninstallRun) refuse(reason error) error {
	if err := run.hold.record(nil); err != nil {
		return errors.Join(reason, err)
	}
	if run.moduleApi != nil {
		if _, err := run.setStarted(false); err != nil && !errors.Is(err, client_lib.ErrObjectNotFound) {
			return errors.Join(reason, fmt.Errorf(
				"no objects can be created on the module until the uninstall is run again: %w", err,
			))
		}
	}
	if err := run.hold.remove(); err != nil {
		return errors.Join(reason, err)
	}

	return reason
}

// stopDroppingTables ends the Job an earlier run started to drop the module's
// tables, when this one is to keep them.  The Job outlives the run that created
// it, so it goes before anything that takes time.  The delete is in the
// foreground, so the Job is gone only once its pod is.
func (run *moduleUninstallRun) stopDroppingTables() error {
	if !run.KeepData || !run.namespacePresent || run.progress[uninstallTablesKey] != uninstallTablesDropping {
		return nil
	}

	return (&ControlPlaneInstaller{}).deleteJob(
		run.Context.KubeClient, run.Context.ModuleNamespace, moduleUninstallName(run.Module), "module tables",
	)
}

// stop scales the module's deployments to zero and waits for their pods to go.
func (run *moduleUninstallRun) stop() error {
	if run.namespacePresent {
		fmt.Printf("Info: stopping module %s\n", run.Module)
		namespace := run.Context.ModuleNamespace
		deployments := map[string]int64{}
		for _, name := range append([]string{run.ApiServerName}, run.ControllerNames...) {
			deployments[name] = 0

			// a budget only slows the pods' removal down
			err := run.Context.KubeClient.Resource(podDisruptionBudgetGVR).Namespace(namespace).Delete(
				context.Background(), name, metav1.DeleteOptions{},
			)
			if err != nil && !k8serrors.IsNotFound(err) {
				return fmt.Errorf("failed to delete pod disruption budget %s/%s: %w", namespace, name, err)
			}

			// a count saved by a backup would let the end of the backup start the
			// deployment again
			patch := fmt.Appendf(
				nil,
				`{"metadata":{"annotations":{%q:null}},"spec":{"replicas":0}}`,
				replicasBeforeRestoreAnnotation,
			)
			_, err = run.Context.KubeClient.Resource(deploymentGVR).Namespace(namespace).Patch(
				context.Background(), name, types.MergePatchType, patch, metav1.PatchOptions{},
			)
			if err != nil && !k8serrors.IsNotFound(err) {
				return fmt.Errorf("failed to scale deployment %s/%s to 0: %w", namespace, name, err)
			}
		}

		// the pod of the Job that drops the tables has the API server's labels,
		// and an earlier run may have left it
		if err := waitForSelectedPodsGone(
			run.Context.KubeClient, namespace, deployments, "!"+jobNameLabel,
		); err != nil {
			return fmt.Errorf("failed to stop module %s: %w", run.Module, err)
		}
	}

	// a pod that was starting may have cleared the flag, which keeps the control
	// plane from starting the module again
	if _, err := run.ensureStarted(); err != nil {
		return err
	}

	return nil
}

// boolSet reports whether an optional field is set to true.
func boolSet(value *bool) bool {
	return value != nil && *value
}

// jobNameLabel is the label Kubernetes puts on a Job's pods.
const jobNameLabel = "job-name"

// dropTables rolls back every migration of the module, which drops its tables.
// The tables that record which migrations ran stay.
func (run *moduleUninstallRun) dropTables() error {
	recorded := run.progress[uninstallTablesKey]
	switch {
	case recorded == uninstallTablesDropped,
		recorded == uninstallTablesKept,
		recorded == uninstallTablesSkipped:
		return nil
	case run.KeepData:
		// stopDroppingTables has ended the Job that was dropping them
		if recorded == uninstallTablesDropping {
			fmt.Printf(
				"Warning: an earlier run of this uninstall started to drop the tables of module %s, so some may be gone\n",
				run.Module,
			)
		}

		return run.record(uninstallTablesKey, uninstallTablesKept)
	}

	// the migrator runs as the installed API deployment runs it
	var deployment *unstructured.Unstructured
	if run.namespacePresent {
		var err error
		deployment, err = run.Context.KubeClient.Resource(deploymentGVR).Namespace(run.Context.ModuleNamespace).Get(
			context.Background(), run.ApiServerName, metav1.GetOptions{},
		)
		if err != nil && !k8serrors.IsNotFound(err) {
			return fmt.Errorf("failed to get deployment %s/%s: %w", run.Context.ModuleNamespace, run.ApiServerName, err)
		}
		if err != nil {
			deployment = nil
		}
	}
	if deployment == nil && run.moduleApi == nil {
		// an install that failed before it created the deployment made no tables
		fmt.Printf(
			"Warning: module %s has no API deployment to drop its tables with, so any it has stay in the database\n",
			run.Module,
		)

		return run.record(uninstallTablesKey, uninstallTablesSkipped)
	}
	if deployment == nil {
		return fmt.Errorf(
			"the API deployment of module %s is gone, so its tables cannot be dropped: use --%s to leave them in the database",
			run.Module, KeepDataFlag,
		)
	}

	fmt.Printf("Info: dropping the tables of module %s\n", run.Module)
	if err := run.record(uninstallTablesKey, uninstallTablesDropping); err != nil {
		return err
	}
	if err := run.runTablesJob(deployment); err != nil {
		return err
	}

	return run.record(uninstallTablesKey, uninstallTablesDropped)
}

// runTablesJob runs the Job that drops the module's tables, or waits for the one
// an earlier run started.
func (run *moduleUninstallRun) runTablesJob(deployment *unstructured.Unstructured) error {
	job, err := moduleTablesJob(deployment, moduleUninstallName(run.Module))
	if err != nil {
		return err
	}
	kubeClient := run.Context.KubeClient
	jobs := kubeClient.Resource(jobGVR).Namespace(run.Context.ModuleNamespace)
	existing, err := jobs.Get(context.Background(), job.GetName(), metav1.GetOptions{})
	if err != nil && !k8serrors.IsNotFound(err) {
		return fmt.Errorf("failed to get job %s: %w", job.GetName(), err)
	}
	if err == nil && !jobFailed(existing) {
		return run.waitForTablesJob(job.GetName())
	}
	if err == nil {
		if err := (&ControlPlaneInstaller{}).deleteJob(
			kubeClient, run.Context.ModuleNamespace, job.GetName(), "module tables",
		); err != nil {
			return err
		}
	}

	// the module's copies may be of a database, or from a control plane, that has
	// been replaced since it was installed
	for _, name := range ModuleCopiedSecretNames() {
		if err := CopySecret(
			kubeClient,
			*run.Context.KubeRestMapper,
			name,
			run.Context.ControlPlaneNamespace,
			run.Context.ModuleNamespace,
		); err != nil {
			return fmt.Errorf("failed to copy secret %s into %s: %w", name, run.Context.ModuleNamespace, err)
		}
	}
	selector, _, err := unstructured.NestedStringMap(deployment.Object, "spec", "selector", "matchLabels")
	if err != nil {
		return fmt.Errorf("failed to read the selector of deployment %s: %w", deployment.GetName(), err)
	}
	if err := InstallModuleDatabasePolicy(
		kubeClient,
		*run.Context.KubeRestMapper,
		run.Context.ControlPlaneNamespace,
		run.Context.ModuleNamespace,
		run.ApiServerName,
		selector,
	); err != nil {
		return fmt.Errorf("failed to admit module %s to the database: %w", run.Module, err)
	}

	// a run that took over may be keeping the tables
	if err := run.hold.record(nil); err != nil {
		return err
	}
	if _, err := jobs.Create(context.Background(), job, metav1.CreateOptions{}); err != nil {
		return fmt.Errorf("failed to create job %s: %w", job.GetName(), err)
	}

	return run.waitForTablesJob(job.GetName())
}

// waitForTablesJob waits until the Job that drops the module's tables succeeds or
// fails for good.
func (run *moduleUninstallRun) waitForTablesJob(name string) error {
	namespace := run.Context.ModuleNamespace
	var failed error
	wait := time.Duration(moduleTablesDeadlineSeconds)*time.Second + time.Minute
	attempts := int(wait/(3*time.Second)) + 1
	if err := pollEvery(attempts, moduleTablesPollInterval, func() error {
		job, err := run.Context.KubeClient.Resource(jobGVR).Namespace(namespace).Get(
			context.Background(), name, metav1.GetOptions{},
		)
		if err != nil {
			return fmt.Errorf("failed to get job %s: %w", name, err)
		}
		switch {
		case jobSucceeded(job):
			return nil
		case jobFailed(job):
			failed = fmt.Errorf(
				"job %s failed to drop the tables of module %s: see its logs with kubectl logs -n %s job/%s, or use --%s to leave them in the database",
				name, run.Module, namespace, name, KeepDataFlag,
			)

			return nil
		}

		return fmt.Errorf("job %s has not finished", name)
	}); err != nil {
		return fmt.Errorf("failed to drop the tables of module %s: %w", run.Module, err)
	}

	return failed
}

// moduleTablesJob returns the Job that rolls back every migration of a module.
// It runs the migrator of the module's API deployment, with that deployment's
// image, volumes and pull secrets, so it is the version of the migrator that
// made the tables and it has what the module's Component hook gave it.
func moduleTablesJob(deployment *unstructured.Unstructured, name string) (*unstructured.Unstructured, error) {
	pod, _, err := unstructured.NestedMap(deployment.Object, "spec", "template", "spec")
	if err != nil {
		return nil, fmt.Errorf("failed to read the pod spec of deployment %s: %w", deployment.GetName(), err)
	}
	initContainers, _, err := unstructured.NestedSlice(pod, "initContainers")
	if err != nil {
		return nil, fmt.Errorf("failed to read the init containers of deployment %s: %w", deployment.GetName(), err)
	}
	var migrator map[string]interface{}
	for _, raw := range initContainers {
		if container, ok := raw.(map[string]interface{}); ok && container["name"] == moduleMigratorContainerName {
			migrator = container
		}
	}
	if migrator == nil {
		return nil, fmt.Errorf(
			"deployment %s has no %s container to drop the module's tables with: use --%s to leave them in the database",
			deployment.GetName(), moduleMigratorContainerName, KeepDataFlag,
		)
	}

	// down rolls back one migration, and down-to 0 all of them
	migrator["args"] = []interface{}{"-env-file=/etc/threeport/env", "down-to", "0"}
	spec := map[string]interface{}{
		"restartPolicy": "Never",
		"containers":    []interface{}{migrator},
	}
	for _, field := range []string{
		"volumes",
		"imagePullSecrets",
		"serviceAccountName",
		"securityContext",
		"nodeSelector",
		"tolerations",
	} {
		if value, found := pod[field]; found {
			spec[field] = value
		}
	}

	// the database admits pods with the API server's labels
	podLabels, _, err := unstructured.NestedStringMap(deployment.Object, "spec", "template", "metadata", "labels")
	if err != nil {
		return nil, fmt.Errorf("failed to read the pod labels of deployment %s: %w", deployment.GetName(), err)
	}

	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "batch/v1",
		"kind":       "Job",
		"metadata": map[string]interface{}{
			"name":      name,
			"namespace": deployment.GetNamespace(),
			"labels":    map[string]interface{}{LabelMaintenance: "true"},
		},
		"spec": map[string]interface{}{
			"backoffLimit":          int64(1),
			"activeDeadlineSeconds": moduleTablesDeadlineSeconds,
			"template": map[string]interface{}{
				"metadata": map[string]interface{}{
					"labels": withPodLabels(map[string]interface{}{LabelMaintenance: "true"}, podLabels),
				},
				"spec": spec,
			},
		},
	}}, nil
}

// withPodLabels adds a deployment's pod labels to labels and returns it.
func withPodLabels(labels map[string]interface{}, podLabels map[string]string) map[string]interface{} {
	for key, value := range podLabels {
		labels[key] = value
	}

	return labels
}

// deleteNamespace deletes the module's namespace and the policy that admits the
// module to the control plane's database.
func (run *moduleUninstallRun) deleteNamespace() error {
	if run.namespacePresent {
		fmt.Printf("Info: deleting namespace %s\n", run.Context.ModuleNamespace)
		if err := DeleteNamespaces(
			run.Context.KubeClient, run.Context.KubeRestMapper, []string{run.Context.ModuleNamespace},
		); err != nil {
			return err
		}
	}

	// the namespace owns the policy, but Kubernetes removes what an object owns
	// some time after the object
	policy := ModuleDatabasePolicyName(run.Context.ModuleNamespace, run.ApiServerName)
	err := run.Context.KubeClient.Resource(networkPolicyGVR).Namespace(run.Context.ControlPlaneNamespace).Delete(
		context.Background(), policy, metav1.DeleteOptions{},
	)
	if err != nil && !k8serrors.IsNotFound(err) {
		return fmt.Errorf("failed to delete network policy %s: %w", policy, err)
	}

	return nil
}

// deleteRegistration deletes what the module registered with the control plane.
// The API refuses to delete a record that another one needs, so the module's API
// goes last.
func (run *moduleUninstallRun) deleteRegistration() error {
	if run.moduleApi == nil {
		return nil
	}
	apiClient, apiEndpoint, id := run.Context.ApiClient, run.Context.ApiEndpoint, *run.moduleApi.ID

	if err := deleteModuleRecords(
		"module object", apiClient, apiEndpoint, id,
		client.GetModuleObjectsByQueryString, client.DeleteModuleObject,
		func(object api.ModuleObject) *uint { return object.ID },
	); err != nil {
		return err
	}
	if err := deleteModuleRecords(
		"module controller", apiClient, apiEndpoint, id,
		client.GetModuleControllersByQueryString, client.DeleteModuleController,
		func(controller api.ModuleController) *uint { return controller.ID },
	); err != nil {
		return err
	}
	if err := deleteModuleRecords(
		"module API route", apiClient, apiEndpoint, id,
		client.GetModuleApiRoutesByQueryString, client.DeleteModuleApiRoute,
		func(route api.ModuleApiRoute) *uint { return route.ID },
	); err != nil {
		return err
	}
	if _, err := client.DeleteModuleApi(apiClient, apiEndpoint, id); err != nil &&
		!errors.Is(err, client_lib.ErrObjectNotFound) {
		return fmt.Errorf("failed to delete module API %s: %w", run.ModuleApiName, err)
	}

	return nil
}

// deleteModuleRecords deletes every record of one type that belongs to a module
// API.  The API may return a page at a time, so it lists them until none is left.
func deleteModuleRecords[T any](
	subject string,
	apiClient *http.Client,
	apiEndpoint string,
	moduleApiID uint,
	list func(apiClient *http.Client, apiEndpoint, queryString string) (*[]T, error),
	remove func(apiClient *http.Client, apiEndpoint string, id uint) (*T, error),
	recordID func(record T) *uint,
) error {
	deleted := map[uint]bool{}
	for {
		records, err := list(apiClient, apiEndpoint, fmt.Sprintf("moduleapiid=%d", moduleApiID))
		if err != nil {
			return fmt.Errorf("failed to list each %s of module API %d: %w", subject, moduleApiID, err)
		}
		if len(*records) == 0 {
			return nil
		}
		for _, record := range *records {
			id := recordID(record)
			if id == nil {
				return fmt.Errorf("failed to delete a %s of module API %d: it has no ID", subject, moduleApiID)
			}
			if deleted[*id] {
				return fmt.Errorf("failed to delete %s %d: it is still there after it was deleted", subject, *id)
			}
			if _, err := remove(apiClient, apiEndpoint, *id); err != nil &&
				!errors.Is(err, client_lib.ErrObjectNotFound) {
				return fmt.Errorf("failed to delete %s %d: %w", subject, *id, err)
			}
			deleted[*id] = true
		}
	}
}

// finish runs the PostUninstall hook, then removes what the control plane keeps
// for the module.  The stored install config goes after the hook has run,
// because the hook of a rerun needs it, and the progress goes last, because an
// install is refused while it exists.
func (run *moduleUninstallRun) finish() error {
	if run.progress[uninstallHooksKey] != uninstallDone {
		if err := run.Hooks.PostUninstall(run.Context); err != nil {
			return fmt.Errorf("post-uninstall hook failed: %w", err)
		}
		if err := run.record(uninstallHooksKey, uninstallDone); err != nil {
			return err
		}
	}

	// a finished install job is read as the module being installed, so one left
	// here would end the next install of the same image before it ran
	namespace := run.Context.ControlPlaneNamespace
	if err := deleteModuleInstallJob(
		run.Context.KubeClient, namespace, moduleInstallJobName(run.Module, namespace),
	); err != nil {
		return err
	}
	for _, name := range []string{
		moduleInstallSecretName(run.Module, namespace),
		ModuleInputsSecretName(run.Module),
	} {
		if err := deleteModuleInstallConfig(run.Context.KubeClient, namespace, name); err != nil {
			return err
		}
	}

	return run.hold.remove()
}

// moduleUninstallName returns the name of the ConfigMap that records a module's
// uninstall, and of the Job that drops its tables.  The module name is in kebab
// case.
func moduleUninstallName(moduleKebab string) string {
	return fmt.Sprintf("threeport-%s-uninstall", moduleKebab)
}

// readModuleUninstall returns what a module's uninstall has recorded, or nil when
// none has started.
func readModuleUninstall(kubeClient dynamic.Interface, namespace, moduleKebab string) (map[string]string, error) {
	name := moduleUninstallName(moduleKebab)
	object, err := kubeClient.Resource(moduleConfigMapGVR).Namespace(namespace).Get(
		context.Background(), name, metav1.GetOptions{},
	)
	if k8serrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read uninstall progress %s: %w", name, err)
	}
	progress, _, err := unstructured.NestedStringMap(object.Object, "data")
	if err != nil {
		return nil, fmt.Errorf("failed to read uninstall progress %s: %w", name, err)
	}
	if progress == nil {
		progress = map[string]string{}
	}

	return progress, nil
}

// createProgress creates the ConfigMap that records the uninstall, held by this
// run.
func (run *moduleUninstallRun) createProgress(hold *moduleUninstallHold) error {
	progress := map[string]string{
		uninstallNamespaceKey: run.Context.ModuleNamespace,
		uninstallImageRepoKey: run.Context.ImageNamespace,
		uninstallImageTagKey:  run.Context.ImageTag,
	}
	if run.namespacePresent {
		namespace, err := run.Context.KubeClient.Resource(namespaceGVR).Get(
			context.Background(), run.Context.ModuleNamespace, metav1.GetOptions{},
		)
		if err != nil {
			return fmt.Errorf("failed to get namespace %s: %w", run.Context.ModuleNamespace, err)
		}
		progress[uninstallNamespaceUIDKey] = string(namespace.GetUID())
	}
	data := map[string]interface{}{}
	for key, value := range progress {
		data[key] = value
	}
	for key, value := range hold.data() {
		data[key] = value
	}

	name := moduleUninstallName(run.Module)
	_, err := run.Context.KubeClient.Resource(moduleConfigMapGVR).Namespace(run.Context.ControlPlaneNamespace).Create(
		context.Background(),
		&unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "v1",
			"kind":       "ConfigMap",
			"metadata": map[string]interface{}{
				"name":      name,
				"namespace": run.Context.ControlPlaneNamespace,
				"labels":    map[string]interface{}{moduleUninstallLabel: run.Module},
			},
			"data": data,
		}},
		metav1.CreateOptions{},
	)
	if k8serrors.IsAlreadyExists(err) {
		return fmt.Errorf("%w: another uninstall of module %s just started", ErrModuleUninstalling, run.Module)
	}
	if err != nil {
		return fmt.Errorf("failed to record uninstall progress %s: %w", name, err)
	}
	run.progress = progress

	return nil
}

// record records a step of the uninstall.
func (run *moduleUninstallRun) record(key, value string) error {
	if err := run.hold.record(map[string]string{key: value}); err != nil {
		return err
	}
	run.progress[key] = value

	return nil
}

// moduleUninstallStarted reports whether an uninstall of a module has started and
// not finished.  It holds after the module's registration, and the flag on it,
// have been deleted.
func moduleUninstallStarted(kubeClient dynamic.Interface, namespace, moduleKebab string) (bool, error) {
	progress, err := readModuleUninstall(kubeClient, namespace, moduleKebab)

	return progress != nil, err
}

// ModuleFlaggedUninstalling reports whether a module's registration says it is
// being uninstalled.  A module that isn't registered isn't.
func ModuleFlaggedUninstalling(apiClient *http.Client, apiEndpoint, moduleApiName string) (bool, error) {
	moduleApis, err := client.GetModuleApis(apiClient, apiEndpoint)
	if err != nil {
		return false, fmt.Errorf("failed to list module APIs: %w", err)
	}
	for _, moduleApi := range *moduleApis {
		if util.DerefString(moduleApi.Name) == moduleApiName && boolSet(moduleApi.UninstallStarted) {
			return true, nil
		}
	}

	return false, nil
}

// RejectUninstallingModule returns an error when a module has an uninstall that
// hasn't finished.  The generated installer calls it before it changes anything.
// The module name is in kebab case, and the namespace is the control plane's.
func RejectUninstallingModule(
	kubeClient dynamic.Interface,
	apiClient *http.Client,
	apiEndpoint string,
	namespace, moduleKebab, moduleApiName string,
) error {
	uninstalling, err := moduleUninstallStarted(kubeClient, namespace, moduleKebab)
	if err != nil {
		return err
	}
	if !uninstalling && apiClient != nil && apiEndpoint != "" {
		uninstalling, err = ModuleFlaggedUninstalling(apiClient, apiEndpoint, moduleApiName)
		if err != nil {
			return err
		}
	}
	if uninstalling {
		return fmt.Errorf(
			"%w: run the uninstall of module %s again to finish it, then install the module", ErrModuleUninstalling, moduleKebab,
		)
	}

	return nil
}

// listModuleUninstalls returns the ConfigMaps in a control plane's namespace that
// record uninstalls.
func listModuleUninstalls(kubeClient dynamic.Interface, namespace string) ([]unstructured.Unstructured, error) {
	list, err := kubeClient.Resource(moduleConfigMapGVR).Namespace(namespace).List(
		context.Background(), metav1.ListOptions{LabelSelector: moduleUninstallLabel},
	)
	if err != nil {
		return nil, fmt.Errorf("failed to list module uninstalls in %s: %w", namespace, err)
	}

	return list.Items, nil
}

// withoutUninstallingModules returns the deployments that aren't in the namespace
// of a module an uninstall is stopping or has stopped.  A caller that starts
// deployments again after a backup or restore leaves those stopped.
func withoutUninstallingModules(
	kubeClient dynamic.Interface,
	namespace string,
	scales []ModuleDeploymentScale,
) ([]ModuleDeploymentScale, error) {
	if len(scales) == 0 {
		return scales, nil
	}
	uninstalls, err := listModuleUninstalls(kubeClient, namespace)
	if err != nil {
		return nil, err
	}
	stopped := map[string]bool{}
	for i := range uninstalls {
		data, _, _ := unstructured.NestedStringMap(uninstalls[i].Object, "data")

		// before the checks pass, the uninstall may still be refused, and the
		// module has to run
		if data[uninstallCheckedKey] == uninstallDone {
			stopped[data[uninstallNamespaceKey]] = true
		}
	}

	var kept []ModuleDeploymentScale
	for _, scale := range scales {
		if !stopped[scale.Namespace] {
			kept = append(kept, scale)
		}
	}

	return kept, nil
}

// CopyModuleUninstalls copies the record of each unfinished uninstall from one
// control plane namespace to another.  A blue-green upgrade calls it, because the
// namespace being replaced is removed, and without the record a rerun of the
// uninstall would check for objects through a module API that is stopped.
func CopyModuleUninstalls(kubeClient dynamic.Interface, fromNamespace, toNamespace string) error {
	uninstalls, err := listModuleUninstalls(kubeClient, fromNamespace)
	if err != nil {
		return err
	}
	for i := range uninstalls {
		source := &uninstalls[i]
		copied := &unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "v1",
			"kind":       "ConfigMap",
			"metadata": map[string]interface{}{
				"name":      source.GetName(),
				"namespace": toNamespace,
			},
		}}
		copied.SetLabels(source.GetLabels())
		if data, found := source.Object["data"]; found {
			copied.Object["data"] = runtime.DeepCopyJSONValue(data)
		}
		configMaps := kubeClient.Resource(moduleConfigMapGVR).Namespace(toNamespace)
		_, err := configMaps.Create(context.Background(), copied, metav1.CreateOptions{})
		if k8serrors.IsAlreadyExists(err) {
			_, err = configMaps.Update(context.Background(), copied, metav1.UpdateOptions{})
		}
		if err != nil {
			return fmt.Errorf("failed to copy module uninstall %s: %w", source.GetName(), err)
		}
	}

	return nil
}
