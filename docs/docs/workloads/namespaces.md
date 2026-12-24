# Namespaces

When deploying workloads, Threeport can manage Kubernetes namespaces for you.
This is the recommended approach.

## Prerequisites

For this guide you will need a Threeport control plane installed.  Follow the
[Install Threeport Locally guide](../install/install-threeport-local.md) to install a local
control plane.

## Unmanaged Namespaces

If you do not want Threeport to manage Kubernetes namespaces for you, you will
need to include the Namespace resource in the kubernetes workload definition's
`YAMLDocument` that provides the manifest of Kubernetes resources.

To demonstrate, create a work space on your local file system.

```bash
mkdir threeport-test
cd threeport-test
```

Create a very simple Kubernetes manifest to deploy a pod into a namespace.

```bash
cat <<EOF > unmanaged-nginx-manifest.yaml
apiVersion: v1
kind: Namespace
metadata:
  name: test-nginx
---
apiVersion: v1
kind: Pod
metadata:
  name: nginx
  namespace: test-nginx
spec:
  containers:
  - name: nginx
    image: docker.io/library/nginx:1.14.2
    ports:
    - containerPort: 80
EOF
```

This Kubernetes manifest includes a Namespace resource and the Pod resource must
have its `metadata.namespace` set to the same namespace.  This is an example of
the user managing the namespace, not Threeport.

Next we'll need workload configs for Threeport.  Let's create the
KubernetesWorkloadDefinition.

```bash
cat <<EOF > unmanaged-nginx-workload-definition.yaml
KubernetesWorkloadDefinition:
  Name: unmanaged-nginx
  YAMLDocument: unmanaged-nginx-manifest.yaml
EOF
```

And a KubernetesWorkloadInstance.

```bash
cat <<EOF > unmanaged-nginx-workload-instance-0.yaml
KubernetesWorkloadInstance:
  Name: unmanaged-nginx-0
  KubernetesWorkloadDefinition:
    Name: unmanaged-nginx
EOF
```

Now let's create those workload resources.

```bash
tptctl create kubernetes-workload-definition -c unmanaged-nginx-workload-definition.yaml
tptctl create kubernetes-workload-instance -c unmanaged-nginx-workload-instance-0.yaml
```

We can now see the objects we created in Threeport.

```bash
tptctl get workloads
```

You should see the following output.

```bash
NAME                 WORKLOAD DEFINITION     WORKLOAD INSTANCE      KUBERNETES RUNTIME INSTANCE     STATUS       AGE
unmanaged-nginx      unmanaged-nginx         unmanaged-nginx-0      threeport-dev                   Healthy      42s
```

If you have [kubectl](https://kubernetes.io/docs/tasks/tools/) installed, you
can see the pod resource in Kubernetes as well.

```bash
kubectl get po -n test-nginx
```

Now let's attempt to create a second instance of this workload.  We'll create a
second kubernetes workload instance that references the same kubernetes workload definition.

```bash
cat <<EOF > unmanaged-nginx-workload-instance-1.yaml
KubernetesWorkloadInstance:
  Name: unmanaged-nginx-1
  KubernetesWorkloadDefinition:
    Name: unmanaged-nginx
EOF
```

When you create the kubernetes workload instance you will get an error.

```bash
tptctl create kubernetes-workload-instance -c unmanaged-nginx-workload-instance-1.yaml
```

This is because the kubernetes workload definition for this instance contains a namespace.
Another namespace with the same name cannot be created in Kubernetes so a new,
distinct workload using this manifest is impossible.

In order to create multiple workload instances in a Kubernetes runtime from a
single definition, use managed namespaces in Threeport.

## Managed Namespaces

The recommended approach is to use managed namespaces in Threeport.

To demonstrate, create a very simple Kubernetes manifest to deploy a pod.

```bash
cat <<EOF > managed-nginx-manifest.yaml
apiVersion: v1
kind: Pod
metadata:
  name: nginx
spec:
  containers:
  - name: nginx
    image: docker.io/library/nginx:1.14.2
    ports:
    - containerPort: 80
EOF
```

This Kubernetes manifest includes only the Pod resource without any reference to
a namespace.  In this case, Threeport will manage the namespace for you so you
don't need to include the Namespace resource.

Next we'll need workload configs for Threeport.  Let's create the
KubernetesWorkloadDefinition.

```bash
cat <<EOF > managed-nginx-workload-definition.yaml
KubernetesWorkloadDefinition:
  Name: managed-nginx
  YAMLDocument: managed-nginx-manifest.yaml
EOF
```

And a KubernetesWorkloadInstance.

```bash
cat <<EOF > managed-nginx-workload-instance-0.yaml
KubernetesWorkloadInstance:
  Name: managed-nginx-0
  KubernetesWorkloadDefinition:
    Name: managed-nginx
EOF
```

Now let's create those workload resources.

```bash
tptctl create kubernetes-workload-definition -c managed-nginx-workload-definition.yaml
tptctl create kubernetes-workload-instance -c managed-nginx-workload-instance-0.yaml
```

List the Threeport workloads.

```bash
tptctl get workloads
```

You should see the following output.

```bash
NAME                 WORKLOAD DEFINITION     WORKLOAD INSTANCE      KUBERNETES RUNTIME INSTANCE     STATUS       AGE
unmanaged-nginx      unmanaged-nginx         unmanaged-nginx-0      threeport-dev-0                 Healthy      2h36m34s
managed-nginx        managed-nginx           managed-nginx-0        threeport-dev-0                 Healthy      1m22s
```

If you have [kubectl](https://kubernetes.io/docs/tasks/tools/) installed, you
can query the namespaces and see a new namespace has been created.

```bash
kubectl get ns
```

There will be a new namespace called something like
`managed-nginx-0-4g0i0kshyu`.  Yours will be slightly different because
Threeport puts a random suffix on the namespace name.  This namespace is where
the nginx pod is running.

Now we can create a second instance of this workload.  We'll create a
second kubernetes workload instance that references the same kubernetes workload definition.

```bash
cat <<EOF > managed-nginx-workload-instance-1.yaml
KubernetesWorkloadInstance:
  Name: managed-nginx-1
  KubernetesWorkloadDefinition:
    Name: managed-nginx
EOF
```

And you can now successfully create a second instance.

```bash
tptctl create kubernetes-workload-instance -c managed-nginx-workload-instance-1.yaml
```

Now you can list Threeport workloads again.

```bash
tptctl get workloads
```

You should see the following:

```bash
NAME                 WORKLOAD DEFINITION     WORKLOAD INSTANCE      KUBERNETES RUNTIME INSTANCE     STATUS       AGE
unmanaged-nginx      unmanaged-nginx         unmanaged-nginx-0      threeport-dev-0                 Healthy      2h45m35s
managed-nginx        managed-nginx           managed-nginx-0        threeport-dev-0                 Healthy      10m22s
managed-nginx        managed-nginx           managed-nginx-1        threeport-dev-0                 Healthy      2m58s
```

Notice there are two instances of the `managed-nginx` workload derived from the
same kubernetes workload definition.

You can also re-check the namespaces in your cluster.

```bash
kubectl get ns | grep nginx
```

You should see results similar to this:

```bash
managed-nginx-0-4g0i0kshyu   Active   8m5s
managed-nginx-1-5nuxe87le3   Active   42s
test-nginx                   Active   163m
```

In this way, using managed namespaces, you are free to deploy as many workload
instances to a Kubernetes cluster from a common kubernetes workload definition as you wish.
When using unmanaged namespaces you are limited to one kubernetes workload instance per
kubernetes workload definition in a single Kubernetes runtime instance.

## Shared Namespaces

By default, each kubernetes workload instance has a namespace of its own.  To
deploy a second workload into the namespace of an existing one, name the existing
instance in `NamespaceKubernetesWorkloadInstance`.

```yaml
KubernetesWorkloadInstance:
  Name: nginx-sidekick
  KubernetesWorkloadDefinition:
    Name: nginx-sidekick
  NamespaceKubernetesWorkloadInstance:
    Name: managed-nginx-0
```

A helm workload instance can join a namespace in the same way.  Leave its
`ReleaseNamespace` unset, since the owner's namespace is used.

```yaml
HelmWorkloadInstance:
  Name: nginx-metrics
  HelmWorkloadDefinition:
    Name: nginx-metrics
  NamespaceKubernetesWorkloadInstance:
    Name: managed-nginx-0
```

The named kubernetes workload instance owns the namespace:

* It can't be deleted while another instance deploys into its namespace.  Delete
  the other instances first.
* Deleting one of the other instances leaves the namespace in place.

The following rules apply to the instance that joins a namespace:

* It must run in the same Kubernetes runtime instance as the owner.
* The owner must have a namespace of its own, not one it joined.
* Its manifests or helm chart must not include a Namespace resource.
* It can only join a namespace when it's created.

Two workloads in one namespace can't both have a resource of the same kind and
name.  Threeport leaves the existing resource unchanged and records an event on
the instance that tried to deploy the second one.  A kubernetes workload instance
that joins a namespace is also refused a resource that already exists and wasn't
deployed by Threeport, such as one created with `kubectl`.

Workloads can also end up in one namespace because they use the same name for it,
such as a helm workload instance with a `ReleaseNamespace` that a kubernetes
workload definition includes.  When you delete one of these workloads, Threeport
leaves the namespace in place while another workload in the same Kubernetes
runtime instance uses it.  The namespace is deleted with the last workload that
uses it.

## Summary

In this guide you have seen how to use managed namespaces in Threeport and the
utility they provide in allowing you to deploy as many workload instances from a
single kubernetes workload definition to a single Kubernetes runtime instance as you like.

Clean up.

```bash
cd ../
rm -rf threeport-test
```
