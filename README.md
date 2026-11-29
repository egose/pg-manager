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

## Production safety

Terminate TLS at a trusted ingress, enable `PGMANAGER__SECURE_COOKIES`, use strong unique admin/session secrets, and grant only required Kubernetes permissions. Run one replica: job storage has no interprocess locking or shared queue, and ephemeral sessions are process-specific. Set `PGMANAGER__JOB_STORE_PATH` on a persistent volume to retain job history; unfinished jobs are marked `interrupted` on restart and are never resumed automatically.

Deletion requires resource-name confirmation. `promote-standby` additionally requires `oldPrimaryFenced=true`, but this is an operator assertion: pg-manager only patches `spec.standby.enabled=false` and waits for Kubernetes readiness/primary pod state. It does **not** prove fencing, replication freshness, SQL writability, or GTM/DNS state, and does not automate complete cross-cluster failover.

Metrics are not collected by pg-manager. `PGMANAGER__PROMETHEUS_URL` must identify an existing Prometheus-compatible instant-query API.

## Releases

Run the **Create Release Tag** dispatch workflow. It uses `release-it` to synchronize `package.json` and `VERSION`, generates `CHANGELOG.md` through `pnpm changelog`, creates a signed release-candidate commit and annotated tag, and auto-merges the release PR. The tag triggers `@repo-toolkit/go-release` archive and reproducibility checks before GitHub release and GHCR publication. See [release dispatch and local verification](docs/release-tag-dispatch.md).

## License

Apache-2.0. See [LICENSE](LICENSE).
