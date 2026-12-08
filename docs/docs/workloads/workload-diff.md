# Workload Diff

A workload diff compares a proposed manifest to the live objects of one
workload instance.  The comparison is stored on a KubernetesWorkloadDiff
record and does not change the cluster.

## Prerequisites

You need a local Threeport control plane.  Follow the
[Install Threeport Locally guide](../install/install-threeport-local.md).

Create a directory for the configs in this guide.

```bash
mkdir threeport-test
cd threeport-test
```

The command prints nothing.

## Deployment Manifest

Write a small deployment.  The manifest includes its namespace, and the
deployment runs one replica.

```bash
cat <<'EOF' > app-manifest.yaml
apiVersion: v1
kind: Namespace
metadata:
  name: app
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: app
  namespace: app
spec:
  replicas: 1
  selector:
    matchLabels:
      app: app
  template:
    metadata:
      labels:
        app: app
    spec:
      containers:
      - name: app
        image: nginx:1.27
EOF
```

The command prints nothing.

## Workload Definition

Point a Kubernetes workload definition at that file.  `YAMLDocument` on the
definition config is the path of the manifest.

```bash
cat <<'EOF' > app-workload-definition.yaml
KubernetesWorkloadDefinition:
  Name: app
  YAMLDocument: app-manifest.yaml
EOF
```

The command prints nothing.

Create the definition.

```bash
tptctl create kubernetes-workload-definition --config app-workload-definition.yaml
```

```bash
Complete: kubernetes workload definition app created
```

## Workload Instance

The workload diff names a workload instance.  Create one from the definition.
Leave the runtime unset so Threeport uses the runtime on this control plane.

```bash
cat <<'EOF' > app-workload-instance.yaml
KubernetesWorkloadInstance:
  Name: app
  KubernetesWorkloadDefinition:
    Name: app
EOF
```

The command prints nothing.

Create the instance.

```bash
tptctl create kubernetes-workload-instance --config app-workload-instance.yaml
```

```bash
Complete: kubernetes workload instance app created
```

## Reading the Workload

Read the definition.

```bash
tptctl get kubernetes-workload-definition --name app
```

```bash
NAME    AGE
app     12s
```

`AGE` is how long the definition has existed.

Read the instance.

```bash
tptctl get kubernetes-workload-instance --name app
```

```bash
NAME    WORKLOAD DEFINITION    KUBERNETES RUNTIME INSTANCE    STATUS     AGE
app     app                    threeport-dev                  Healthy    42s
```

`KUBERNETES RUNTIME INSTANCE` is the runtime on your control plane.  `STATUS`
reads `Reconciling` until the workload is running, then `Healthy`.

## Proposed Manifest

Copy the manifest and set `replicas` to 2.  Leave every other line as it is.

```bash
cat <<'EOF' > app-manifest-proposed.yaml
apiVersion: v1
kind: Namespace
metadata:
  name: app
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: app
  namespace: app
spec:
  replicas: 2
  selector:
    matchLabels:
      app: app
  template:
    metadata:
      labels:
        app: app
    spec:
      containers:
      - name: app
        image: nginx:1.27
EOF
```

The command prints nothing.

## Workload Diff

Store that manifest on a workload diff named `app-proposal`.  The workload
diff config keeps the manifest text in `YAMLDocument`.  It does not take a
file path.

```bash
cat <<'EOF' > app-proposal.yaml
KubernetesWorkloadDiff:
  Name: app-proposal
  KubernetesWorkloadInstance:
    Name: app
  YAMLDocument: |
    apiVersion: v1
    kind: Namespace
    metadata:
      name: app
    ---
    apiVersion: apps/v1
    kind: Deployment
    metadata:
      name: app
      namespace: app
    spec:
      replicas: 2
      selector:
        matchLabels:
          app: app
      template:
        metadata:
          labels:
            app: app
        spec:
          containers:
          - name: app
            image: nginx:1.27
EOF
```

The command prints nothing.

Create the workload diff.

```bash
tptctl create kubernetes-workload-diff --config app-proposal.yaml
```

```bash
Complete: kubernetes workload diff app-proposal created
```

The controller then writes `Diff`.  Read the record after `Reconciled` is
true.

```bash
tptctl get kubernetes-workload-diff --name app-proposal --output yaml
```

```yaml
KubernetesWorkloadDiff:
  Name: app-proposal
  KubernetesWorkloadInstance:
    Name: app
  YAMLDocument: |
    apiVersion: v1
    kind: Namespace
    metadata:
      name: app
    ---
    apiVersion: apps/v1
    kind: Deployment
    metadata:
      name: app
      namespace: app
    spec:
      replicas: 2
      selector:
        matchLabels:
          app: app
      template:
        metadata:
          labels:
            app: app
        spec:
          containers:
          - name: app
            image: nginx:1.27
  Diff: |
    --- live/Deployment/app/app
    +++ proposed/Deployment/app/app
    @@ -4,7 +4,7 @@
       name: app
       namespace: app
     spec:
    -  replicas: 1
    +  replicas: 2
       selector:
         matchLabels:
           app: app
  Reconciled: true
  Age: 18s
```

`YAMLDocument` is the proposed manifest.  `Diff` is a unified diff of each
live object against that proposal.  The namespace is unchanged, so it is
absent.  The only change is `replicas`.  Fields the apiserver adds on both
sides are left out.  The line numbers follow the object the apiserver
returns, and `Age` is how long the record has existed.

Replace the same workload diff to compare a new manifest.  The controller
overwrites `Diff`.

## Deploying the Proposal

Replace the workload definition to deploy the proposed manifest.  Replace
sends the whole object, so include every field you want to keep.

```bash
cat <<'EOF' > app-workload-definition-proposed.yaml
KubernetesWorkloadDefinition:
  Name: app
  YAMLDocument: app-manifest-proposed.yaml
EOF
```

The command prints nothing.

```bash
tptctl replace kubernetes-workload-definition \
  --config app-workload-definition-proposed.yaml \
  --name app
```

```bash
Complete: kubernetes workload definition app updated
```

The workload controller deploys the manifest from the definition.  The
workload diff record stays as it was.

## Removing the Proposal

Delete the workload diff.  The deployment in the cluster stays.

```bash
tptctl delete kubernetes-workload-diff --name app-proposal
```

```bash
Complete: kubernetes workload diff app-proposal deleted
```

Delete the instance and the definition when you want the deployment removed.

```bash
tptctl delete kubernetes-workload-instance --name app
```

```bash
Complete: kubernetes workload instance app deleted
```

```bash
tptctl delete kubernetes-workload-definition --name app
```

```bash
Complete: kubernetes workload definition app deleted
```
