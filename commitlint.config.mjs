export default {
  extends: ['@commitlint/config-conventional'],
  rules: {
    'type-enum': [
      2,
      'always',
      ['build', 'chore', 'ci', 'docs', 'feat', 'fix', 'perf', 'refactor', 'revert', 'style', 'test', 'e2e'],
    ],
    'scope-min-length': [2, 'always', 2],
    'scope-max-length': [2, 'always', 35],
  },
};
