import { readFileSync } from 'node:fs';

const version = process.env.VERSION ?? readFileSync(new URL('./VERSION', import.meta.url), 'utf8').trim();
const revision = process.env.REVISION ?? 'unknown';
const sourceDateEpoch = Number(process.env.SOURCE_DATE_EPOCH ?? 0);
const versionPackage = 'github.com/egose/pg-manager/internal/version';

export default {
  toolName: 'pg-manager',
  version,
  outputDir: 'dist/release',
  binaries: [
    {
      name: 'pg-manager',
      package: 'github.com/egose/pg-manager/cmd/pg-manager',
      linkerValues: [
        { symbol: `${versionPackage}.Version`, value: '{version}' },
        { symbol: `${versionPackage}.Revision`, value: revision },
      ],
      versionCommand: {
        args: ['--version'],
        expectedOutput: `pg-manager {version} ${revision}\n`,
        match: 'exact',
      },
    },
  ],
  targets: [
    { os: 'linux', arch: 'amd64' },
    { os: 'linux', arch: 'arm64' },
    { os: 'darwin', arch: 'amd64' },
    { os: 'darwin', arch: 'arm64' },
  ],
  buildFlags: ['-trimpath', '-buildvcs=false'],
  linkerFlags: ['-buildid=', '-s', '-w'],
  archiveName: '{tool}_{version}_{os}_{arch}.tar.gz',
  checksumFile: 'SHA256SUMS',
  additionalFiles: [{ source: 'LICENSE', destination: 'LICENSE' }],
  sourceDateEpoch,
  processLimits: { concurrency: 2, timeoutMs: 300_000 },
};
