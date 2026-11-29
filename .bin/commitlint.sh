#!/usr/bin/env bash

exec pnpm exec commitlint --config commitlint.config.mjs --edit "$1"
