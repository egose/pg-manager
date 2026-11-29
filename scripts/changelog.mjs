import { generateChangelog } from '@repo-toolkit/changelog';

const cwd = process.argv[2] ?? process.cwd();
const outputFile = process.argv[3] ?? 'CHANGELOG.md';

try {
  const outputPath = await generateChangelog({ cwd, outputFile });
  console.log(`Changelog generated at ${outputPath}.`);
} catch (error) {
  const message = error instanceof Error ? error.message : String(error);
  console.error(message);
  process.exitCode = 1;
}
