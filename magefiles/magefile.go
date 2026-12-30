package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/build"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/magefile/mage/mg"
	"gopkg.in/yaml.v3"

	version "github.com/threeport/threeport/internal/version"
	cli "github.com/threeport/threeport/pkg/cli/v0"
	sdk "github.com/threeport/threeport/pkg/sdk/v0"
	sdkgen "github.com/threeport/threeport/pkg/sdk/v0/gen"
	gencontroller "github.com/threeport/threeport/pkg/sdk/v0/gen/internalpkg/controller"
	genapi "github.com/threeport/threeport/pkg/sdk/v0/gen/pkg/api"
	genclient "github.com/threeport/threeport/pkg/sdk/v0/gen/pkg/client"
	genroot "github.com/threeport/threeport/pkg/sdk/v0/gen/root"
	installer "github.com/threeport/threeport/pkg/threeport-installer/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

// Cockroach runs test/cockroach against a docker CockroachDB.  The suite
// takes longer with each migration, since every migration's test builds a
// database of its own and TestEveryMigrationRollsBack walks them all, so it
// outgrew go test's default timeout of ten minutes.  The tests that build a
// database run in parallel, and they spend most of their time waiting on
// CockroachDB's schema change jobs rather than using CPU, so they run more at
// once than go test's default of one per CPU.
func (Test) Cockroach() error {
	cmd := "go"
	args := []string{
		"test",
		"-v",
		"-count=1",
		"-timeout=30m",
		"-parallel=16",
		"./test/cockroach",
	}
	if err := util.RunCommandStreamOutput(cmd, args...); err != nil {
		return fmt.Errorf("failed to run cockroach tests: %w", err)
	}

	return nil
}

// CrdbHa runs test/crdb-ha, which provisions a real multi-node kind cluster
// and verifies the production-tier CockroachDB cluster tolerates a node
// loss without data loss or downtime.
func (Test) CrdbHa() error {
	cmd := "go"
	args := []string{
		"test",
		"-v",
		"-count=1",
		"-timeout=10m",
		"./test/crdb-ha",
	}
	if err := util.RunCommandStreamOutput(cmd, args...); err != nil {
		return fmt.Errorf("failed to run crdb-ha tests: %w", err)
	}

	return nil
}

// E2e calls ginkgo to run the e2e tests suite.  Takes 2 args: 1. imageRepo -
// either 'local' or the URL for an external image repo.  2. clean - if true
// will remove the control plane and infra after completion.
func (Test) E2e(
	imageRepo string,
	clean bool,
) error {
	// determine path to root of Threeport repo
	threeportPath, err := os.Getwd() // mage must be run from repo root
	if err != nil {
		return fmt.Errorf("failed to get path to Threeport repo: %w", err)
	}

	cmd := "ginkgo"
	args := []string{
		"test/e2e",
		"--",
		"-provider=kind",
		fmt.Sprintf("-image-repo=%s", imageRepo),
		fmt.Sprintf("-threeport-path=%s", threeportPath),
		fmt.Sprintf("-clean=%t", clean),
	}
	if err := util.RunCommandStreamOutput(cmd, args...); err != nil {
		return fmt.Errorf("failed to run e2e tests: %w", err)
	}

	return nil
}

// E2eLocal is a wrapper for e2e that uses kind, a local image repo in a docker
// container and cleans up at completion.
func (Test) E2eLocal() error {
	test := Test{}
	return test.E2e("local", true)
}

// E2eAws runs the end-to-end tests against a real Threeport install on AWS
// EKS.  It provisions a cluster and a control plane, checks that IAM roles for
// service accounts work on it, runs the workload tests, tears everything down
// and fails if any AWS resource the install created is still there afterwards.
//
// It uses the released control plane images, since nodes in EKS cannot pull
// from a registry on the machine running the tests.  It creates real
// infrastructure that costs real money for as long as it runs.
func (Test) E2eAws(region string, clean bool) error {
	threeportPath, err := os.Getwd() // mage must be run from repo root
	if err != nil {
		return fmt.Errorf("failed to get path to Threeport repo: %w", err)
	}

	cmd := "ginkgo"
	args := []string{
		"test/e2e",
		"--",
		"-provider=eks",
		fmt.Sprintf("-aws-region=%s", region),
		fmt.Sprintf("-threeport-path=%s", threeportPath),
		fmt.Sprintf("-clean=%t", clean),
	}
	if err := util.RunCommandStreamOutput(cmd, args...); err != nil {
		return fmt.Errorf("failed to run e2e tests on AWS: %w", err)
	}

	return nil
}

// E2eAwsDev runs the AWS end-to-end tests against control plane images built
// from the working tree rather than the released ones, so a branch can be
// tested on EKS before it is released.  It pushes the images to ECR in the
// account of the given AWS config profile, the same profile the suite
// installs with, creating any repository that does not exist yet.  The images are built
// for amd64, the architecture of the EKS nodes, whatever machine runs this.
// The repositories are left in place for the next run.
func (Test) E2eAwsDev(region, profile string, clean bool) error {
	threeportPath, err := os.Getwd() // mage must be run from repo root
	if err != nil {
		return fmt.Errorf("failed to get path to Threeport repo: %w", err)
	}

	account, err := exec.Command(
		"aws", "sts", "get-caller-identity",
		"--profile", profile,
		"--query", "Account",
		"--output", "text",
	).Output()
	if err != nil {
		return fmt.Errorf("failed to get AWS account ID: %w", err)
	}
	registry := fmt.Sprintf("%s.dkr.ecr.%s.amazonaws.com", strings.TrimSpace(string(account)), region)

	for _, component := range append(installer.AllControlPlaneComponents(), installer.DatabaseMigrator) {
		if err := ensureEcrRepository(region, profile, component.ImageName); err != nil {
			return err
		}
	}

	password, err := exec.Command(
		"aws", "ecr", "get-login-password",
		"--region", region,
		"--profile", profile,
	).Output()
	if err != nil {
		return fmt.Errorf("failed to get ECR login password: %w", err)
	}
	login := exec.Command("docker", "login", "--username", "AWS", "--password-stdin", registry)
	login.Stdin = bytes.NewReader(password)
	if output, err := login.CombinedOutput(); err != nil {
		return fmt.Errorf("failed to log in to %s with output %s: %w", registry, output, err)
	}

	cmd := "ginkgo"
	args := []string{
		"test/e2e",
		"--",
		"-provider=eks",
		fmt.Sprintf("-aws-region=%s", region),
		fmt.Sprintf("-aws-config-profile=%s", profile),
		fmt.Sprintf("-threeport-path=%s", threeportPath),
		fmt.Sprintf("-clean=%t", clean),
		fmt.Sprintf("-image-repo=%s", registry),
		"-image-arch=amd64",
	}
	if err := util.RunCommandStreamOutput(cmd, args...); err != nil {
		return fmt.Errorf("failed to run e2e tests on AWS: %w", err)
	}

	return nil
}

// ensureEcrRepository creates an ECR repository unless it already exists.
// Only a lookup that reports the repository missing leads to a create.  Any
// other failure, such as expired credentials or a profile that doesn't exist,
// is returned with the CLI's output.
func ensureEcrRepository(region, profile, name string) error {
	output, err := exec.Command(
		"aws", "ecr", "describe-repositories",
		"--repository-names", name,
		"--region", region,
		"--profile", profile,
	).CombinedOutput()
	if err == nil {
		return nil
	}
	if !strings.Contains(string(output), "RepositoryNotFoundException") {
		return fmt.Errorf("failed to look up ECR repository %s with output %s: %w", name, output, err)
	}

	if output, err := exec.Command(
		"aws", "ecr", "create-repository",
		"--repository-name", name,
		"--region", region,
		"--profile", profile,
	).CombinedOutput(); err != nil {
		return fmt.Errorf("failed to create ECR repository %s with output %s: %w", name, output, err)
	}

	return nil
}

// E2eClean removes the kind cluster and local container registry for e2e
// testing.
func (Test) E2eClean() error {
	cmd := "kind"
	args := []string{
		"delete",
		"cluster",
		"-n",
		"threeport-e2e-test",
	}
	if err := util.RunCommandStreamOutput(cmd, args...); err != nil {
		return fmt.Errorf("failed to remove e2e test cluster: %w", err)
	}

	dev := Dev{}
	if err := dev.LocalRegistryDown(); err != nil {
		return err
	}

	return nil
}

// installDir returns the directory `go install` writes binaries to:
// $GOBIN if set, otherwise $GOPATH/bin. build.Default.GOPATH falls back
// to ~/go when $GOPATH is unset, so the result is always non-empty.
func installDir() string {
	if gobin := os.Getenv("GOBIN"); gobin != "" {
		return gobin
	}
	return filepath.Join(build.Default.GOPATH, "bin")
}

// Sdk builds the threeport-sdk binary.
func (Build) Sdk() error {
	buildSdkCmd := exec.Command(
		"go",
		"build",
		"-o",
		"bin/threeport-sdk",
		"cmd/sdk/main.go",
	)
	output, err := buildSdkCmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("build failed for threeport-sdk binary with output: '%s': %w", output, err)
	}

	fmt.Println("threeport-sdk binary built and available at bin/threeport-sdk")

	return nil
}

// Sdk builds the threeport-sdk binary and installs in $GOBIN (or $GOPATH/bin).
func (Install) Sdk() error {
	build := Build{}
	if err := build.Sdk(); err != nil {
		return fmt.Errorf("failed to build threeport-sdk: %w", err)
	}

	outputPath := filepath.Join(installDir(), "threeport-sdk")

	installSdkCmd := exec.Command(
		"cp",
		"./bin/threeport-sdk",
		outputPath,
	)
	output, err := installSdkCmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("install failed for threeport-sdk binary with output: '%s': %w", output, err)
	}

	fmt.Printf("threeport-sdk binary installed and available at %s\n", outputPath)

	return nil
}

// Integration runs integration tests against an existing Threeport control
// plane.
func (Test) Integration() error {
	if err := unmetPrerequisites("integration test", controlPlaneConfigProblems()); err != nil {
		return err
	}

	// gateway retries outlast the default ten minute test timeout
	cmd := "go"
	args := []string{
		"test",
		"-v",
		"./test/integration",
		"-count=1",
		"-timeout",
		"20m",
	}
	if err := util.RunCommandStreamOutput(cmd, args...); err != nil {
		return fmt.Errorf("failed to run integration tests: %w", err)
	}

	return nil
}

// Tptdev builds tptdev binary.
func (Build) Tptdev() error {
	buildTptdevCmd := exec.Command(
		"go",
		"build",
		"-o",
		"bin/tptdev",
		"cmd/tptdev/main.go",
	)
	output, err := buildTptdevCmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("build failed for tptdev with output: '%s': %w", output, err)
	}

	fmt.Println("tptdev built and available at bin/tptdev")

	return nil
}

// Tptdev builds the tptdev binary and installs in $GOBIN (or $GOPATH/bin).
func (Install) Tptdev() error {
	build := Build{}
	if err := build.Tptdev(); err != nil {
		return fmt.Errorf("failed to build tptdev: %w", err)
	}

	outputPath := filepath.Join(installDir(), "tptdev")

	installTptdevCmd := exec.Command(
		"cp",
		"./bin/tptdev",
		outputPath,
	)
	output, err := installTptdevCmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("install failed for tptdev with output: '%s': %w", output, err)
	}

	fmt.Printf("tptdev installed and available at %s\n", outputPath)

	return nil
}

// Tptctl builds tptctl binary. When HEAD_COMMIT is set to a 7-character short
// commit sha the binary is stamped with it, so that its version and its
// default control plane image tag are the Head version <version.txt>.<sha>.
func (Build) Tptctl() error {
	// stamp the Head commit into the version package when HEAD_COMMIT is set
	ldflags, err := util.VersionLdflags(".")
	if err != nil {
		return fmt.Errorf("failed to stamp the tptctl build: %w", err)
	}
	args := []string{"build"}
	args = append(args, ldflags...)
	args = append(args, "-o", "bin/tptctl", "cmd/tptctl/main.go")

	buildTptctlCmd := exec.Command("go", args...)
	output, err := buildTptctlCmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("build failed for tptctl binary with output: '%s': %w", output, err)
	}

	fmt.Println("tptctl binary built and available at bin/tptctl")

	return nil
}

// Tptctl builds the tptctl binary and installs in $GOBIN (or $GOPATH/bin).
func (Install) Tptctl() error {
	build := Build{}
	if err := build.Tptctl(); err != nil {
		return fmt.Errorf("failed to build tptctl: %w", err)
	}

	outputPath := filepath.Join(installDir(), "tptctl")

	installTptctlCmd := exec.Command(
		"cp",
		"./bin/tptctl",
		outputPath,
	)
	output, err := installTptctlCmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("install failed for tptctl binary with output: '%s': %w", output, err)
	}

	fmt.Printf("tptctl binary installed and available at %s\n", outputPath)

	return nil
}

// Release is the namespace for targets that publish builds.
type Release mg.Namespace

const (
	// upstreamRepoURL is the upstream repository. Head builds compare against
	// this URL and never against origin: engineers work from forks, where
	// origin is the fork.
	upstreamRepoURL = "https://github.com/threeport/threeport"

	// upstreamGhRepo is the upstream repository as gh names it.
	upstreamGhRepo = "threeport/threeport"

	// headImagesWorkflow is the workflow that builds the images of a Head.
	headImagesWorkflow = "head-images.yml"

	// headImageRepo is the registry path release and Head images are pushed to.
	headImageRepo = "ghcr.io/threeport"

	// headRunLookupTimeout is how long to wait for GitHub to list the run that
	// a dispatch started.
	headRunLookupTimeout = 60 * time.Second

	// headRunLookupInterval is how often to look for that run.
	headRunLookupInterval = 3 * time.Second

	// headImageCheckParallel is how many images are checked at once.
	headImageCheckParallel = 8
)

// headImageArches are the architectures every Head image must have.
var headImageArches = []string{"amd64", "arm64"}

// headImageNames returns the images of a Head. It is the set that
// package:allManifests stitches: the REST API, the database migrator, the
// agent and every controller in the installer's list, so controllers added
// to that list are covered without changing this.
func headImageNames() []string {
	images := []string{
		installer.ThreeportRestApi.ImageName,
		installer.DatabaseMigrator.ImageName,
		installer.ThreeportAgent.ImageName,
	}
	for _, c := range installer.ThreeportControllerList {
		images = append(images, c.ImageName)
	}
	return images
}

// headVersionOf returns the Head version, the full sha and the short sha of
// the checked out commit. The version comes from version.txt on disk, because
// mage caches its compiled binary and does not rebuild it when the version
// package it imports changes.
func headVersionOf(repoDir string) (headVersion, fullSha, shortSha string, err error) {
	fullSha, err = util.GitFullSha(repoDir)
	if err != nil {
		return "", "", "", err
	}
	shortSha, err = util.ShortSha(fullSha)
	if err != nil {
		return "", "", "", err
	}
	baseVersion, err := util.ReadVersionFile(repoDir)
	if err != nil {
		return "", "", "", err
	}
	headVersion, err = util.HeadVersion(baseVersion, fullSha)
	if err != nil {
		return "", "", "", err
	}
	return headVersion, fullSha, shortSha, nil
}

// checkHeadImages verifies that every image of a Head exists as a multi-arch
// image built from fullSha.
func checkHeadImages(headVersion, fullSha string) error {
	return util.CheckHeadImages(
		headImageRepo,
		headImageNames(),
		headVersion,
		fullSha,
		headImageArches,
		headImageCheckParallel,
	)
}

// installHeadTptctl builds tptctl stamped with shortSha, installs it, and
// confirms that the installed binary reports headVersion. It returns where it
// installed tptctl.
func installHeadTptctl(headVersion, shortSha string) (string, error) {
	// build.Tptctl reads HEAD_COMMIT, so set it for the install only
	err := util.WithEnv(util.HeadCommitEnv, shortSha, func() error {
		return (Install{}).Tptctl()
	})
	if err != nil {
		return "", fmt.Errorf("failed to install tptctl: %w", err)
	}

	// a stamped build that reports anything else would install the wrong images
	installedPath := filepath.Join(installDir(), "tptctl")
	output, err := exec.Command(installedPath, "version").Output()
	if err != nil {
		return "", fmt.Errorf("failed to run the installed tptctl at %s: %w", installedPath, err)
	}
	if reported := strings.TrimSpace(string(output)); reported != headVersion {
		return "", fmt.Errorf(
			"the tptctl installed at %s reports version %q, expected %q",
			installedPath, reported, headVersion,
		)
	}

	return installedPath, nil
}

// Head builds and pushes the Head images of the current commit through CI,
// then installs a matching tptctl. A Head build is an untagged build of a
// commit on a release branch, versioned <version.txt>.<first 7 characters of
// the commit sha>. Run it from a clean checkout of a release branch at
// upstream's head. Images that already exist are not built again. See
// docs/dev/head-builds.md.
func (Release) Head() error {
	repoDir, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("failed to get the working directory: %w", err)
	}

	// check the tools and the gh login
	if err := util.RequireTools("git", "gh", "docker"); err != nil {
		return err
	}
	if err := util.RequireDockerBuildx(); err != nil {
		return err
	}
	if err := util.RequireGhAuth(); err != nil {
		return err
	}

	// build only from a release branch, a clean tree and a commit upstream has
	branch, err := util.RequireReleaseBranch(repoDir)
	if err != nil {
		return err
	}
	if err := util.RequireCleanTree(repoDir); err != nil {
		return err
	}
	if _, err := util.RequireAtUpstreamHead(repoDir, upstreamRepoURL, branch); err != nil {
		return err
	}

	// compute the version every artifact of this Head carries
	headVersion, fullSha, shortSha, err := headVersionOf(repoDir)
	if err != nil {
		return err
	}
	fmt.Printf("Head version: %s (commit %s on %s)\n", headVersion, fullSha, branch)

	// skip the build when the images are already there
	runURL := ""
	if checkErr := checkHeadImages(headVersion, fullSha); checkErr == nil {
		fmt.Printf("Head images for %s already exist: not building them again\n", headVersion)
	} else {
		firstProblem, _, _ := strings.Cut(checkErr.Error(), "\n")
		fmt.Printf("Head images for %s are not all published yet (%s)\n", headVersion, firstProblem)

		// note the runs that exist before dispatching, so that an earlier run
		// of this commit, such as one that failed a moment ago, is never taken
		// for the one this dispatch starts
		existingRuns, err := util.ListWorkflowRuns(upstreamGhRepo, headImagesWorkflow)
		if err != nil {
			return err
		}

		// build them in CI
		fmt.Printf("dispatching %s on %s for %s\n", headImagesWorkflow, branch, fullSha[:7])
		if err := util.DispatchWorkflow(
			upstreamGhRepo, headImagesWorkflow, branch,
			map[string]string{"commit": fullSha},
		); err != nil {
			return err
		}

		// find the run it started and wait for it
		run, err := util.FindDispatchedRun(
			upstreamGhRepo, headImagesWorkflow, fullSha,
			util.RunIDs(existingRuns), headRunLookupTimeout, headRunLookupInterval,
		)
		if err != nil {
			return err
		}
		runURL = run.URL
		fmt.Printf("workflow run: %s\n", run.URL)
		if err := util.WatchRun(upstreamGhRepo, run.DatabaseID); err != nil {
			return fmt.Errorf("the %s run failed, tptctl was not installed: see %s: %w", headImagesWorkflow, run.URL, err)
		}
	}

	// verify what is in the registry before installing anything
	if err := checkHeadImages(headVersion, fullSha); err != nil {
		return fmt.Errorf("the Head images for %s failed verification, tptctl was not installed:\n%w", headVersion, err)
	}
	fmt.Printf("verified %d Head images for %s\n", len(headImageNames()), headVersion)

	// install the matching tptctl
	installedPath, err := installHeadTptctl(headVersion, shortSha)
	if err != nil {
		return err
	}

	// summarize
	fmt.Println()
	fmt.Println("Head build ready")
	fmt.Printf("  version:      %s\n", headVersion)
	if runURL != "" {
		fmt.Printf("  workflow run: %s\n", runURL)
	}
	fmt.Printf("  tptctl:       %s\n", installedPath)
	fmt.Printf("  tptctl version prints: %s\n", headVersion)
	fmt.Println()
	fmt.Println("tptctl up and tptctl upgrade control-plane ... now default to these Head images:")
	fmt.Println("--control-plane-image-tag is not needed.")

	return nil
}

// TptctlHead builds tptctl for a Head whose images already exist and installs
// it in $GOBIN (or $GOPATH/bin). Use it when someone else ran release:head, or
// to match a control plane that runs a Head build. Check out the commit first;
// a detached HEAD is fine. See docs/dev/head-builds.md.
func (Install) TptctlHead() error {
	repoDir, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("failed to get the working directory: %w", err)
	}

	// check the tools
	if err := util.RequireTools("git", "docker"); err != nil {
		return err
	}
	if err := util.RequireDockerBuildx(); err != nil {
		return err
	}

	// build from exactly the checked out commit
	if err := util.RequireCleanTree(repoDir); err != nil {
		return err
	}

	// compute the version every artifact of this Head carries
	headVersion, fullSha, shortSha, err := headVersionOf(repoDir)
	if err != nil {
		return err
	}
	fmt.Printf("Head version: %s (commit %s)\n", headVersion, fullSha)

	// the images can only exist if head-images.yml built this exact commit
	if err := checkHeadImages(headVersion, fullSha); err != nil {
		return fmt.Errorf(
			"there are no matching Head images for %s:\n%w\n\n"+
				"  - to build this commit, run 'mage release:head' from the release branch\n"+
				"  - or check out the commit the control plane actually runs",
			headVersion, err,
		)
	}
	fmt.Printf("verified %d Head images for %s\n", len(headImageNames()), headVersion)

	// install the matching tptctl
	installedPath, err := installHeadTptctl(headVersion, shortSha)
	if err != nil {
		return err
	}
	fmt.Printf("tptctl version prints: %s\n", headVersion)
	fmt.Printf("tptctl installed at %s\n", installedPath)

	return nil
}

// Generate runs runs threeport-sdk code generation and generates API
// swagger docs.
func (Dev) Generate() error {
	dev := Dev{}
	err := dev.GenerateCode()
	if err != nil {
		return fmt.Errorf("code generation failed: %w", err)
	}

	err = dev.GenerateSwaggerDocs()
	if err != nil {
		return fmt.Errorf("docs generation failed: %w", err)
	}

	fmt.Println("code generated successfully")

	return nil
}

// GenerateCode generates code with threeport-sdk.
func (Dev) GenerateCode() error {
	generateCode := exec.Command(
		"threeport-sdk",
		"gen",
		"-c",
		"sdk-config.yaml",
	)
	output, err := generateCode.CombinedOutput()
	if err != nil {
		return fmt.Errorf("code generation failed with output: '%s': %w", output, err)
	}

	if err := (Dev{}).GenerateFixture(); err != nil {
		return fmt.Errorf("failed to generate the reconciler test fixture: %w", err)
	}

	fmt.Println("code generated successfully")

	return nil
}

// The fixture is a miniature module. The same generators that emit API methods,
// client code, and reconcilers run over it.

const (
	// fixtureRoot is the directory generated fixture source is written into.
	fixtureRoot = "internal/reconcilertest"
	// fixtureModulePath is the import path generated files use.
	fixtureModulePath = "github.com/threeport/threeport/internal/reconcilertest"
	// fixtureObjectName is the fixture instance type that is persisted.
	fixtureObjectName = "ReconcilerTestInstance"
	// fixtureVolatile is the fixture instance type tagged persist false.
	fixtureVolatile = "ReconcilerTestVolatileInstance"
	// fixtureGroupName is the name of the object group passed to the generator.
	fixtureGroupName = "reconciler-test-fixture"
)

// GenerateFixture generates API methods, client library, and reconcilers for
// the reconciler fixture in this tree. Input is built here because the fixture
// has no SDK config or go.mod; a nested go.mod would drop it from go test ./internal/....
func (Dev) GenerateFixture() error {
	// read tags, types, and embeds from the model file
	modelPath := filepath.Join(fixtureRoot, "pkg", "api", "v0", "reconciler_test_fixture.go")
	structTags, fieldTypes, structEmbeds, err := sdkgen.ParseModelFile(modelPath)
	if err != nil {
		return fmt.Errorf("failed to parse reconciler test model: %w", err)
	}

	// copy promoted component fields onto each object that embeds them
	supportTags, supportTypes, err := sdkgen.LoadSupportServiceFields()
	if err != nil {
		return fmt.Errorf("failed to read support service fields: %w", err)
	}
	sdkgen.CopySupportServiceFields(structTags, fieldTypes, structEmbeds, supportTags, supportTypes)

	// describe the persisted and persist-false fixture objects
	apiObject := &sdkgen.ApiObject{
		PackageName: "v0",
		Version:     "v0",
		TypeName:    fixtureObjectName,
		Reconciler:  true,
	}
	volatileObject := &sdkgen.ApiObject{
		PackageName: "v0",
		Version:     "v0",
		TypeName:    fixtureVolatile,
		Reconciler:  true,
	}
	apiObjects := []*sdkgen.ApiObject{apiObject, volatileObject}

	// configure the generator for the fixture import path
	generator := &sdkgen.Generator{
		Module:     true,
		ModulePath: fixtureModulePath,
		ApiObjectGroups: []sdkgen.ApiObjectGroup{{
			ModelFilename:         "reconciler_test_fixture.go",
			ControllerDomain:      "ReconcilerTest",
			ControllerName:        "reconciler-test-controller",
			ControllerShortName:   "fixture",
			ControllerPackageName: "fixture",
			ApiObjects:            apiObjects,
			ReconciledObjects: []sdkgen.ReconciledObject{
				{Name: fixtureObjectName, Versions: []string{"v0"}},
				{Name: fixtureVolatile, Versions: []string{"v0"}},
			},
			StructTags:   structTags,
			FieldTypes:   fieldTypes,
			StructEmbeds: structEmbeds,
		}},
		VersionedApiObjectCollections: []sdkgen.VersionedApiObjectCollection{{
			Version: "v0",
			VersionedApiObjectGroups: []sdkgen.VersionedApiObjectGroup{{
				Name:       fixtureGroupName,
				ApiObjects: apiObjects,
			}},
		}},
	}

	// set the fixture module name and API namespace
	sdkConfig := &sdk.SdkConfig{
		ModuleName:   "ReconcilerTest",
		ApiNamespace: "reconcilertest.threeport.io",
	}

	// change to the fixture directory so generated files land under it
	projectRoot, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("failed to read working directory: %w", err)
	}
	if err := os.Chdir(fixtureRoot); err != nil {
		return fmt.Errorf("failed to change to fixture directory %s: %w", fixtureRoot, err)
	}
	defer os.Chdir(projectRoot)

	// generate API methods, client library, and reconcilers
	for _, generate := range []struct {
		name string
		run  func(*sdkgen.Generator, *sdk.SdkConfig) error
	}{
		{"api object methods", genapi.GenApiObjectMethods},
		{"client library", genclient.GenClientLib},
		{"reconciler operations", gencontroller.GenReconcilerOperations},
		{"reconcilers", gencontroller.GenReconcilers},
	} {
		if err := generate.run(generator, sdkConfig); err != nil {
			return fmt.Errorf("failed to generate fixture %s: %w", generate.name, err)
		}
	}

	return nil
}

// checkModuleSwaggerDocsTarget runs the GenerateSwaggerDocs target generated
// into the test module, the one way a module regenerates its swagger docs.
// It runs swag through go tool, which a module only has once it declares
// swag as a tool, so the target is run first without it, where it has to say
// how to add it, and then with it, where it has to write the docs.
func checkModuleSwaggerDocsTarget() error {
	missing := exec.Command("mage", "dev:generateSwaggerDocs")
	missing.Dir = moduleTestPath
	output, err := missing.CombinedOutput()
	if err == nil {
		return errors.New("the module's swagger docs target ran without swag declared as a tool")
	}
	advice := fmt.Sprintf("go get -tool github.com/swaggo/swag/cmd/swag@%s", genroot.SwagVersion)
	if !strings.Contains(string(output), advice) {
		return fmt.Errorf("the module's swagger docs target failed without saying to run '%s': %s", advice, output)
	}

	if err := generateModuleSwaggerDocs(); err != nil {
		return err
	}
	swaggerJSON, err := os.ReadFile(filepath.Join(moduleTestPath, "pkg", "api-server", "v0", "docs", "swagger.json"))
	if err != nil {
		return fmt.Errorf("the module's swagger docs target wrote no swagger.json: %w", err)
	}

	return checkModuleSwaggerDocs(swaggerJSON)
}

// generateModuleSwaggerDocs declares swag as a tool of the test module and
// runs the GenerateSwaggerDocs target generated into it.
func generateModuleSwaggerDocs() error {
	if err := util.RunCommandStreamOutputInDir(
		moduleTestPath,
		"go", "get", "-tool", "github.com/swaggo/swag/cmd/swag@"+genroot.SwagVersion,
	); err != nil {
		return fmt.Errorf("failed to add swag as a tool of the generated module: %w", err)
	}
	if err := util.RunCommandStreamOutputInDir(
		moduleTestPath,
		"mage", "dev:generateSwaggerDocs",
	); err != nil {
		return fmt.Errorf("failed to generate the module's swagger docs: %w", err)
	}

	return nil
}

// checkModuleSwaggerDocs checks a swagger document describes the test
// module's own API, not the core API's.
func checkModuleSwaggerDocs(swaggerJSON []byte) error {
	var docs struct {
		Info struct {
			Title string `json:"title"`
		} `json:"info"`
		Paths map[string]any `json:"paths"`
	}
	if err := json.Unmarshal(swaggerJSON, &docs); err != nil {
		return fmt.Errorf("failed to parse the module's swagger document: %w", err)
	}
	if docs.Info.Title != "Threeport Test Module API" {
		return fmt.Errorf("the module's swagger docs are titled %q, not the title its sdk-config gives", docs.Info.Title)
	}
	// a module's paths are under its API namespace
	if _, ok := docs.Paths["/module-threeport-io/v0/widget-definitions"]; !ok {
		return errors.New("the module's swagger docs do not document its own widget-definitions path")
	}
	if _, ok := docs.Paths["/v0/control-plane-definitions"]; ok {
		return errors.New("the module's swagger docs document the core API's paths")
	}

	return nil
}

// moduleTestSwaggerPath is where the core API proxies the test module's
// swagger docs: /swagger/ and the name the module registers its API under.
const moduleTestSwaggerPath = "/swagger/module.threeport.io/test-module-api"

// checkModuleSwaggerDocsThroughCoreApi requests the installed test module's
// swagger docs from the core API, as a client does, and checks they are the
// module's and that the core API's own are still the core API's.
func checkModuleSwaggerDocsThroughCoreApi() error {
	cli.InitConfig(nil, "")
	threeportConfig, controlPlane, err := cli.GetThreeportConfig("")
	if err != nil {
		return fmt.Errorf("failed to read the threeport config: %w", err)
	}
	apiClient, err := threeportConfig.GetHTTPClient(controlPlane)
	if err != nil {
		return fmt.Errorf("failed to get a threeport API client: %w", err)
	}
	controlPlaneConfig, err := threeportConfig.GetControlPlaneConfig(controlPlane)
	if err != nil {
		return fmt.Errorf("failed to get the control plane config: %w", err)
	}
	scheme := "http"
	if controlPlaneConfig.AuthEnabled {
		scheme = "https"
	}
	get := func(path string) ([]byte, error) {
		response, err := apiClient.Get(fmt.Sprintf("%s://%s%s", scheme, controlPlaneConfig.APIServer, path))
		if err != nil {
			return nil, fmt.Errorf("failed to request %s from the core API: %w", path, err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			return nil, fmt.Errorf("failed to read %s from the core API: %w", path, err)
		}
		if response.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("the core API answered %s with %d: %s", path, response.StatusCode, body)
		}

		return body, nil
	}

	moduleDocs, err := get(moduleTestSwaggerPath + "/doc.json")
	if err != nil {
		return err
	}
	if err := checkModuleSwaggerDocs(moduleDocs); err != nil {
		return fmt.Errorf("through the core API: %w", err)
	}
	moduleIndex, err := get(moduleTestSwaggerPath + "/index.html")
	if err != nil {
		return err
	}
	if !strings.Contains(string(moduleIndex), "swagger-ui") {
		return errors.New("the core API did not serve the module's swagger UI")
	}

	coreDocs, err := get("/swagger/doc.json")
	if err != nil {
		return err
	}
	if !strings.Contains(string(coreDocs), "/v0/control-plane-definitions") {
		return errors.New("the core API no longer serves its own swagger docs at /swagger")
	}

	fmt.Printf("module swagger docs served through the core API at %s/index.html\n", moduleTestSwaggerPath)

	return nil
}

// moduleTestPath is the directory a test module is generated into. It is two
// directories deep so a replace of ../.. reaches the repository root.
const moduleTestPath = "test/module"

// moduleTestGoPath is the Go module path of the generated test module. Any
// path other than this project's own path selects the module code path in the SDK.
const moduleTestGoPath = "github.com/threeport/threeport-module-test"

// moduleTestBinary is the generated module's tptctl plugin name, taken from
// ModuleName in the SDK config.
const moduleTestBinary = "test"

// moduleTestInputs are the tracked files left in place when generated output
// is removed, so the SDK re-emits scaffolding it otherwise writes only once.
var moduleTestInputs = []string{"sdk-config.yaml", "README.md", "testdata"}

// moduleTestConfigPackage is where the generated config abstractions land, and
// so where a test of them has to sit: the functions it covers are unexported.
const moduleTestConfigPackage = "pkg/config/v0"

// moduleTestInstallerPackage is the generated module's installer package,
// whose generated test checks the module's database network policy.
const moduleTestInstallerPackage = "pkg/installer/v0"

// ModuleGen generates a Threeport module and type-checks it. Generated module
// code calls this repository's exported API, so a changed signature fails here.
func (Test) ModuleGen() error {
	// generate the module test
	if err := generateModuleTest(); err != nil {
		return err
	}

	// type-check the generated module, including magefiles that have no main
	if err := util.RunCommandStreamOutputInDir(
		moduleTestPath,
		"go", "vet", "./...",
	); err != nil {
		return fmt.Errorf("failed to type-check the generated module: %w", err)
	}

	// regenerate the module's swagger docs with the target generated into it
	if err := checkModuleSwaggerDocsTarget(); err != nil {
		return err
	}

	// check the module for drift from the SDK, as its CI workflow does
	if err := checkModuleDrift(); err != nil {
		return err
	}

	// build the module the way its generated CI workflow does
	if err := runModuleWorkflowStep("Build"); err != nil {
		return err
	}

	// run all of the module's tests, as its CI workflow does, including the
	// tests copied into the generated module. Type-checking does not
	// reach what they cover: the generated config abstractions have failed at
	// run time in ways that compile perfectly well.
	//
	// -count=1 because the module is regenerated on every run and some of these
	// tests reach generated code the test cache cannot see - one builds and runs
	// the generated database-migrator - so a cached pass can outlive the code it
	// was a pass for.
	if err := util.RunCommandStreamOutputInDir(
		moduleTestPath,
		"go", "test", "-count=1", "./...",
	); err != nil {
		return fmt.Errorf("failed to test the generated module: %w", err)
	}

	// remove generated files after a successful type-check
	if err := resetModuleTestDir(); err != nil {
		return err
	}

	fmt.Println("module generated and type-checked successfully")

	return nil
}

// checkModuleDrift runs 'threeport-sdk gen --check' on the generated module. It
// has to pass on a freshly generated module and fail once boilerplate is edited.
func checkModuleDrift() error {
	// resolve the binary that generated the module
	sdkBinary, err := filepath.Abs(filepath.Join("bin", "threeport-sdk"))
	if err != nil {
		return fmt.Errorf("failed to resolve the threeport-sdk binary path: %w", err)
	}

	// check the module as generated
	if err := util.RunCommandStreamOutputInDir(
		moduleTestPath,
		sdkBinary, "gen", "--check", "-c", "sdk-config.yaml",
	); err != nil {
		return fmt.Errorf("the drift check failed on a freshly generated module: %w", err)
	}

	// edit a boilerplate file
	const edited = moduleTestInstallerPackage + "/installer_gen.go"
	editedPath := filepath.Join(moduleTestPath, edited)
	original, err := os.ReadFile(editedPath)
	if err != nil {
		return fmt.Errorf("failed to read %s: %w", edited, err)
	}
	if err := os.WriteFile(editedPath, append(slices.Clone(original), "\n// edited\n"...), 0o644); err != nil {
		return fmt.Errorf("failed to edit %s: %w", edited, err)
	}

	// the check has to fail and name the file
	cmd := exec.Command(sdkBinary, "gen", "--check", "-c", "sdk-config.yaml")
	cmd.Dir = moduleTestPath
	output, checkErr := cmd.CombinedOutput()

	// restore the file for the steps that follow
	if err := os.WriteFile(editedPath, original, 0o644); err != nil {
		return fmt.Errorf("failed to restore %s: %w", edited, err)
	}

	if checkErr == nil {
		return fmt.Errorf("the drift check passed on a module with an edited boilerplate file, %s", edited)
	}
	if !strings.Contains(string(output), edited+": boilerplate file differs") {
		return fmt.Errorf("the drift check did not report the edit to %s: %w\n%s", edited, checkErr, output)
	}

	return nil
}

// runModuleWorkflowStep runs the command of a named step in the generated
// module's SDK check workflow, so a command that fails on a freshly generated
// module fails here rather than in every module's CI.
func runModuleWorkflowStep(name string) error {
	// read the generated workflow
	path := filepath.Join(moduleTestPath, ".github", "workflows", "threeport-sdk-check.yml")
	content, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("failed to read the generated SDK check workflow: %w", err)
	}
	var workflow struct {
		Jobs map[string]struct {
			Steps []struct {
				Name string `yaml:"name"`
				Run  string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(content, &workflow); err != nil {
		return fmt.Errorf("failed to parse the generated SDK check workflow: %w", err)
	}

	// run the step's command with the shell GitHub Actions uses
	for _, job := range workflow.Jobs {
		for _, step := range job.Steps {
			if step.Name != name || step.Run == "" {
				continue
			}
			if err := util.RunCommandStreamOutputInDir(moduleTestPath, "bash", "-e", "-c", step.Run); err != nil {
				return fmt.Errorf("failed to run the SDK check workflow's %s step: %w", name, err)
			}
			return nil
		}
	}

	return fmt.Errorf("the generated SDK check workflow has no %s step to run", name)
}

// controlPlaneConfigProblems returns errors when the Threeport config is
// missing or has no API endpoint for the current control plane.
func controlPlaneConfigProblems() []error {
	// read the Threeport config tptctl wrote to disk
	cfgFile := cli.DetermineThreeportConfigPath("")
	data, err := os.ReadFile(cfgFile)
	if err != nil {
		return []error{fmt.Errorf("failed to read the Threeport config: %w", err)}
	}
	// parse the Threeport config
	var threeportConfig cli.ThreeportConfig
	if err := yaml.Unmarshal(data, &threeportConfig); err != nil {
		return []error{fmt.Errorf("failed to parse the Threeport config: %w", err)}
	}

	// require a current control plane
	controlPlaneName := threeportConfig.CurrentControlPlane
	if controlPlaneName == "" {
		return []error{errors.New("current control plane must be set in the Threeport config")}
	}

	// require an API endpoint for the current control plane
	if _, err := threeportConfig.GetThreeportAPIEndpoint(controlPlaneName); err != nil {
		return []error{fmt.Errorf(
			"failed to get the API endpoint for control plane %s: %w",
			controlPlaneName, err,
		)}
	}

	return nil
}

// unmetPrerequisites joins prerequisite errors into one error named for the
// target. It returns nil when there are none.
func unmetPrerequisites(target string, problems []error) error {
	if len(problems) == 0 {
		return nil
	}

	return fmt.Errorf("%s prerequisites are not met:\n%w", target, errors.Join(problems...))
}

// checkModuleInstallPrerequisites reports missing mage or a missing API
// endpoint for the current control plane, not whether the cluster can pull images.
func checkModuleInstallPrerequisites() error {
	var problems []error

	// require mage on PATH for the build and install targets of the generated module
	if _, err := exec.LookPath("mage"); err != nil {
		problems = append(problems, errors.New("mage is not on PATH"))
	}
	// require an API endpoint for the current control plane
	problems = append(problems, controlPlaneConfigProblems()...)

	return unmetPrerequisites("module install", problems)
}

// ModuleInstall generates a Threeport module, builds its images, and installs
// it into the current control plane. It covers registration and routes that
// compiling cannot.
func (Test) ModuleInstall() error {
	// check module install prerequisites
	if err := checkModuleInstallPrerequisites(); err != nil {
		return err
	}

	// generate the module test
	if err := generateModuleTest(); err != nil {
		return err
	}

	// generate the module's swagger docs, so the API server image serves them
	if err := generateModuleSwaggerDocs(); err != nil {
		return err
	}

	// build and push module images to the development registry
	if err := util.RunCommandStreamOutputInDir(
		moduleTestPath,
		"mage", "build:allImagesDev",
	); err != nil {
		return fmt.Errorf("failed to build the module images: %w", err)
	}

	// install the module plugin where tptctl looks for it
	if err := util.RunCommandStreamOutputInDir(
		moduleTestPath,
		"mage", "install:plugin",
	); err != nil {
		return fmt.Errorf("failed to install the module plugin: %w", err)
	}
	// remove the installed plugin when the target returns
	defer removeModuleTestPlugin()

	// install tptctl from this checkout
	install := Install{}
	if err := install.Tptctl(); err != nil {
		return fmt.Errorf("failed to install tptctl: %w", err)
	}

	// the test module's hooks require an install config, so give it one. The path
	// is absolute because the plugin runs as a subprocess of tptctl
	installConfig, err := filepath.Abs(filepath.Join(moduleTestPath, "testdata", "install-config.yaml"))
	if err != nil {
		return fmt.Errorf("failed to find the test module's install config: %w", err)
	}

	// install the module with the same registry and imagePullPolicy Always
	if err := util.RunCommandStreamOutputInDir(
		moduleTestPath,
		filepath.Join(installDir(), "tptctl"),
		moduleTestBinary, "install", "--debug",
		"-r", installer.DevImageNamespace,
		"--install-config", installConfig,
	); err != nil {
		return fmt.Errorf("failed to install the module: %w", err)
	}

	// reach the module's swagger docs the way a client does, through the
	// core API
	if err := checkModuleSwaggerDocsThroughCoreApi(); err != nil {
		return err
	}

	// remove generated files after a successful install
	if err := resetModuleTestDir(); err != nil {
		return err
	}

	fmt.Println("module generated, installed and registered successfully")

	return nil
}

// removeModuleTestPlugin deletes the generated module's plugin from the tptctl
// plugin directory so later tptctl runs do not load it.
func removeModuleTestPlugin() error {
	// use THREEPORT_PLUGIN_DIR when set, otherwise the default plugin directory
	pluginDir := os.Getenv("THREEPORT_PLUGIN_DIR")
	if pluginDir == "" {
		dir, err := cli.DefaultPluginDir()
		if err != nil {
			return fmt.Errorf("failed to determine tptctl plugin directory: %w", err)
		}
		pluginDir = dir
	}

	// remove the plugin binary if present
	pluginPath := filepath.Join(pluginDir, moduleTestBinary)
	if err := os.Remove(pluginPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to remove the module test plugin %s: %w", pluginPath, err)
	}

	return nil
}

// generateModuleTest generates a module under the module test directory from
// the tracked SDK config. It does not compile the result.
func generateModuleTest() error {
	// build threeport-sdk from this checkout rather than using an installed binary
	build := Build{}
	if err := build.Sdk(); err != nil {
		return fmt.Errorf("failed to build threeport-sdk: %w", err)
	}

	// resolve the built binary for commands run in the module directory
	sdkBinary, err := filepath.Abs(filepath.Join("bin", "threeport-sdk"))
	if err != nil {
		return fmt.Errorf("failed to resolve the threeport-sdk binary path: %w", err)
	}

	// remove generated files so scaffolding is re-emitted
	if err := resetModuleTestDir(); err != nil {
		return err
	}

	// initialize a Go module whose path selects the module code path in the SDK
	if err := util.RunCommandStreamOutputInDir(
		moduleTestPath,
		"go", "mod", "init", moduleTestGoPath,
	); err != nil {
		return fmt.Errorf("failed to initialize the module test go.mod: %w", err)
	}
	// point the generated module at this checkout
	if err := util.RunCommandStreamOutputInDir(
		moduleTestPath,
		"go", "mod", "edit",
		"-require=github.com/threeport/threeport@v0.0.0",
		"-replace=github.com/threeport/threeport=../..",
	); err != nil {
		return fmt.Errorf("failed to point the module test at this checkout: %w", err)
	}

	// scaffold the API objects
	if err := util.RunCommandStreamOutputInDir(
		moduleTestPath,
		sdkBinary,
		"create",
		"-c",
		"sdk-config.yaml",
	); err != nil {
		return fmt.Errorf("failed to run threeport-sdk create for the module test: %w", err)
	}

	// put the module's install hooks in place. The SDK config names them, and
	// the generated installer imports them
	if err := copyModuleInstallHooks(); err != nil {
		return err
	}

	// add the support service fields the generator reads
	if err := addModuleSupportServices(); err != nil {
		return err
	}

	// resolve the module import before gen lists packages
	if err := util.RunCommandStreamOutputInDir(
		moduleTestPath,
		"go", "mod", "tidy",
	); err != nil {
		return fmt.Errorf("failed to resolve the module test dependencies before gen: %w", err)
	}

	// generate the boilerplate
	if err := util.RunCommandStreamOutputInDir(
		moduleTestPath,
		sdkBinary,
		"gen",
		"-c",
		"sdk-config.yaml",
	); err != nil {
		return fmt.Errorf("failed to run threeport-sdk gen for the module test: %w", err)
	}

	// copy the tracked tests into the generated package. They have to be in it
	// rather than beside it because what they cover is unexported, and they go
	// in before the tidy below so their imports are resolved with the rest.
	if err := copyModuleTestFiles(); err != nil {
		return err
	}

	// resolve generated module dependencies
	if err := util.RunCommandStreamOutputInDir(
		moduleTestPath,
		"go", "mod", "tidy",
	); err != nil {
		return fmt.Errorf("failed to resolve the module test dependencies: %w", err)
	}

	return nil
}

// addModuleSupportServices embeds the four support services on the generated widget instance.
func addModuleSupportServices() error {
	// find the generated instance type
	apiDir := filepath.Join(moduleTestPath, "pkg", "api", "v0")
	entries, err := os.ReadDir(apiDir)
	if err != nil {
		return fmt.Errorf("failed to read the generated API directory: %w", err)
	}
	var path string
	var text string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		candidate := filepath.Join(apiDir, entry.Name())
		contents, err := os.ReadFile(candidate)
		if err != nil {
			return fmt.Errorf("failed to read %s: %w", entry.Name(), err)
		}
		if strings.Contains(string(contents), "type WidgetInstance struct") {
			path = candidate
			text = string(contents)
			break
		}
	}
	if path == "" {
		return fmt.Errorf("generated WidgetInstance struct was not found")
	}
	if strings.Contains(text, "SupportServiceIngress") {
		return nil
	}

	// take the token before the quoted path when it is not the import keyword
	alias := "v0"
	const importPath = `"github.com/threeport/threeport/pkg/api/v0"`
	for _, line := range strings.Split(text, "\n") {
		if !strings.Contains(line, importPath) {
			continue
		}
		fields := strings.Fields(line)
		for i, field := range fields {
			if !strings.Contains(field, importPath) || i == 0 {
				continue
			}
			if fields[i-1] != "import" {
				alias = fields[i-1]
			}
			break
		}
		break
	}

	// insert the fields before the struct closes
	marker := "type WidgetInstance struct"
	start := strings.Index(text, marker)
	brace := strings.Index(text[start:], "{")
	if brace < 0 {
		return fmt.Errorf("WidgetInstance struct has no opening brace")
	}
	depth := 0
	end := -1
	for i := start + brace; i < len(text); i++ {
		switch text[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				end = i
			}
		}
		if end >= 0 {
			break
		}
	}
	if end < 0 {
		return fmt.Errorf("WidgetInstance struct has no closing brace")
	}
	insertion := "\n\t// The shared component workloads this instance records.\n" +
		"\t" + alias + ".SupportServiceIngress `mapstructure:\",squash\"`\n" +
		"\t" + alias + ".SupportServiceCertificates `mapstructure:\",squash\"`\n" +
		"\t" + alias + ".SupportServiceSecrets `mapstructure:\",squash\"`\n" +
		"\t" + alias + ".SupportServiceDatabase `mapstructure:\",squash\"`\n" +
		"\t" + alias + ".SupportServiceStorage `mapstructure:\",squash\"`\n" +
		"\n" +
		"\t// The cluster the shared components install on.\n" +
		"\tKubernetesRuntimeInstanceID *uint `validate:\"optional\" relationship:\"requires\"`\n"
	if err := os.WriteFile(path, []byte(text[:end]+insertion+text[end:]), 0o644); err != nil {
		return fmt.Errorf("failed to write the widget API file: %w", err)
	}

	// gofmt's working directory is the API directory
	if err := util.RunCommandStreamOutputInDir(apiDir, "gofmt", "-w", filepath.Base(path)); err != nil {
		return fmt.Errorf("failed to format the widget API file: %w", err)
	}
	return nil
}

// moduleTestHooksPackage is where the test module's install hooks go. It is the
// package the module's SDK config names.
const moduleTestHooksPackage = "pkg/installer/v0/hooks"

// copyModuleInstallHooks copies the install hooks tracked under the module
// test's testdata directory into the package the module's SDK config names.
func copyModuleInstallHooks() error {
	contents, err := os.ReadFile(filepath.Join(moduleTestPath, "testdata", "install_hooks", "hooks.go"))
	if err != nil {
		return fmt.Errorf("failed to read the module test's install hooks: %w", err)
	}

	destination := filepath.Join(moduleTestPath, moduleTestHooksPackage)
	if err := os.MkdirAll(destination, 0755); err != nil {
		return fmt.Errorf("failed to create the module test's install hooks package: %w", err)
	}
	if err := os.WriteFile(filepath.Join(destination, "hooks.go"), contents, 0644); err != nil {
		return fmt.Errorf("failed to copy the module test's install hooks: %w", err)
	}

	return nil
}

// copyModuleTestFiles copies the tests tracked under the module test's testdata
// directory into the generated packages they test.  Tests beside testdata's
// top level go in the config package, and those under testdata/installer go in
// the installer package.
func copyModuleTestFiles() error {
	testdata := filepath.Join(moduleTestPath, "testdata")
	for source, destination := range map[string]string{
		testdata:                             filepath.Join(moduleTestPath, moduleTestConfigPackage),
		filepath.Join(testdata, "installer"): filepath.Join(moduleTestPath, moduleTestInstallerPackage),
	} {
		entries, err := os.ReadDir(source)
		if err != nil {
			return fmt.Errorf("failed to read module test directory %s: %w", source, err)
		}

		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), "_test.go") {
				continue
			}
			contents, err := os.ReadFile(filepath.Join(source, entry.Name()))
			if err != nil {
				return fmt.Errorf("failed to read module test file %s: %w", entry.Name(), err)
			}
			if err := os.WriteFile(
				filepath.Join(destination, entry.Name()), contents, 0644,
			); err != nil {
				return fmt.Errorf("failed to copy module test file %s: %w", entry.Name(), err)
			}
		}
	}

	return nil
}

// resetModuleTestDir removes generated files from the module test directory,
// leaving the tracked inputs in place.
func resetModuleTestDir() error {
	// list entries in the module test directory
	entries, err := os.ReadDir(moduleTestPath)
	if err != nil {
		return fmt.Errorf("failed to read module test directory %s: %w", moduleTestPath, err)
	}

	// skip tracked inputs and remove generated paths
	for _, entry := range entries {
		if slices.Contains(moduleTestInputs, entry.Name()) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(moduleTestPath, entry.Name())); err != nil {
			return fmt.Errorf("failed to remove generated path %s: %w", entry.Name(), err)
		}
	}

	return nil
}

// Commits checks to make sure commit messages follow conventional commits
// format.
func (Test) Commits() error {
	testCommits := exec.Command(
		"test/scripts/commit-check-latest.sh",
	)

	output, err := testCommits.CombinedOutput()
	if err != nil {
		return fmt.Errorf("failed to run commit check: '%s': %w", output, err)
	}

	fmt.Println("commit check ran successfully")

	return nil
}

// Up spins up a control plane using tptctl and a local registry for testing.
func (Test) Up() error {
	testUp := exec.Command(
		"./bin/tptctl",
		"up",
		"-r",
		installer.DevImageNamespace,
		"-t",
		version.GetVersion(),
		"-n",
		"dev-0",
		"--local-registry",
	)

	output, err := testUp.CombinedOutput()
	if err != nil {
		return fmt.Errorf("failed to create test control plane: '%s': %w", output, err)
	}

	fmt.Println("local test control plane created")

	return nil
}

// Up spins up a local development environment.
func (Dev) Up() error {
	devUp := exec.Command(
		"./bin/tptdev",
		"up",
		"--auth-enabled=false",
	)

	output, err := devUp.CombinedOutput()
	if err != nil {
		return fmt.Errorf("failed to create local dev environment: '%s': %w", output, err)
	}

	fmt.Println("local dev environment ran successfully")

	return nil
}

// Down removes the local development environment.
func (Dev) Down() error {
	devDown := exec.Command(
		"./bin/tptdev",
		"down",
	)
	output, err := devDown.CombinedOutput()
	if err != nil {
		return fmt.Errorf("failed to delete local dev environment: '%s': %w", output, err)
	}

	fmt.Println("local dev environment successfully deleted")

	return nil
}

// ForwardApi forwards local port 1323 to the local dev API.
func (Dev) ForwardApi() error {
	devforwardAPI := exec.Command(
		"kubectl",
		"port-forward",
		"-n",
		"threeport-control-plane",
		"service/threeport-api-server",
		"1323:80",
	)
	output, err := devforwardAPI.CombinedOutput()
	if err != nil {
		return fmt.Errorf("failed to forward local port 1323 to local dev API: '%s': %w", output, err)
	}

	fmt.Println("local port 1323 forwarded to local dev API successfully")

	return nil
}

// ForwardCrdb forwards local port 26257 to local dev cockroach database.
func (Dev) ForwardCrdb() error {
	devforwardCrdb := exec.Command(
		"kubectl",
		"port-forward",
		"-n",
		"threeport-control-plane",
		"service/crdb",
		"26257",
	)
	output, err := devforwardCrdb.CombinedOutput()
	if err != nil {
		return fmt.Errorf("failed to forward local port 26257 to local dev cockroach database: '%s': %w", output, err)
	}

	fmt.Println("local port 26257 forwarded to local dev API successfully")

	return nil
}

// ForwardNats forwards local port 33993 to the local dev API nats server.
func (Dev) ForwardNats() error {
	devforwardNats := exec.Command(
		"kubectl",
		"port-forward",
		"-n",
		"threeport-control-plane",
		"service/nats-js",
		"4222:4222",
	)
	output, err := devforwardNats.CombinedOutput()
	if err != nil {
		return fmt.Errorf("failed to forward local port 33993 to local dev API nats server: '%s': %w", output, err)
	}

	fmt.Println("local port 33993 forwarded to local dev API nats server successfully")

	return nil
}

// ServeDocs serves the Threeport documentation locally.
func (Dev) ServeDocs() error {
	workingDir, _, err := getBuildVals()
	if err != nil {
		return fmt.Errorf("failed to get working directory: %w", err)
	}

	cmd := "mkdocs"
	args := []string{
		"serve",
		"--config-file",
		fmt.Sprintf("%s/docs/mkdocs.yml", workingDir),
	}
	if err := util.RunCommandStreamOutput(cmd, args...); err != nil {
		return fmt.Errorf("failed to serve docs locally: %w", err)
	}

	return nil
}
