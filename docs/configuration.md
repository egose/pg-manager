# Configuration

All settings are environment variables with the `PGMANAGER__` prefix. `.env.example` is a template only; pg-manager does not implicitly load it.

| Variable                              | Required | Default | Description                                                                                                                                                |
| ------------------------------------- | -------- | ------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `PGMANAGER__ADMIN_USERNAME`           | Yes      | None    | Username for the single admin account used by UI and API.                                                                                                  |
| `PGMANAGER__ADMIN_PASSWORD`           | Yes      | None    | Password for that account. Use a strong unique secret.                                                                                                     |
| `PGMANAGER__LISTEN_ADDRESS`           | No       | `:8080` | HTTP listen address.                                                                                                                                       |
| `PGMANAGER__KUBECONFIG`               | No       | Empty   | Kubeconfig path for out-of-cluster access.                                                                                                                 |
| `PGMANAGER__KUBE_CONTEXT`             | No       | Empty   | One selected kubeconfig context; empty uses its `current-context` when `KUBE_CONTEXTS` is also empty.                                                      |
| `PGMANAGER__KUBE_CONTEXTS`            | No       | Empty   | Explicit comma-separated kubeconfig contexts. Each context gets its own client and credentials. Cannot be combined with `KUBE_CONTEXT` or in-cluster mode. |
| `PGMANAGER__IN_CLUSTER`               | No       | `false` | When `true`, use pod ServiceAccount/in-cluster configuration; do not combine with kubeconfig/context settings.                                             |
| `PGMANAGER__SESSION_SECRET`           | No       | Empty   | Browser session signing secret (at least 32 characters when set). Empty generates an ephemeral value at startup.                                           |
| `PGMANAGER__SECURE_COOKIES`           | No       | `false` | Set `true` behind HTTPS so session cookies are sent only over secure connections.                                                                          |
| `PGMANAGER__PROMETHEUS_URL`           | No       | Empty   | Existing Prometheus-compatible instant-query API base URL. Empty disables the integration.                                                                 |
| `PGMANAGER__PROMETHEUS_QUERY`         | No       | `pg_up` | Default PromQL instant query.                                                                                                                              |
| `PGMANAGER__PROMETHEUS_CLUSTER_QUERY` | No       | Empty   | PromQL template for the cluster detail metrics view. Requires `PROMETHEUS_URL` and all three cluster placeholders.                                         |
| `PGMANAGER__KUBE_TIMEOUT`             | No       | `15s`   | Timeout for each outbound Kubernetes API request, expressed as a positive Go duration.                                                                     |
| `PGMANAGER__ACTION_TIMEOUT`           | No       | `5m`    | Maximum action wait time, expressed as a positive Go duration such as `30s` or `5m`.                                                                       |
| `PGMANAGER__JOB_STORE_PATH`           | No       | Empty   | Absolute path for atomic JSON job history. Empty uses memory only. Use a persistent volume and one writer.                                                 |

The admin variables must both be set; there is no anonymous admin fallback and no multi-user identity provider. The same credential authenticates browser login and API HTTP Basic requests.

An ephemeral session secret invalidates existing browser sessions at restart. Set a stable secret when that behavior is undesirable. Session persistence is independent of job-history persistence.

When `PGMANAGER__JOB_STORE_PATH` is empty, jobs remain in memory and disappear at restart. When set, pg-manager atomically replaces an owner-readable JSON snapshot after job changes, retaining up to 1000 jobs and their idempotency keys. Snapshots larger than 64 MiB are rejected before replacing the last saved snapshot. Unfinished jobs are marked `interrupted` at shutdown or startup recovery; they are not resumed. The store has no interprocess locking, so run only one writer.

With multiple contexts, unfiltered cluster lists query every configured context and return available results plus per-context warnings. Object-specific reads, writes, and actions require the `context` query parameter so identically named resources cannot be confused. A filtered list can also select one context. Readiness succeeds when at least one configured Kubernetes API is reachable; individual list warnings reveal unavailable contexts.

`PGMANAGER__ACTION_TIMEOUT` limits waiting/reporting, not Kubernetes reconciliation. Timing out does not roll back an action.

## Cluster-scoped metrics

Set `PGMANAGER__PROMETHEUS_CLUSTER_QUERY` to add a **Metrics for this cluster** link to each cluster detail page. Use `{{context}}`, `{{namespace}}`, and `{{name}}` where the three query label values belong. Each placeholder expands to a quoted PromQL string; omit quotes around the placeholder itself. The label names and values must match your metrics pipeline, including the configured kubeconfig context name or `in-cluster` for the in-cluster identity.

```sh
export PGMANAGER__PROMETHEUS_CLUSTER_QUERY='pg_up{kube_context={{context}},namespace={{namespace}},postgrescluster={{name}}}'
```

This query must return an instant vector and is evaluated only after the selected `PostgresCluster` can be read. The general `/metrics` page and API query endpoint continue to use `PGMANAGER__PROMETHEUS_QUERY` by default.

## Production checklist

- Terminate TLS at a trusted ingress and set `PGMANAGER__SECURE_COOKIES=true`.
- Inject admin and session secrets through a secret manager; do not bake them into the image or commit `.env`.
- Use a dedicated ServiceAccount and least-privilege [RBAC](kubernetes-rbac.md), preferably scoped to required namespaces.
- Run one replica: the JSON store has no interprocess locking or shared queue, and ephemeral sessions are process-specific.
- Mount a persistent volume writable by UID/GID 1000 when using `PGMANAGER__JOB_STORE_PATH`; the container provides `/var/lib/pg-manager` with mode `0700`.
- Set `PGMANAGER__PROMETHEUS_URL` only when instant-query forwarding is needed, and protect access to the Prometheus service.
- Keep the default local HTTP cookie setting only for local development.

Minimal local environment:

```sh
export PGMANAGER__ADMIN_USERNAME=admin
export PGMANAGER__ADMIN_PASSWORD='replace-with-a-strong-unique-password'
export PGMANAGER__KUBECONFIG="$HOME/.kube/config"
export PGMANAGER__KUBE_CONTEXT=my-context
make run
```
