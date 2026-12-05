#!/usr/bin/env bash
# Tests scripts/ci/tested-tree.sh against a fake gh: run lists come from the
# fixture below, filtered by the script's own --jq. Run: bash scripts/ci/tested-tree_test.sh
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/bin"

tree=1111111111111111111111111111111111111111
sha=2222222222222222222222222222222222222222

# One green push run of the tree; the API's status=success list leaves it out
# (2026-12-04), so the fake answers that filter with no runs at all.
cat > "$tmp/runs.json" <<JSON
{"workflow_runs": [
  {"id": 10, "event": "pull_request", "status": "completed", "conclusion": "success", "head_sha": "$sha", "head_commit": {"tree_id": "$tree"}},
  {"id": 11, "event": "push", "status": "in_progress", "conclusion": null, "head_sha": "$sha", "head_commit": {"tree_id": "$tree"}},
  {"id": 12, "event": "push", "status": "completed", "conclusion": "failure", "head_sha": "$sha", "head_commit": {"tree_id": "$tree"}},
  {"id": 13, "event": "push", "status": "completed", "conclusion": "success", "head_sha": "$sha", "head_commit": {"tree_id": "$tree"}}
]}
JSON
cat > "$tmp/jobs.json" <<'JSON'
{"jobs": [
  {"name": "scope (full)", "conclusion": "success"},
  {"name": "test (1)", "conclusion": "success"},
  {"name": "gate", "conclusion": "success"},
  {"name": "timings", "conclusion": "failure"}
]}
JSON

cat > "$tmp/bin/gh" <<'GH'
#!/usr/bin/env bash
set -euo pipefail
filter=. path= status_filter=false
while (($#)); do
  case $1 in
    --jq) filter=$2; shift ;;
    -f) [[ $2 == status=* ]] && status_filter=true; shift ;;
    repos/*) path=$1 ;;
  esac
  shift
done
echo "$path" >> "$FAKE_GH_DIR/calls"
case $path in
  */jobs*) jq -r "$filter" "$FAKE_GH_DIR/jobs.json" ;;
  */runs*)
    if $status_filter; then jq -r "$filter" <<<'{"workflow_runs": []}'
    else jq -r "$filter" "$FAKE_GH_DIR/runs.json"; fi ;;
  *) echo "unexpected gh call: $path" >&2; exit 1 ;;
esac
GH
# macOS date has no -d; the script's date is GNU's on the runner.
cat > "$tmp/bin/date" <<'DATE'
#!/usr/bin/env bash
echo 2026-11-14
DATE
chmod +x "$tmp/bin/gh" "$tmp/bin/date"

run() { FAKE_GH_DIR=$tmp GITHUB_REPOSITORY=o/r PATH="$tmp/bin:$PATH" bash "$here/tested-tree.sh" "$@"; }

fail=0
if out=$(run "$tree"); then
  if [[ $out != *"Checks run 13 "* ]]; then echo "FAIL: want run 13, got: $out"; fail=1; fi
else
  echo "FAIL: the green push run of the tree was not found: $out"; fail=1
fi
# Only the green run's jobs are read.
if [[ $(grep -c '/jobs' "$tmp/calls") != 1 ]] || ! grep -q 'runs/13/jobs' "$tmp/calls"; then
  echo "FAIL: jobs read for: $(grep /jobs "$tmp/calls" | tr '\n' ' ')"; fail=1
fi

if out=$(run 3333333333333333333333333333333333333333); then
  echo "FAIL: another tree counted as tested: $out"; fail=1
fi

((fail == 0)) && echo "ok: tested-tree.sh"
exit "$fail"
