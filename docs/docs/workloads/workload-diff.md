# Workload Diff

A workload diff compares a proposed manifest to the live objects of one
workload instance.  The comparison is stored on a KubernetesWorkloadDiff
record and does not change the cluster.

## Prerequisites

You need a local Threeport control plane.  Follow the
[Install Threeport Locally guide](../install/install-threeport-local.md).

## Deployment Manifest

Store the deployment in `MANIFEST`.  The manifest includes its namespace,
and the deployment runs one replica.

```bash
~$ MANIFEST=$(cat <<EOF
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
)
```

Write `MANIFEST` to the file the definition reads.  A definition config
takes that path in `YAMLDocument`.

```bash
~$ cat <<EOF > app-manifest.yaml
$MANIFEST
EOF
```

## Workload Definition

Create the Kubernetes workload definition from that file.

```bash
~$ tptctl create kubernetes-workload-definition --stdin <<EOF
KubernetesWorkloadDefinition:
  Name: app
  YAMLDocument: app-manifest.yaml
EOF
Complete: kubernetes workload definition app created
```

## Workload Instance

The workload diff names a workload instance.  Create one from the definition.
Leave the runtime unset so Threeport uses the runtime on this control plane.

```bash
~$ tptctl create kubernetes-workload-instance --stdin <<EOF
KubernetesWorkloadInstance:
  Name: app
  KubernetesWorkloadDefinition:
    Name: app
EOF
Complete: kubernetes workload instance app created
```

## Reading the Workload

Read the definition.

```bash
~$ tptctl get kubernetes-workload-definition --name app
NAME    AGE
app     12s
```

`AGE` is how long the definition has existed.

Read the instance.

```bash
~$ tptctl get kubernetes-workload-instance --name app
NAME    WORKLOAD DEFINITION    KUBERNETES RUNTIME INSTANCE    STATUS     AGE
app     app                    threeport-dev                  Healthy    42s
```

`KUBERNETES RUNTIME INSTANCE` is the runtime on your control plane.  `STATUS`
reads `Reconciling` until the workload is running, then `Healthy`.

## Proposed Manifest

Set `replicas` to 2 in `MANIFEST`.  Leave every other line as it is.

```bash
~$ MANIFEST=${MANIFEST/replicas: 1/replicas: 2}
```

Indent that manifest into `YAMLDOCUMENT` for the workload diff.

```bash
~$ YAMLDOCUMENT=$(printf '%s\n' "$MANIFEST" | sed 's/^/    /')
```

## Workload Diff

Store `YAMLDOCUMENT` on a workload diff named `app-proposal`.  The field is
the manifest text.

```bash
~$ tptctl create kubernetes-workload-diff --stdin <<EOF
KubernetesWorkloadDiff:
  Name: app-proposal
  KubernetesWorkloadInstance:
    Name: app
  YAMLDocument: |
$YAMLDOCUMENT
EOF
Complete: kubernetes workload diff app-proposal created
```

The controller then writes `Diff`.  Read the record after `Reconciled` is
true.

```bash
~$ tptctl get kubernetes-workload-diff --name app-proposal --output yaml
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

Write the updated `MANIFEST` to the same file, then replace the definition.
Replace sends the whole object, so the config keeps every field.

```bash
~$ cat <<EOF > app-manifest.yaml
$MANIFEST
EOF
```

```bash
~$ tptctl replace kubernetes-workload-definition --name app --stdin <<EOF
KubernetesWorkloadDefinition:
  Name: app
  YAMLDocument: app-manifest.yaml
EOF
Complete: kubernetes workload definition app updated
```

The workload controller deploys the manifest from the definition.  The
workload diff record stays as it was.

## Removing the Proposal

Delete the workload diff.  The deployment in the cluster stays.

```bash
~$ tptctl delete kubernetes-workload-diff --name app-proposal
Complete: kubernetes workload diff app-proposal deleted
```

Delete the instance and the definition when you want the deployment removed.

```bash
~$ tptctl delete kubernetes-workload-instance --name app
Complete: kubernetes workload instance app deleted
```

```bash
~$ tptctl delete kubernetes-workload-definition --name app
Complete: kubernetes workload definition app deleted
```
