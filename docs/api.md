# API and UI

## Authentication and selection

Use HTTP Basic authentication with the configured admin username and password for `/api/v1` requests. Browser routes use the signed HttpOnly login session; state-changing browser forms also require CSRF protection. Use HTTPS in production before sending either form of credential.

Cluster endpoints accept at most one `context` query parameter. With one configured context it is optional; when `PGMANAGER__KUBE_CONTEXTS` configures multiple contexts, object-specific reads, creates, updates, deletes, and actions require it. An unfiltered list queries all configured contexts, while `?context=name` limits the list to one. Arbitrary context names are rejected; requests cannot load user-supplied kubeconfig documents.

Cross-context list responses contain `contexts`, `clusters`, and optional `warnings`. A failure in one context does not discard successful results from other contexts. Every object summary also carries its source `context`. Kubernetes RBAC is evaluated independently through each context's own API and credentials.

A list succeeds with `200` when at least one context was able to list, even if that list is empty. If every queried context fails, the API returns an error. For a multi-context list, the code is `cluster_inventory_unavailable` with `403` when every context denies access or `503` when any context could not complete the request for another reason. Single-context requests return the underlying operation error.

## Endpoints

| Method | Path                                                   | Purpose                                          |
| ------ | ------------------------------------------------------ | ------------------------------------------------ |
| GET    | `/healthz`                                             | Liveness probe                                   |
| GET    | `/readyz`                                              | Readiness probe                                  |
| GET    | `/api/v1/clusters?context=&namespace=`                 | List clusters; `namespace` is an optional filter |
| POST   | `/api/v1/clusters?context=`                            | Create a `PostgresCluster` from a JSON manifest  |
| GET    | `/api/v1/clusters/{namespace}/{name}?context=`         | Get one cluster                                  |
| PUT    | `/api/v1/clusters/{namespace}/{name}?context=`         | Update one cluster from a JSON manifest          |
| DELETE | `/api/v1/clusters/{namespace}/{name}?context=`         | Delete after exact resource-name confirmation    |
| POST   | `/api/v1/clusters/{namespace}/{name}/actions?context=` | Request a cluster action                         |
| GET    | `/api/v1/jobs`                                         | List action jobs                                 |
| GET    | `/api/v1/jobs/{id}`                                    | Inspect one job by its ID                        |
| GET    | `/api/v1/metrics/query?query=`                         | Execute a Prometheus-compatible instant query    |
| POST   | `/api/v1/failover/preflight`                           | Build a read-only cross-cluster failover plan    |

The Kubernetes API must serve `postgres-operator.crunchydata.com/v1beta1` for `PostgresCluster`. Create and update manifests must use that exact `apiVersion`.

Create, update, and delete accept one `dryRun=server` parameter, for example:

```text
POST /api/v1/clusters?context=staging&dryRun=server
PUT  /api/v1/clusters/postgres/example?context=staging&dryRun=server
```

Server dry run sends the request through Kubernetes validation/admission without persisting the object. An omitted parameter requests a live write. Empty, unsupported, and repeated `dryRun` values return `400 Bad Request` without submitting a Kubernetes write. A successful dry run does not guarantee a later live request will succeed.

For updates, preserve the latest `metadata.resourceVersion`; stale manifests return `409 Conflict`. Manifest updates cannot change `spec.shutdown` or standby mode, or arm or retarget a PGO switchover. Start, shut down, promote, or switch over a cluster through the action endpoints. A manifest update can disable a pending switchover or clear its trigger, and a new cluster manifest can set its initial shutdown and standby modes.

For example, list and metrics requests can be made with:

```sh
curl -u "admin:${PGMANAGER__ADMIN_PASSWORD}" \
  'http://localhost:8080/api/v1/clusters?namespace=postgres'

curl -u "admin:${PGMANAGER__ADMIN_PASSWORD}" --get \
  --data-urlencode 'query=pg_up' \
  'http://localhost:8080/api/v1/metrics/query'
```

The metrics endpoint requires `PGMANAGER__PROMETHEUS_URL`. `query` is PromQL and must return an instant vector; the configured default is `PGMANAGER__PROMETHEUS_QUERY=pg_up`. pg-manager does not collect or store database metrics. The browser also has an [optional cluster-scoped view](configuration.md#cluster-scoped-metrics) that uses the configured query for the selected context, namespace, and cluster.

## Cross-cluster failover preflight

`POST /api/v1/failover/preflight` accepts source and target references for a **planned transition** with a reachable, active source. It is read-only and requires different configured Kubernetes contexts:

```json
{
  "source": { "context": "gold", "namespace": "database", "name": "example" },
  "target": { "context": "golddr", "namespace": "database", "name": "example" }
}
```

The response validates resource/pod access, patch authorization, one ready source primary, source active/running state, target standby/running state, observed generations, standby source configuration, and matching PostgreSQL major versions. For the target, the operator must report the configured instances ready, the live ready data-pod count must match, and exactly one ready pod must have the PGO `master` role label used for the standby leader. The site checks run concurrently with a shared 25-second deadline. A timed-out check is reported as a failure. `kubernetesReady=true` covers only those Kubernetes checks.

Every result includes mandatory external gates for replication lineage, write quiescence/source LSN capture, verified source fencing, target replay freshness, post-promotion SQL writability, and post-verification traffic switching. The ordered `steps` field places lineage verification before source changes, fencing before promotion, and traffic switching after writability. No preflight request patches a resource or starts a job. Unplanned site loss requires a separate operator procedure with independent fencing evidence, an approved acceptable-data-loss threshold, and a policy for preserving data before restarting or rejoining the old primary.

## Action safety

The JSON action request identifies exactly one of `switchover`, `promote-standby`, `shutdown`, or `start` in its `action` field. For example, a promotion request has this shape:

```json
{
  "action": "promote-standby",
  "confirm": "example",
  "oldPrimaryFenced": true
}
```

Unsupported actions and missing or incorrect confirmations return `400 Bad Request` before a job is created. Actions do not support `dryRun`; requests supplying it are rejected. Accepted actions run asynchronously and require a successful pod list before submitting a patch.

Jobs have `running`, `succeeded`, `failed`, or `interrupted` status. The `phase` field shows what is known about the Kubernetes change:

| Phase           | Meaning                                                             |
| --------------- | ------------------------------------------------------------------- |
| `checking`      | Validating Kubernetes permissions and preconditions.                |
| `not_submitted` | The job ended before it sent a patch.                               |
| `submitting`    | A submission is underway.                                           |
| `rejected`      | Kubernetes explicitly rejected the patch.                           |
| `unknown`       | The submission outcome is uncertain or missing from legacy history. |
| `accepted`      | Kubernetes accepted the patch; settling was not confirmed.          |
| `settled`       | pg-manager observed the intended Kubernetes state.                  |

Jobs are process-local by default; `PGMANAGER__JOB_STORE_PATH` enables atomic JSON persistence. Unfinished jobs become `interrupted` at shutdown or restart recovery and are never resumed. A timeout does not roll back an accepted or uncertain submission.

`promote-standby` has two mandatory safeguards: `confirm` equal to the exact target resource name and the boolean assertion `oldPrimaryFenced=true`. The implementation then patches `spec.standby.enabled=false` and waits for Kubernetes readiness/primary pod state only. `shutdown` also requires exact resource-name confirmation.

That assertion does **not** prove that the old primary was fenced. pg-manager does not verify replication freshness, SQL writability, GTM/DNS state, or application routing, and does not automate full cross-cluster failover. Operators must perform those checks through their own disaster-recovery procedure.

`switchover` requests a planned PGO `Switchover` on an active cluster with a ready primary and at least one ready replica. Its optional `targetInstance` accepts the pod name or PGO instance name of a ready replica. Omit it to have PGO select the replica. The job waits for PGO to acknowledge its trigger and for the leader to move to the requested instance when specified. `start` preserves the cluster's current active or standby mode. For running clusters, jobs check the observed generation, readiness of configured instances, and one ready Patroni leader. For `shutdown`, jobs wait for the requested mode to be observed and the PostgreSQL data pods to disappear.

Deletion likewise requires confirmation equal to the exact resource name. Supply it as the `confirm` query parameter or `X-Confirm-Name` header. Delete also accepts `dryRun=server`:

```sh
curl -u "admin:${PGMANAGER__ADMIN_PASSWORD}" -X DELETE \
  'http://localhost:8080/api/v1/clusters/postgres/example?confirm=example'
```

After confirmation, normal Kubernetes deletion and PGO reconciliation semantics apply.

Action callers should send one unique `Idempotency-Key` header (up to 256 bytes). Repeating the same key, action, target, and exact requested `targetInstance` for switchover returns the original job. Reusing a key with different inputs returns `409 Conflict` with `idempotency_conflict`. Older stored jobs without replica metadata can be replayed by key when no replica is specified, or looked up by job ID. Keys persist with the JSON store and expire with the 1000-job retention window. A new submission returns `202 Accepted` with a `Location` header for its job; an idempotent replay returns `200 OK`.

pg-manager admits one running action per context, namespace, and cluster name. A different submission for the same target while a job is running returns `409 Conflict` with `action_in_progress` and a `Location` header for the running job. If all 1000 slots are occupied by running jobs, a new submission for another target returns `503 Service Unavailable` with `job_capacity_reached`. These checks are local to the process; they do not block outside Kubernetes changes. Replaying an interrupted job returns the interrupted record. After independently assessing the database and Kubernetes state, use a new key to deliberately retry.

## Browser routes

| Path                                   | View                                                       |
| -------------------------------------- | ---------------------------------------------------------- |
| `/`                                    | Entry point                                                |
| `/login`                               | Admin login                                                |
| `/clusters`                            | Cluster list                                               |
| `/clusters/new`                        | Create cluster                                             |
| `/clusters/{namespace}/{name}`         | Cluster details and actions                                |
| `/clusters/{namespace}/{name}/metrics` | Optional view for the selected cluster                     |
| `/jobs`                                | Action job list                                            |
| `/jobs/{id}`                           | One action job and its latest status                       |
| `/metrics`                             | Prometheus instant-query view                              |
| `/failover`                            | Read-only preflight for a planned cross-cluster transition |

The UI is rendered by the same Go server with `html/template`; no separate frontend service is required.
