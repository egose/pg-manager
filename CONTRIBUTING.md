# Contributing

Thank you for improving `pg-manager`. Changes that affect Kubernetes writes, failover behavior, authentication, or credentials need especially careful review.

## Development setup

Use Go `1.27.4`, Node.js `26.7.0`, and pnpm `11.24.0` (`.tool-versions` is the source of truth). Set development-only admin credentials and run:

```sh
make run
```

Never commit real kubeconfigs, passwords, session secrets, tokens, private cluster details, or `.env` files.

## Pre-commit hooks

Install the pinned tools and dependencies, then install the Git hooks from the repository root:

```sh
bash scripts/setup-asdf-tools.sh --lint
pnpm install --frozen-lockfile
python3 -m venv .venv
.venv/bin/python -m pip install --require-hashes -r requirements-lock.txt
.venv/bin/pre-commit install
```

The hooks check staged files at commit time and validate Conventional Commit messages. To run the file hooks across all tracked files, use `.venv/bin/pre-commit run --all-files`; review and stage any formatter changes before committing. Prettier covers CSS, JavaScript, JSON, and Markdown. Go's `html/template` parser and the server tests validate `web/templates/`.

CI runs the same file hooks and scans commit history with Gitleaks. Formatting changes fail the lint job so they can be reviewed with the rest of the change.

## Verification

Keep changes focused and run:

```sh
make fmt
make check
```

`make check` enforces gofmt, `go vet ./...`, shuffled tests, race-enabled shuffled tests, `go mod verify`, and release-configuration consistency. Run `pnpm install --frozen-lockfile` when release tooling changes. Add tests for behavior changes, particularly request validation, CSRF/authentication boundaries, dry runs, confirmation checks, action timeouts, and Kubernetes failure paths. Do not run destructive integration tests against production clusters.

Update documentation with any endpoint, environment variable, RBAC, release, or operational contract change. Keep the limitations of `promote-standby` explicit; Kubernetes readiness alone is not proof of a safe or complete failover.

## Releases

Use Conventional Commits so the dispatch workflow can derive major/minor/patch bumps. Run the **Create Release Tag** workflow rather than editing `VERSION`, `package.json`, or `CHANGELOG.md` manually. The release-it hook owns changelog generation, and the shared action owns release commits, annotated tags, and release-candidate PRs. See [the release dispatch guide](docs/release-tag-dispatch.md) for the sequence and required signing/SSH secrets.

Report vulnerabilities privately as described in [SECURITY.md](SECURITY.md).
