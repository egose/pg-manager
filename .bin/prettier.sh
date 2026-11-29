#!/usr/bin/env bash

exec pnpm exec prettier --write --config-path .prettierrc -- "$@"
