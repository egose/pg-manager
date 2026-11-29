# Kubernetes RBAC

pg-manager needs permission to manage Crunchy PGO `PostgresCluster` objects and to read pods while observing readiness/primary state. It does not need PostgreSQL credentials or broad cluster-admin access. PGO's own controller RBAC is separate.

## Single-namespace example

This example grants all pg-manager operations in namespace `postgres`. Omit `create`, `update`, `patch`, or `delete` if the corresponding write operation is not needed.

```yaml
apiVersion: v1
kind: ServiceAccount
metadata:
  name: pg-manager
  namespace: postgres
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: pg-manager
  namespace: postgres
rules:
  - apiGroups: ['postgres-operator.crunchydata.com']
    resources: ['postgresclusters']
    verbs: ['get', 'list', 'create', 'update', 'patch', 'delete']
  - apiGroups: ['']
    resources: ['pods']
    verbs: ['get', 'list']
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: pg-manager
  namespace: postgres
subjects:
  - kind: ServiceAccount
    name: pg-manager
    namespace: postgres
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: Role
  name: pg-manager
```

Set `PGMANAGER__IN_CLUSTER=true` and run the Deployment with:

```yaml
spec:
  template:
    spec:
      serviceAccountName: pg-manager
```

For multiple namespaces, prefer equivalent Roles and RoleBindings in each authorized namespace. If unfiltered cross-namespace listing is required, a ClusterRole/ClusterRoleBinding may be necessary; that materially increases blast radius. A `Role` does not permit cluster-wide list requests, so use the UI/API namespace filter with namespace-scoped credentials.

## Operation mapping

- List/get/create/update/delete require the matching verbs on `postgresclusters`. Updates also need `get` to verify the current resource version and action-owned settings.
- Actions require `get` and `patch` on `postgresclusters` and `list` on the namespace's pods. A pod list must succeed before the action submits its patch, and subsequent pod reads are used to observe settling.
- Failover preflight performs read operations plus `SelfSubjectAccessReview` checks for `patch` on both source and target; the review itself does not modify the clusters.
- Readiness and primary-pod observation require read access to `pods` in the same namespace.
- `dryRun=server` still reaches Kubernetes admission and therefore needs the permissions required by the corresponding live write.

No Secret, ConfigMap, node, or cluster-admin permissions are required by the contract described here. Add permissions only for a demonstrated PGO/version-specific need, and keep them namespace-scoped where possible.

Before resource operations, pg-manager creates Kubernetes `SelfSubjectAccessReview` objects to check its own access. Standard Kubernetes installations grant this to authenticated users through the built-in basic-user ClusterRole. If that default grant has been removed, explicitly allow `create` on cluster-scoped `selfsubjectaccessreviews.authorization.k8s.io` with a carefully bound ClusterRole.

Out-of-cluster mode uses identities from `PGMANAGER__KUBECONFIG`. Each context in `PGMANAGER__KUBE_CONTEXT` or `PGMANAGER__KUBE_CONTEXTS` needs equivalent permissions in its own cluster. A token valid in one cluster is not assumed to work in another. The `context` request selector chooses only among explicitly configured clients and never bypasses Kubernetes authorization.
