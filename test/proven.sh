#!/usr/bin/env bash
# Whether a run for a pull request passed everything for the commit of this run. Prints "run=<its id>" and puts its
# coverage badge in <folder>. Prints "run=" when nothing proves it, also when GitHub doesn't answer: then all of it runs.
set -uo pipefail
dir=${1:?usage: test/proven.sh <folder for the badge>}
# Asked for by what is wanted, and every answer is checked again here.
run=$(gh api "repos/$GITHUB_REPOSITORY/actions/workflows/test.yaml/runs?head_sha=$GITHUB_SHA&event=pull_request&status=success&per_page=100" |
  jq -r --arg sha "$GITHUB_SHA" --arg repo "$GITHUB_REPOSITORY" 'first(.workflow_runs[] | select(.head_sha == $sha and .event == "pull_request" and
    .conclusion == "success" and .head_repository.full_name == $repo) | .id) // empty') || run=
# Without its badge, main would have none: everything runs then too.
if [ -n "$run" ]; then
  { gh run download "$run" -R "$GITHUB_REPOSITORY" -n coverage-pr -D "$dir" >&2 && [ -s "$dir/coverage.json" ]; } || run=
fi
echo "run=$run"
