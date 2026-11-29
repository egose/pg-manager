# Security Policy

`pg-manager` can modify or delete database cluster resources. Treat authentication bypasses, CSRF/session flaws, credential disclosure, context-isolation failures, unsafe action confirmation, and release-pipeline issues as security-sensitive.

## Private reporting

Report vulnerabilities through [GitHub private vulnerability reporting](https://github.com/egose/pg-manager/security/advisories/new). Do not include exploit details, credentials, private cluster names, or sensitive logs in public issues or pull requests. If private reporting is unavailable, open an issue containing only `security contact request` and wait for a maintainer to provide a private channel.

Keep the report private while maintainers triage and remediate it. Coordinate disclosure and credit with the maintainer. Only the latest released minor version is supported for security fixes unless maintainers explicitly document an exception.

## Deployment guidance

- Terminate TLS at a trusted ingress before exposing browser sessions or HTTP Basic API credentials.
- Set strong, unique `PGMANAGER__ADMIN_PASSWORD` and `PGMANAGER__SESSION_SECRET` values. An empty session secret is ephemeral and changes on restart.
- Set `PGMANAGER__SECURE_COOKIES=true` for HTTPS deployments.
- Use least-privilege, namespace-scoped Kubernetes RBAC where possible. Separate development and production identities.
- Treat `oldPrimaryFenced=true` as an operator assertion, not proof that fencing occurred. Independently verify replication, old-primary isolation, SQL behavior, and traffic routing during disaster recovery.
- Do not use the job list as an audit log. Optional JSON persistence retains operational history, not immutable audit evidence. Protect the file as cluster-topology metadata, use one writer, and use Kubernetes audit events for authoritative history.

## Security-sensitive review

Request focused review for changes to authentication, cookies, CSRF, authorization, Kubernetes clients/context selection, create/update/delete/action handling, Prometheus query forwarding, logging/redaction, Dockerfiles, and CI/release workflows.
