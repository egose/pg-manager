# pg-manager

`pg-manager` is an API-first, server-rendered web manager for [Crunchy Data PGO](https://github.com/CrunchyData/postgres-operator) `PostgresCluster` resources. It provides one long-running Go service for Kubernetes resource management, controlled cluster actions, job status, and optional Prometheus queries. The UI uses Go `html/template`; there is no separate frontend application.

> **Caution:** Actions and deletion can interrupt database service. Read the [safety boundaries](docs/api.md#action-safety) before enabling write access.

## Features

- List, inspect, create, update, and delete `PostgresCluster` resources on clusters serving `postgres-operator.crunchydata.com/v1beta1`.
- Use one kubeconfig context or an explicit comma-separated set of contexts. Cross-context reads return partial results with per-context warnings.
- Run `switchover`, `promote-standby`, `shutdown`, and `start` actions.
- Generate a read-only preflight for a planned cross-cluster transition, with per-check results and an ordered plan for the external gates.
- Track action state in memory or an optional atomic JSON job store. Restart recovery marks unfinished jobs `interrupted` instead of resuming them.
- Browse clusters and jobs through a server-rendered UI.
- Send instant PromQL queries to an existing Prometheus-compatible API and optionally show cluster-scoped metrics on each detail page.

## Run locally

Prerequisites: Go `1.27.4`, access to a Kubernetes cluster with the PGO CRD, and suitable RBAC. Set the required administrator credentials:

```sh
export PGMANAGER__ADMIN_USERNAME=admin
export PGMANAGER__ADMIN_PASSWORD='use-a-strong-unique-password'
make run
```

Open <http://localhost:8080>. `.env.example` documents all settings; the server does not implicitly load `.env`, so export values or load the file in your shell. Out-of-cluster access uses `PGMANAGER__KUBECONFIG` with either `PGMANAGER__KUBE_CONTEXT` or an explicit comma-separated `PGMANAGER__KUBE_CONTEXTS` list. For a pod deployment, set `PGMANAGER__IN_CLUSTER=true` and use a least-privilege ServiceAccount.

The browser uses a signed HttpOnly session cookie and CSRF protection. API clients use HTTP Basic authentication with the same single admin account:

```sh
curl -u "admin:${PGMANAGER__ADMIN_PASSWORD}" \
  'http://localhost:8080/api/v1/clusters?namespace=postgres'
```

See [configuration](docs/configuration.md), [API and UI routes](docs/api.md), and [Kubernetes RBAC](docs/kubernetes-rbac.md).

## Build and verify

```sh
make build       # dist/pg-manager, with version and revision ldflags
make check       # gofmt, vet, shuffled tests, race tests, go mod verify
make docker-build
```

Run the container with the required environment and either in-cluster credentials or a readable kubeconfig:

```sh
docker run --rm -p 8080:8080 --env-file .env "pg-manager:$(cat VERSION)"
```

## Deploy to Kubernetes

The Helm chart in [`helm/main`](helm/main) uses `ghcr.io/egose/pg-manager` by default and pins the tag to the chart's `appVersion`. For your own image, push it to a registry the cluster can pull from and set `image.repository` and `image.tag` in your values. If the registry requires authentication, reference a pull Secret in `imagePullSecrets`.

Choose an existing namespace in a cluster with the Crunchy PGO `PostgresCluster` CRD installed. This example installs into `postgres` and grants read-only access there. Prepare a private env file with `PGMANAGER__ADMIN_USERNAME` and `PGMANAGER__ADMIN_PASSWORD` as `KEY=value` lines. You can also include `PGMANAGER__SESSION_SECRET` (at least 32 characters) to keep browser logins valid across restarts.

```sh
kubectl -n postgres create secret generic pg-manager-auth --from-env-file=/path/to/pg-manager-auth.env
helm upgrade --install pg-manager ./helm/main --namespace postgres --wait
kubectl -n postgres port-forward svc/pg-manager 8080:8080
```

Open <http://localhost:8080/clusters?namespace=postgres> and sign in. Set the namespace filter when using namespace-scoped RBAC; an unfiltered list requires cluster-wide permissions.

See [example values](helm/main/values-example.yaml) for overrides. A few common settings:

- **Access:** Set `rbac.namespaces` to manage named namespaces other than the release namespace. Set `rbac.writeVerbs` to the operations you need (`create`, `update`, `patch` for actions, `delete`). To reuse existing RBAC, set `rbac.create=false` and configure `serviceAccount.create` and `serviceAccount.name` as appropriate. See [Kubernetes RBAC](docs/kubernetes-rbac.md) for the permission mapping.
- **HTTPS:** Enable `ingress`, `httpRoute`, or OpenShift `route` for your controller and serve pg-manager at `/`. Set `env.PGMANAGER__SECURE_COOKIES=true` when accessing the UI over HTTPS.
- **Persistent jobs:** Set `persistence.existingClaim` to a writable PVC in the release namespace. The chart mounts it at `/var/lib/pg-manager` and uses one replica with `Recreate` updates, so upgrades briefly interrupt access.
- **Multiple Kubernetes contexts:** Use a self-contained kubeconfig, either from `kubeconfig.existingSecret` (a Secret in the release namespace with a `kubeconfig` key) or from [private Helm values](#let-helm-manage-the-kubeconfig-secret). Set `env.PGMANAGER__KUBE_CONTEXTS` to a comma-separated list; RBAC comes from the kubeconfig identities in this mode.
- **Network policy:** If you enable `networkPolicy`, set `ingressFrom` for your callers and `extraEgress` for the Kubernetes API endpoints and any Prometheus service you use. Use the API destinations and ports your CNI enforces, and adjust `dnsPeers` for your cluster.

### Let Helm manage the kubeconfig Secret

Save an override as `helm/main/values-local.secret.yaml` (gitignored). Replace the placeholder with the full kubeconfig, including its cluster endpoints, credentials, and contexts:

```yaml
kubeconfig:
  existingSecret: ''
  secretContent: |
    <paste the full kubeconfig here>
env:
  PGMANAGER__KUBE_CONTEXTS: 'gold,golddr'
```

Pass the override with `-f helm/main/values-local.secret.yaml`, or load a kubeconfig file directly with `--set-file kubeconfig.secretContent=./targets.kubeconfig`. With either method, leave `kubeconfig.existingSecret` empty. Helm creates the Secret in the release namespace. Updating the content through Helm creates a new Secret and rolls pg-manager onto it.

Helm stores the credentials in release history even when the local file is gitignored. Use `kubeconfig.existingSecret` to keep the credentials out of Helm release data.

### Use as a Helm dependency

Releases publish the chart to `oci://ghcr.io/egose/charts/pg-manager`. Add it to your parent chart's `Chart.yaml`, replacing `0.1.0` with a published release version:

```yaml
dependencies:
  - name: pg-manager
    version: '0.1.0'
    repository: oci://ghcr.io/egose/charts
```

Run `helm dependency update` from the parent chart directory. If the OCI package is private, run `helm registry login ghcr.io` first with credentials that can read the package. Configure the dependency under `pg-manager:` in the parent chart's values; for example, set `pg-manager.envSecretName` to the admin Secret in the parent release namespace.

## Production safety

Terminate TLS at a trusted ingress, enable `PGMANAGER__SECURE_COOKIES`, use strong unique admin/session secrets, and grant only required Kubernetes permissions. Run one replica: job storage has no interprocess locking or shared queue, and ephemeral sessions are process-specific. Set `PGMANAGER__JOB_STORE_PATH` on a persistent volume to retain job history; unfinished jobs are marked `interrupted` on restart and are never resumed automatically.

Deletion requires resource-name confirmation. `promote-standby` additionally requires `oldPrimaryFenced=true`, but this is an operator assertion: pg-manager only patches `spec.standby.enabled=false` and waits for Kubernetes readiness/primary pod state. It does **not** prove fencing, replication freshness, SQL writability, or GTM/DNS state, and does not automate complete cross-cluster failover.

Metrics are not collected by pg-manager. `PGMANAGER__PROMETHEUS_URL` must identify an existing Prometheus-compatible instant-query API.

## Releases

Run the **Create Release Tag** dispatch workflow. It uses `release-it` to synchronize `package.json` and `VERSION`, generates `CHANGELOG.md` through `pnpm changelog`, creates a signed release-candidate commit and annotated tag, and auto-merges the release PR. The tag triggers `@repo-toolkit/go-release` archive and reproducibility checks before publishing the GitHub release, container image, and Helm chart. See [release dispatch and local verification](docs/release-tag-dispatch.md).

## License

Apache-2.0. See [LICENSE](LICENSE).
