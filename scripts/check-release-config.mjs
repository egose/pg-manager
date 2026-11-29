import { existsSync, readFileSync } from 'node:fs';

const readJSON = (path) => JSON.parse(readFileSync(path, 'utf8'));
const failures = [];
const check = (condition, message) => {
  if (!condition) failures.push(message);
};

const pkg = readJSON('package.json');
const releaseIt = readJSON('.release-it.json');
const version = readFileSync('VERSION', 'utf8').trim();
const toolVersions = Object.fromEntries(
  readFileSync('.tool-versions', 'utf8')
    .trim()
    .split('\n')
    .map((line) => line.trim().split(/\s+/, 2)),
);

check(pkg.name === 'pg-manager', 'package.json name must be pg-manager');
check(pkg.private === true, 'package.json must remain private');
check(pkg.version === version, `package.json version ${pkg.version} does not match VERSION ${version}`);
check(
  pkg.scripts?.changelog === 'node scripts/changelog.mjs',
  'package.json changelog script must invoke the generateChangelog API wrapper',
);
check(
  pkg.packageManager === `pnpm@${toolVersions.pnpm}`,
  'package.json packageManager must match the pnpm version in .tool-versions',
);
check(toolVersions.nodejs !== undefined, '.tool-versions must pin nodejs');
check(toolVersions.pnpm !== undefined, '.tool-versions must pin pnpm');
check(releaseIt.git?.commitMessage === 'chore: release candidate v${version}', 'release-it commitMessage drifted');
check(releaseIt.git?.tagName === 'v${version}', 'release-it tagName must use v${version}');
check(
  releaseIt.git?.tagAnnotation === '${name}\n${changelog}',
  'release-it tagAnnotation must include the generated changelog',
);
check(releaseIt.git?.addUntrackedFiles === true, 'release-it must include generated release files');
check(releaseIt.npm?.publish === false, 'release-it must not publish an npm package');
check(releaseIt.hooks?.['after:bump'] === 'pnpm changelog', 'release-it after:bump must run pnpm changelog');
const bumperOutputs = releaseIt.plugins?.['@release-it/bumper']?.out ?? [];
check(
  bumperOutputs.some(
    (output) => output.file === 'VERSION' && output.type === 'text/plain' && output.consumeWholeFile === true,
  ),
  'release-it bumper must replace VERSION',
);
check(existsSync('CHANGELOG.md'), 'CHANGELOG.md must exist');
check(existsSync('pnpm-lock.yaml'), 'pnpm-lock.yaml must exist');

if (failures.length > 0) {
  for (const failure of failures) console.error(`release configuration: ${failure}`);
  process.exit(1);
}
console.log(`release configuration verified for pg-manager ${version}`);
