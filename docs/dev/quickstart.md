## Quickstart

In order to run a local development control plane of threeport, you'll need the
following installed:

* [docker](https://docs.docker.com/get-docker/)
* [kind](https://kind.sigs.k8s.io/)
* [kubectl](https://kubernetes.io/docs/reference/kubectl/)

The following will also need to be installed locally for the relevant development
operations:

* [NATS CLI](https://github.com/nats-io/natscli) for interacting with NATS
  messages used by the control plane.

[mage](https://magefile.org/), which runs this repo's build and test targets,
and [ginkgo](https://onsi.github.io/ginkgo/), which runs the end-to-end tests,
are pinned in `go.mod` as Go tools.  Install them from the root of this repo:

```bash
go install tool
```

This installs the versions pinned in `go.mod` into `$GOBIN` (or
`$GOPATH/bin`, `~/go/bin` by default), which must be on your `PATH`.  Run it
again after `go.mod` changes to pick up new versions.

The swag CLI doesn't need to be installed: `mage dev:generateSwaggerDocs` runs
the version pinned in `go.mod` through `go tool`.

Note: run every command in this guide, including all mage targets, from the
root of this repo.

First, check out the branch you'll be working from - generally the latest
release branch (currently `0.7`), or a feature branch checked out from it if
you're working on a contribution.  Then install the `tptctl` CLI by building
it from that branch's source with mage.  This ensures `tptctl` matches the
code you're working on:

```bash
mage install:tptctl
```

This prints the exact path it installed to, e.g. `tptctl binary installed
and available at /home/you/go/bin/tptctl`.  Check the install with `tptctl
version --client`, which prints only the version of `tptctl` and needs no
control plane.  Plain `tptctl version` also asks the current control plane in
your Threeport config for its version, and exits 1 if that control plane can't
be reached.  If `tptctl version --client` fails with "command not found"
afterward, that directory isn't on your `PATH` - add it, using the directory
from your own command's output (not copied verbatim):

```bash
export PATH="$PATH:/home/you/go/bin"
```

Add that line to your shell profile (e.g. `~/.zshrc` or `~/.bashrc`) to
persist it across sessions.

Create a local container registry.  This mage target runs a local docker
container to serve as the container registry, so we don't have to wait for
images to be pushed to - and pulled from - a remote registry.

```bash
mage dev:localRegistryUp
```

Build all Threeport control plane images and push them to the local registry:

```bash
mage build:allImagesDev
```

Install Threeport from the newly built images.  `--name` is an arbitrary name
you choose for this control plane instance.  `--control-plane-image-tag` must
match the tag `mage build:allImagesDev` just pushed to the registry - that tag
comes from `internal/version/version.txt` (the same file
`mage build:allImagesDev` reads via `version.GetVersion()`), so rather than
hardcoding a version that will go stale as this branch is synced with new
releases, read it from that file.  `--control-plane-image-namespace` is always
`localhost:5001` for this local-registry workflow:

```bash
CONTROL_PLANE_NAME=dev-0  # an arbitrary name for the Threeport installation
CONTROL_PLANE_IMAGE_NAMESPACE=localhost:5001
CONTROL_PLANE_IMAGE_TAG=$(cat internal/version/version.txt)

tptctl up \
  --name "$CONTROL_PLANE_NAME" \
  --provider kind \
  --auth-enabled=false \
  --local-registry \
  --control-plane-image-namespace "$CONTROL_PLANE_IMAGE_NAMESPACE" \
  --control-plane-image-tag "$CONTROL_PLANE_IMAGE_TAG"
```

This will start a local kind cluster and install the control plane.  You can now
make calls to the API server.

These images are built from your working tree and tagged with the version in
`version.txt`.  They are not Head builds: local builds do not set `HEAD_COMMIT`.
To run published images of a commit on a release branch instead, see [Head
builds](head-builds.md).

Call the API.  Note this is a different port than the local container registry
(`localhost:5001`).  A local control plane serves its API on an unprivileged
port: `8080` without auth, as installed above, and `8443` with it.  `--api-port`
chooses a different one, and whichever is in use is recorded as `apiserver` in
`~/.threeport/config.yaml`:

```bash
curl localhost:8080/swagger/index.html
```

Uninstall the local dev control plane:

```bash
tptctl down --name "$CONTROL_PLANE_NAME"
```

Stop and remove the local container registry:

```bash
mage dev:localRegistryDown
```

