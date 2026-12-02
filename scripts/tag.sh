#!/usr/bin/env bash
# Tag all aifei-go library modules with the same version (lockstep release).
#
# Go multi-module repo convention (no go.mod at repo root):
#   - Every module lives in a subdir <mod>/, its go.mod declares
#     module github.com/crazy-airhead/aifei-go/<mod>, and its version
#     tag is <mod>/vX.Y.Z.
#   - _test/* are not importable libraries: they are NEVER tagged, but their
#     internal aifei-go requires are bumped in lockstep (see TEST_MODULES) so
#     the whole repo stays on one version. Each aifei-go dep in a _test module
#     must carry a `replace … => ../../<dir>` so go mod tidy resolves locally.
#
# Usage:
#   ./scripts/tag.sh v0.1.0           # dry-run (print what would be tagged)
#   ./scripts/tag.sh v0.1.0 --do      # create the tags locally
#   ./scripts/tag.sh v0.1.0 --push    # create + push tags to github AND origin
#
# Remotes:
#   github  -> github.com (authoritative for the Go module path / go get)
#   origin  -> cnb.cool   (mirror)

set -euo pipefail

# ---------------------------------------------------------------------------
# Parse args
# ---------------------------------------------------------------------------
VERSION="${1:-}"
DO="${2:-}"          # --do | --push

if [[ -z "$VERSION" ]]; then
  echo "Usage: $0 <version> [--do|--push]"
  echo ""
  echo "Examples:"
  echo "  $0 v0.1.0           # dry-run"
  echo "  $0 v0.1.0 --do      # create local tags"
  echo "  $0 v0.1.0 --push    # create tags + push to github and origin"
  exit 1
fi

# Validate version format (v<major>.<minor>.<patch>)
if ! [[ "$VERSION" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  echo "ERROR: version must be vX.Y.Z (e.g. v0.1.0)"
  exit 2
fi

# ---------------------------------------------------------------------------
# Module list — every importable library module.
# Order matters for dependency resolution during go.mod update:
# leaf modules first, then modules that depend on them.
# ---------------------------------------------------------------------------
MODULES=(
  aifei         # github.com/crazy-airhead/aifei-go/aifei    (./aifei/go.mod)
  config        # github.com/crazy-airhead/aifei-go/config   (./config/go.mod)
  db            # github.com/crazy-airhead/aifei-go/db       (./db/go.mod)
  enjoy         # github.com/crazy-airhead/aifei-go/enjoy    (./enjoy/go.mod)
  json          # github.com/crazy-airhead/aifei-go/json     (./json/go.mod)
  log           # github.com/crazy-airhead/aifei-go/log      (./log/go.mod)
  nami          # github.com/crazy-airhead/aifei-go/nami     (./nami/go.mod)
  dami          # github.com/crazy-airhead/aifei-go/dami     (./dami/go.mod)
  flow          # github.com/crazy-airhead/aifei-go/flow     (./flow/go.mod)            → dami, enjoy
  mcp           # github.com/crazy-airhead/aifei-go/mcp      (./mcp/go.mod)             → log
  sandbox       # github.com/crazy-airhead/aifei-go/sandbox  (./sandbox/go.mod)         → log
  ai            # github.com/crazy-airhead/aifei-go/ai       (./ai/go.mod)              → enjoy, log, mcp
  ai/agent      # github.com/crazy-airhead/aifei-go/ai/agent (./ai/agent/go.mod)        → ai, flow
  ai/flow       # github.com/crazy-airhead/aifei-go/ai/flow  (./ai/flow/go.mod)         → ai, dami, enjoy, flow
  ai/harness    # github.com/crazy-airhead/aifei-go/ai/harness (./ai/harness/go.mod)    → ai, ai/agent, log
  ai/loop       # github.com/crazy-airhead/aifei-go/ai/loop  (./ai/loop/go.mod)         → ai, ai/agent, flow, log
  http       # github.com/crazy-airhead/aifei-go/http  (./http/go.mod)        → aifei
  tools/generator # github.com/crazy-airhead/aifei-go/tools/generator (./tools/generator/go.mod) → db, enjoy
  tools/damigen  # github.com/crazy-airhead/aifei-go/tools/damigen  (./tools/damigen/go.mod)  → enjoy
  server        # github.com/crazy-airhead/aifei-go/server   (./server/go.mod)          → aifei, http
  plugins/nacos   # github.com/crazy-airhead/aifei-go/plugins/nacos   (./plugins/nacos/go.mod)   → aifei, config, log, nami
  plugins/storage # github.com/crazy-airhead/aifei-go/plugins/storage (./plugins/storage/go.mod) → aifei, config, log
  plugins/cache   # github.com/crazy-airhead/aifei-go/plugins/cache   (./plugins/cache/go.mod)   → aifei, config, log
  plugins/kafka   # github.com/crazy-airhead/aifei-go/plugins/kafka   (./plugins/kafka/go.mod)   → aifei, config, log
  plugins/swagger # github.com/crazy-airhead/aifei-go/plugins/swagger (./plugins/swagger/go.mod) → aifei, config, log
  plugins/dami    # github.com/crazy-airhead/aifei-go/plugins/dami    (./plugins/dami/go.mod)    → aifei, dami, log
  plugins/dataisolate # github.com/crazy-airhead/aifei-go/plugins/dataisolate (./plugins/dataisolate/go.mod) → aifei, config, db, http, log, server
  plugins/elasticsearch # github.com/crazy-airhead/aifei-go/plugins/elasticsearch (./plugins/elasticsearch/go.mod) → aifei, config, log
  plugins/xxljob  # github.com/crazy-airhead/aifei-go/plugins/xxljob  (./plugins/xxljob/go.mod)  → aifei, config, log
  plugins/flow    # github.com/crazy-airhead/aifei-go/plugins/flow    (./plugins/flow/go.mod)    → aifei, config, db, flow, log
  plugins/goose   # github.com/crazy-airhead/aifei-go/plugins/goose   (./plugins/goose/go.mod)   → aifei, config, db, log
  plugins/ai/ragloader # github.com/crazy-airhead/aifei-go/plugins/ai/ragloader (./plugins/ai/ragloader/go.mod) → ai
  plugins/ai/ragrepo   # github.com/crazy-airhead/aifei-go/plugins/ai/ragrepo   (./plugins/ai/ragrepo/go.mod)   → ai, plugins/elasticsearch
  plugins/ai           # github.com/crazy-airhead/aifei-go/plugins/ai           (./plugins/ai/go.mod)           → ai, ai/agent, aifei, config, db, log, mcp, plugins/ai/ragloader
)

# Test/example modules under _test/. They are NOT importable libraries, so they
# are never tagged or pushed — but they depend on the library modules above, so
# their internal aifei-go require lines are bumped and go mod tidy'd in lockstep
# to keep the whole repo on one version. (Library modules first, then _test, so
# a module is always bumped before anything that depends on it is tidy'd.)
TEST_MODULES=(
  _test/ai_agent_test
  _test/ai_flow_test
  _test/ai_harness_test
  _test/ai_loop_test
  _test/ai_plugin_test
  _test/ai_test
  _test/cache_test
  _test/config_test
  _test/dami_test
  _test/dataisolate_test
  _test/damigen_test
  _test/db_test
  _test/demo
  _test/enjoy_test
  _test/flow_plugin_test
  _test/flow_test
  _test/generator_test
  _test/goose_test
  _test/json_test
  _test/kafka_test
  _test/log_test
  _test/mcp_test
  _test/nacos_test
  _test/nami_test
  _test/sandbox_test
  _test/server_test
  _test/storage_test
  _test/swagger_test
)

# All modules whose internal aifei-go requires get bumped (libraries + tests).
# The tag/push loops below deliberately iterate MODULES only — tests are not
# released.
BUMP_MODULES=("${MODULES[@]}" "${TEST_MODULES[@]}")

# Internal dependencies are auto-discovered from each module's go.mod in the
# update loop below — there is no hand-maintained dependency map to keep in
# sync, so adding a new internal require to any go.mod is picked up
# automatically. (Previous versions had a MODULE_DEPS map that drifted out of
# sync with the real go.mod files, leaving some requires un-bumped.)

# Remotes to push to (github publishes to the Go module proxy).
REMOTES=(github origin)

# ---------------------------------------------------------------------------
# Resolve to root of the git repo
# ---------------------------------------------------------------------------
cd "$(git rev-parse --show-toplevel)"

echo "Tag   : $VERSION"
BRANCH="$(git branch --show-current)"
echo "Branch: $BRANCH"
echo "github: $(git remote get-url github 2>/dev/null || echo '(missing remote!)')"
echo "origin: $(git remote get-url origin 2>/dev/null || echo '(missing remote!)')"
echo ""

# ---------------------------------------------------------------------------
# Sanity: every module dir must actually contain a go.mod
# ---------------------------------------------------------------------------
for mod in "${BUMP_MODULES[@]}"; do
  if [[ ! -f "$mod/go.mod" ]]; then
    echo "ERROR: $mod/go.mod not found (module list is out of date?)"
    exit 3
  fi
done

# ---------------------------------------------------------------------------
# Check that working tree is clean (only when creating tags)
# ---------------------------------------------------------------------------
if [[ "$DO" == "--do" || "$DO" == "--push" ]]; then
  if ! git diff-index --quiet HEAD --; then
    echo "ERROR: working tree is dirty. Commit or stash changes first."
    exit 4
  fi
fi

# ---------------------------------------------------------------------------
# Update internal dependency versions in go.mod files
# ---------------------------------------------------------------------------
if [[ "$DO" == "--do" || "$DO" == "--push" ]]; then
  echo "=== Updating internal dependency versions to $VERSION ==="
  UPDATED_ANY=0

  for mod in "${BUMP_MODULES[@]}"; do
    MOD_FILE="$mod/go.mod"
    MODIFIED=0

    # Auto-discover every internal require in this module's go.mod.
    # Matching "<path> v<digit>" excludes `replace … => ../dir` lines (no
    # version) and works for both block and single-line require forms.
    while IFS= read -r DEP_PATH; do
      [[ -z "$DEP_PATH" ]] && continue
      # The version char class must cover pseudo-versions (v0.0.0-00010101…):
      # local-replace-only deps tidy to the zero pseudo-version, and a plain
      # `v[0-9.]*` match would leave the "-00010101…" suffix glued onto the
      # new version.
      sed -i '' "s|\\(${DEP_PATH}\\) v[0-9][0-9A-Za-z.-]*|\\1 ${VERSION}|g" "$MOD_FILE"
      echo "  ${mod}/go.mod: ${DEP_PATH#github.com/crazy-airhead/aifei-go/} → ${VERSION}"
      MODIFIED=1
    done < <(grep -oE 'github.com/crazy-airhead/aifei-go/[a-z/]+ v[0-9]' "$MOD_FILE" \
            | awk '{print $1}' | sort -u)

    if [[ "$MODIFIED" == "1" ]]; then
      # Run go mod tidy to sync go.sum (go.work resolves local modules)
      echo "  → go mod tidy ${mod}/"
      if ! (cd "$mod" && go mod tidy); then
        echo "ERROR: go mod tidy failed in ${mod}/"
        exit 5
      fi
      UPDATED_ANY=1
    fi
  done

  echo ""

  # Commit the go.mod / go.sum changes so the tag points to a consistent state
  if [[ "$UPDATED_ANY" == "1" ]]; then
    echo "=== Committing dependency updates ==="
    git add -A
    if git diff-index --quiet HEAD --; then
      echo "  (no changes to commit)"
    else
      git commit -m "chore: bump internal deps to ${VERSION}"
      echo "  committed: bump internal deps to ${VERSION}"
    fi
    echo ""
  else
    echo "  (no dependency updates needed)"
    echo ""
  fi
fi

# ---------------------------------------------------------------------------
# Create tags
# ---------------------------------------------------------------------------
echo "=== Modules to tag ==="
CREATED_ANY=0
for mod in "${MODULES[@]}"; do
  TAG="$mod/$VERSION"
  LABEL="github.com/crazy-airhead/aifei-go/$mod"

  printf "  %-55s -> %s\n" "$LABEL" "$TAG"

  if [[ "$DO" == "--do" || "$DO" == "--push" ]]; then
    if git rev-parse "$TAG" >/dev/null 2>&1; then
      echo "    (skip: already exists)"
      continue
    fi

    git tag -a "$TAG" -m "$LABEL $VERSION"
    echo "    (created)"
    CREATED_ANY=1
  fi
done
echo ""

# ---------------------------------------------------------------------------
# Push — push the commit first, then tags. Both go in a single push per remote
# to avoid half-pushed state.
# ---------------------------------------------------------------------------
if [[ "$DO" == "--push" ]]; then
  REFS=()
  for mod in "${MODULES[@]}"; do
    REFS+=("$mod/$VERSION")
  done

  echo "=== Pushing branch + tags ==="
  FAILED=0
  for remote in "${REMOTES[@]}"; do
    if ! git remote get-url "$remote" >/dev/null 2>&1; then
      echo "  $remote: (missing remote, skipped)"
      FAILED=1
      continue
    fi
    printf "  -> %s  (%s)\n" "$remote" "$(git remote get-url "$remote")"
    # Push branch HEAD + all tags in one push
    if git push "$remote" "HEAD:${BRANCH}" "${REFS[@]}"; then
      echo "     (ok)"
    else
      echo "     (FAILED)"
      FAILED=1
    fi
  done

  echo ""
  if [[ "$FAILED" == "1" ]]; then
    echo "WARNING: at least one remote failed. Local tags were created; retry the push manually."
    exit 6
  fi
  echo "Done. All tags pushed to: ${REMOTES[*]}"
elif [[ "$DO" == "--do" ]]; then
  echo "Done. Tags created locally."
  echo "Run './scripts/tag.sh $VERSION --push' to push, or push manually."
else
  echo "Dry run. Add --do to create tags, --push to create + push."
fi
