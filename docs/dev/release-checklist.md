# Threeport Release Checklist

## Minor Version Release

### Pre Release

- [ ] Ensure all planned changes are merged into minor release branch and pulled
  locally
- [ ] Ensure `mage dev:generateSwaggerDocs` has been run to update version in Swagger
  docs.
- [ ] Run local e2e tests as documented in [testing docs](testing.md)
- [ ] Pull latest changes for release branch, build tptctl and container images,
  test manually using Threeport user doc guides.  Ensure guides work as
  documented.  Copy-paste commands from docs to verify correctness.
- [ ] Make any needed updates to Threeport user-docs and open PR to stage the
  docs changes to be released right after Threeport release is cut.  Include
  version update to install guides as needed.
- [ ] Open PR to merge release branch into main.  Merge once all tests pass.

### Release

- [ ] Cut release as documented in [Release doc](release.md)

### Post Release

Examples below are for when version v0.4.0 was just released.  Adjust
versions as needed for future releases.

- [ ] Check Releases page to ensure all assets and changelog exist and are
  correct.
- [ ] Check all container images have been successfully released in Packages.
  Pay particular attention to any new controllers that were added with the
  latest release.
- [ ] Install latest released tptctl version locally and run manual tests again
  using release container images.  As with pre-release testing, follow guides in
  Threeport user docs to ensure commands work as documented.  Run `tptctl
  version` against the control plane and check that the server version matches
  the client version, with no mismatch warning.
- [ ] Create release branch for next release.
  ```bash
  git checkout main
  git pull origin main
  git checkout -b 0.5
  git push origin 0.5
  ```
- [ ] Create new PR branch from release branch.
  ```bash
  git checkout -b 0.5-version-updates
  ```
- [ ] Update the base branch check in `.github/workflows/base-branch.yml`.  In this
  example we just need to replace `0.4` with `0.5`.
  ```bash
  git add .
  git commit -s -m "ci: update base branch check for 0.5 release branch"
  ```
- [ ] Update version to mark as development.
  ```bash
  echo "v0.5.0-dev" > internal/version/version.txt
  git add .
  git commit -s -m "dev: update version for development"
  ```
- [ ] Update Go to latest stable version.  Start by updating Go version locally.  Then,
  update project Go version with:
  ```bash
  go mod edit -go=[latest go version]
  go mod tidy
  ```
- [ ] If the Go version is updated, also update the `go-version` in the `.github/workflows`
  that declare it as well as the base images for the Dockerfiles for each
  Threeport component.
- [ ] Update Go dependencies.
  ```bash
  go get -u ./...
  go mod tidy
  git add .
  git commit -s -m "chore: update go version and dependencies"
  ```
- [ ] Re-build and test to make sure the dependency updates didn't break
  anything obvious.  Generated code should not change; if `git diff` shows
  changes, commit them.  `go install tool` reinstalls mage and ginkgo at the
  versions now pinned in `go.mod`.
  ```
  go install tool
  mage install:sdk
  mage dev:generate
  git diff --exit-code
  mage test:unit
  mage test:race
  mage test:moduleGen
  ```
  Then build everything from source, stand up a local control plane and run
  the end-to-end and integration tests against it:
  ```
  mage test:e2e local false
  THREEPORT_CONFIG=/tmp/e2e-threeport-config.yaml mage test:integration
  mage test:e2eClean
  ```
- [ ] Update `SupportedKubernetesVersions` and `DefaultKubernetesVersion` in
  `pkg/api/v0/kubernetes_version.go` if a newer Kubernetes minor version is
  available for new clusters on all three cloud providers:
  - EKS: in standard support.
  - GKE: in both the REGULAR and STABLE release channels.  Stable usually
    trails the upstream release by several months.
  - OKE: as a supported (not preview) version with both control plane and node
    images.  Oracle may release a control plane version before its node images,
    and Pulumi fails on `tptctl up` if either is missing.  The "Quick Create"
    cluster feature in the OCI web UI shows which versions have both.

  If any provider doesn't offer it yet, leave the versions as they are.  When
  updating, also update tests that hardcode the versions.
- [ ] Update the `kindest/node` image used for local control planes, set by
  `kindImage` in `internal/provider/kind.go`.  Use an image built for the
  version of `sigs.k8s.io/kind` in `go.mod`, pinned by its `@sha256` digest as
  kind's release notes advise.  The default image for that version is the
  `Image` constant in its source:
  ```
  grep Image "$(go list -m -f '{{.Dir}}' sigs.k8s.io/kind)/pkg/apis/config/defaults/image.go"
  ```
- [ ] Update container image version to the latest stable version for CockroachDB and NATS in
  installer.
- [ ] Update `PULUMI_VERSION` in the root `Dockerfile` to match the version of
  the `github.com/pulumi/pulumi/sdk/v3` dependency in `go.mod`.  The
  `pulumi-bin` stage it feeds is what the `release-pulumi` target layers into
  the aws, gcp and oci controller images.
- [ ] Update the `pulumi-aws`, `pulumi-gcp` and `pulumi-oci` provider SDKs in
  `go.mod` to the latest release of each provider's newest major version, as
  long as it requires a `pulumi/sdk/v3` version no newer than the one already
  in `go.mod`.  If the newest major needs a newer `pulumi/sdk/v3`, use the
  newest major that doesn't, so the SDK stays matched to `PULUMI_VERSION` in
  the Dockerfile.  To list a provider major's releases, and see the
  `pulumi/sdk/v3` version a release requires:
  ```
  go list -m -versions github.com/pulumi/pulumi-aws/sdk/v7
  go mod download -json github.com/pulumi/pulumi-aws/sdk/v7@v7.56.0 \
    | sed -n 's/.*"GoMod": "\(.*\)",/\1/p' | xargs grep pulumi/sdk/v3
  ```
  If `go list` prints the module path with no versions after it, that major
  doesn't exist yet.  A new major changes the module path, so update the
  imports in `internal/provider` as well.  A new major can also change how
  existing stacks are updated, so before releasing, re-run the stack of a
  cluster created by the previous release on each cloud and check that
  nothing is unexpectedly changed or replaced.
- [ ] Once all changes are committed, push PR branch
  ```bash
  git push origin 0.5-version-updates
  ```
- [ ] Open PR for 0.5-version-updates branch to merge into 0.5 base.
- [ ] Merge dependabot PRs into release branch.  Close any irrelevant dependabot
  PRs.

