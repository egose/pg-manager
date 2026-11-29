# Architecture

## Overview

pg-manager is one long-running Go process with two interfaces over the same operations:

1. A JSON API for `PostgresCluster` resources, actions, jobs, and Prometheus instant queries.
2. A server-rendered browser UI built with Go `html/template` and served static assets. There is no separate frontend build or application.

Requests pass through authentication and validation before reaching Kubernetes. The Kubernetes layer uses `postgres-operator.crunchydata.com/v1beta1` for Crunchy PGO `PostgresCluster` resources. The PGO operator reconciles database resources; pg-manager does not connect directly to PostgreSQL for cluster administration.

## Kubernetes configuration

Out of cluster, the process uses one configured kubeconfig. `PGMANAGER__KUBE_CONTEXT` selects one context, while `PGMANAGER__KUBE_CONTEXTS` explicitly selects a comma-separated set. If both are empty, the kubeconfig's `current-context` is used. Every configured context gets an independent dynamic client, typed client, API server, and credential identity.

An unfiltered list fans out concurrently across configured contexts and returns partial results with per-context warnings, or an error if all contexts failed. Each outbound Kubernetes request is bounded by `PGMANAGER__KUBE_TIMEOUT`. Object-specific operations require a selector when multiple contexts are configured. Arbitrary context names and user-supplied kubeconfig documents are rejected.

With `PGMANAGER__IN_CLUSTER=true`, the process uses its pod ServiceAccount and cluster environment instead of kubeconfig settings. Kubernetes authorization remains the boundary for every namespace and operation; the UI does not grant additional privileges. Readiness succeeds if at least one configured Kubernetes API is reachable, allowing operators to inspect remaining contexts during a partial outage.

## Authentication and UI

One environment-configured administrator account serves both interfaces. Browser login creates a signed HttpOnly session, and mutating browser requests require CSRF protection. API clients authenticate with HTTP Basic. Production TLS is expected at an ingress or equivalent trusted proxy.

If `PGMANAGER__SESSION_SECRET` is empty, the process generates an ephemeral secret. Restarting then invalidates existing browser sessions. A fixed secret preserves signatures across restarts, but does not make jobs persistent.

## Jobs and actions

The API and UI validate action names and confirmations before creating jobs. One job per context, namespace, and resource name may run concurrently. By default, job state is process-local memory. Setting `PGMANAGER__JOB_STORE_PATH` enables an atomic JSON snapshot store with owner-only file permissions, persisted idempotency keys, and a 64 MiB snapshot size limit. Both modes retain up to 1000 jobs: the oldest finished jobs and their keys are evicted together, and running jobs keep their slots. There is no external database, durable work queue, interprocess file lock, or cross-replica synchronization.

Shutdown and startup recovery mark unfinished jobs `interrupted`; they never resume automatically because Kubernetes reconciliation may already have continued. Startup recovers incomplete legacy entries as `failed`. Idempotency keys continue to return the original records until eviction. Use a new key for a deliberate retry after assessing external state. The JSON file is operational history, not an authoritative audit log. Run one replica and use Kubernetes audit events for durable, authoritative history.

`PGMANAGER__ACTION_TIMEOUT` bounds the action. The job records the Kubernetes submission phase separately from its status, including whether Kubernetes accepted the patch before settling could be observed. Kubernetes reconciliation may continue after a timeout.

Jobs observe the resource UID, the generation accepted by Kubernetes, and the requested operation's outcome before reporting success. Switchover also tracks the trigger echoed by PGO and the intended primary. Ordinary manifest updates compare against the current resource version and cannot request an action-owned state change.

### Cross-cluster preflight and promotion boundary

The failover preflight is read-only and assumes a planned transition with a reachable source. It checks source and target access, patch authorization, source primary uniqueness and active state, target standby configuration and readiness (including current pods and a ready standby leader), observed generations, and PostgreSQL major-version compatibility. The sites are checked concurrently under a shared deadline. The plan has separate gates for SQL, fencing, and traffic switching.

`promote-standby` requires exact resource-name confirmation and `oldPrimaryFenced=true`. pg-manager patches `spec.standby.enabled=false` and waits only for Kubernetes readiness and primary pod state. It does not verify old-primary fencing, replication freshness, SQL writability, GTM/DNS state, or application traffic. Neither the preflight nor the promotion action is a complete automated cross-cluster failover system.

Delete also requires exact resource-name confirmation. Create, update, and delete can use Kubernetes `dryRun=server` for admission/validation without persistence.

## Metrics

The metrics route forwards an instant PromQL query to an existing Prometheus-compatible HTTP API configured by `PGMANAGER__PROMETHEUS_URL`. pg-manager neither scrapes PostgreSQL nor installs monitoring components. `PGMANAGER__PROMETHEUS_QUERY` supplies the default query (`pg_up`). Deployments can opt in to a separate cluster-scoped view by supplying `PGMANAGER__PROMETHEUS_CLUSTER_QUERY` with labels that identify the context, namespace, and cluster. Leaving the URL empty disables the external metrics integration.

## Health and deployment

`/healthz` and `/readyz` support liveness and readiness probes. The container runs as a non-root user and listens on `:8080` by default. Deploy with least-privilege RBAC, TLS, strong secrets, resource limits, and an operations runbook appropriate for destructive cluster actions.
