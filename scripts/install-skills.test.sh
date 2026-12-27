#!/bin/sh
# Focused tests for scripts/install-skills.sh using temporary fixture repositories.
set -eu

case $0 in
  */*) test_dir=${0%/*} ;;
  *) test_dir=. ;;
esac
test_dir=$(CDPATH= cd "$test_dir" && pwd)
install_script=$test_dir/install-skills.sh

LIFECYCLE_SKILLS="requirements architecture planning implementation testing documentation review release"
OPERATOR_SKILLS="skill-review project-pickup"
CANONICAL_SKILLS="$LIFECYCLE_SKILLS $OPERATOR_SKILLS"

tmp_root=$(mktemp -d "${TMPDIR:-/tmp}/install-skills-test.XXXXXX")
cleanup() {
  rm -rf "$tmp_root"
}
trap cleanup EXIT HUP INT TERM

passed=0
failed=0

ok() {
  passed=$((passed + 1))
  printf 'ok %d - %s\n' "$passed" "$1"
}

not_ok() {
  failed=$((failed + 1))
  printf 'not ok %d - %s\n' "$failed" "$1" >&2
}

assert_equal() {
  if [ "$2" = "$3" ]; then
    ok "$1"
  else
    not_ok "$1"
  fi
}

assert_true() {
  assert_desc=$1
  shift
  if "$@"; then
    ok "$assert_desc"
  else
    not_ok "$assert_desc"
  fi
}

assert_false() {
  assert_desc=$1
  shift
  if "$@"; then
    not_ok "$assert_desc"
  else
    ok "$assert_desc"
  fi
}

assert_output_contains() {
  assert_desc=$1
  assert_needle=$2
  case $output in
    *"$assert_needle"*) ok "$assert_desc" ;;
    *) not_ok "$assert_desc" ;;
  esac
}

new_fixture() {
  fixture=$(mktemp -d "$tmp_root/fixture.XXXXXX")
  mkdir -p "$fixture/scripts" "$fixture/.agents/skills"
  cp "$install_script" "$fixture/scripts/install-skills.sh"
  chmod +x "$fixture/scripts/install-skills.sh"
  printf '# Shared contract\n\nLifecycle skills: %s.\nOperator skills: %s.\n' "$LIFECYCLE_SKILLS" "$OPERATOR_SKILLS" > "$fixture/.agents/skills/CONTRACT.md"
  for name in $CANONICAL_SKILLS; do
    mkdir -p "$fixture/.agents/skills/$name"
    case " $OPERATOR_SKILLS " in
      *" $name "*)
        printf '%s\n' '---' "name: $name" 'description: fixture skill' 'disable-model-invocation: true' '---' '' 'Fixture body.' > "$fixture/.agents/skills/$name/SKILL.md"
        ;;
      *)
        printf '%s\n' '---' "name: $name" 'description: fixture skill' '---' '' 'Fixture body.' > "$fixture/.agents/skills/$name/SKILL.md"
        ;;
    esac
  done
  printf '@AGENTS.md\n' > "$fixture/CLAUDE.md"
  printf '# AGENTS\n' > "$fixture/AGENTS.md"
}

run_installer() {
  run_fixture=$1
  shift
  sh "$run_fixture/scripts/install-skills.sh" "$@"
}

expect_success() {
  expect_desc=$1
  expect_fixture=$2
  shift 2
  if output=$(run_installer "$expect_fixture" "$@" 2>&1); then
    ok "$expect_desc"
  else
    not_ok "$expect_desc"
    printf '%s\n' "$output" >&2
  fi
}

expect_failure() {
  expect_desc=$1
  expect_fixture=$2
  shift 2
  if output=$(run_installer "$expect_fixture" "$@" 2>&1); then
    not_ok "$expect_desc"
  else
    ok "$expect_desc"
  fi
}

assert_installed_links() {
  links_fixture=$1
  if [ ! -d "$links_fixture/.claude/skills" ]; then
    printf '  missing .claude/skills directory\n' >&2
    return 1
  fi
  for links_name in $CANONICAL_SKILLS; do
    links_path=$links_fixture/.claude/skills/$links_name
    links_expected=../../.agents/skills/$links_name
    if [ ! -L "$links_path" ]; then
      printf '  not a symlink: .claude/skills/%s\n' "$links_name" >&2
      return 1
    fi
    links_target=$(readlink "$links_path")
    if [ "$links_target" != "$links_expected" ]; then
      printf '  wrong target: .claude/skills/%s -> %s (expected %s)\n' "$links_name" "$links_target" "$links_expected" >&2
      return 1
    fi
    links_real=$(CDPATH= cd -P "$links_path" 2>/dev/null && pwd -P) || {
      printf '  broken symlink: .claude/skills/%s\n' "$links_name" >&2
      return 1
    }
    canonical_real=$(CDPATH= cd -P "$links_fixture/.agents/skills/$links_name" 2>/dev/null && pwd -P) || {
      printf '  cannot resolve canonical skill: %s\n' "$links_name" >&2
      return 1
    }
    if [ "$links_real" != "$canonical_real" ]; then
      printf '  symlink resolves elsewhere: .claude/skills/%s\n' "$links_name" >&2
      return 1
    fi
  done
  return 0
}

existing_metadata() {
  meta_fixture=$1
  meta_skip=${2:-}
  (
    cd "$meta_fixture"
    for meta_name in $CANONICAL_SKILLS; do
      if [ "$meta_name" != "$meta_skip" ]; then
        ls -ldi ".claude/skills/$meta_name"
      fi
    done
  )
}

snapshot_tree() {
  snap_dir=$1
  (
    cd "$snap_dir"
    find . -print | LC_ALL=C sort | while IFS= read -r snap_path; do
      snap_inode=$(ls -di "$snap_path" | awk '{print $1}')
      if [ -L "$snap_path" ]; then
        printf 'L %s %s -> %s\n' "$snap_inode" "$snap_path" "$(readlink "$snap_path")"
      elif [ -d "$snap_path" ]; then
        printf 'D %s %s\n' "$snap_inode" "$snap_path"
      else
        printf 'F %s %s %s\n' "$snap_inode" "$snap_path" "$(cksum < "$snap_path")"
      fi
    done
  )
}

# Fresh installation.
new_fixture
f=$fixture
expect_success "fresh install succeeds" "$f"
assert_true "fresh install creates all ten relative symlinks" assert_installed_links "$f"

# Repeated installation.
before_meta=$(existing_metadata "$f")
before_snap=$(snapshot_tree "$f")
expect_success "repeated install succeeds" "$f"
after_meta=$(existing_metadata "$f")
after_snap=$(snapshot_tree "$f")
assert_equal "repeated install preserves symlink entries" "$before_meta" "$after_meta"
assert_equal "repeated install makes no filesystem changes" "$before_snap" "$after_snap"

# Existing correct symlinks are preserved.
new_fixture
f=$fixture
mkdir -p "$f/.claude/skills"
for name in $CANONICAL_SKILLS; do
  ln -s "../../.agents/skills/$name" "$f/.claude/skills/$name"
done
before_meta=$(existing_metadata "$f")
expect_success "install succeeds with existing correct symlinks" "$f"
after_meta=$(existing_metadata "$f")
assert_equal "existing correct symlinks are preserved" "$before_meta" "$after_meta"
assert_true "existing correct symlinks remain valid" assert_installed_links "$f"

# Missing symlink is installed.
new_fixture
f=$fixture
mkdir -p "$f/.claude/skills"
for name in $CANONICAL_SKILLS; do
  if [ "$name" != testing ]; then
    ln -s "../../.agents/skills/$name" "$f/.claude/skills/$name"
  fi
done
before_meta=$(existing_metadata "$f" testing)
expect_success "install creates a missing symlink" "$f"
after_meta=$(existing_metadata "$f" testing)
assert_true "missing symlink is installed correctly" assert_installed_links "$f"
assert_equal "other symlinks are preserved when filling a gap" "$before_meta" "$after_meta"

# Incorrect symlink is refused without modification.
new_fixture
f=$fixture
mkdir -p "$f/.claude/skills"
ln -s ../../.agents/skills/testing "$f/.claude/skills/review"
before_snap=$(snapshot_tree "$f/.claude")
expect_failure "incorrect symlink is refused" "$f"
assert_output_contains "incorrect symlink error is actionable" "refusing to overwrite"
after_snap=$(snapshot_tree "$f/.claude")
assert_equal "incorrect symlink is left unchanged" "$before_snap" "$after_snap"
assert_false "incorrect symlink install creates no other links" test -e "$f/.claude/skills/requirements"

# Broken symlink is detected without unsafe replacement.
new_fixture
f=$fixture
mkdir -p "$f/.claude/skills"
ln -s ../../.agents/skills/nonexistent-review "$f/.claude/skills/review"
before_snap=$(snapshot_tree "$f/.claude")
expect_failure "broken symlink is detected" "$f"
assert_output_contains "broken symlink error is actionable" "broken symlink"
after_snap=$(snapshot_tree "$f/.claude")
assert_equal "broken symlink is left untouched" "$before_snap" "$after_snap"
assert_false "broken symlink install creates no other links" test -e "$f/.claude/skills/requirements"

# Conflicting regular file is refused without modification.
new_fixture
f=$fixture
mkdir -p "$f/.claude/skills"
printf 'keep me\n' > "$f/.claude/skills/review"
before_snap=$(snapshot_tree "$f/.claude")
expect_failure "conflicting regular file is refused" "$f"
assert_output_contains "conflicting file error is actionable" "refusing to overwrite"
after_snap=$(snapshot_tree "$f/.claude")
assert_equal "conflicting regular file is left unchanged" "$before_snap" "$after_snap"
assert_false "conflicting file install creates no other links" test -e "$f/.claude/skills/requirements"

# Conflicting directory is refused without modification.
new_fixture
f=$fixture
mkdir -p "$f/.claude/skills/review"
printf 'keep me\n' > "$f/.claude/skills/review/marker"
before_snap=$(snapshot_tree "$f/.claude")
expect_failure "conflicting directory is refused" "$f"
assert_output_contains "conflicting directory error is actionable" "conflicting directory"
after_snap=$(snapshot_tree "$f/.claude")
assert_equal "conflicting directory is left unchanged" "$before_snap" "$after_snap"
assert_false "conflicting directory install creates no other links" test -e "$f/.claude/skills/requirements"

# Missing canonical skill.
new_fixture
f=$fixture
rm -rf "$f/.agents/skills/release"
expect_failure "missing canonical skill fails install" "$f"
assert_output_contains "missing canonical skill error is actionable" "canonical skill directory missing"
expect_failure "missing canonical skill fails verify" "$f" --check
assert_false "failed install leaves .claude untouched" test -e "$f/.claude"

# Missing operator skills.
for op in $OPERATOR_SKILLS; do
  new_fixture
  f=$fixture
  rm -rf "$f/.agents/skills/$op"
  expect_failure "missing operator skill $op fails install" "$f"
  assert_output_contains "missing operator skill error is actionable" "canonical skill directory missing"
  expect_failure "missing operator skill $op fails verify" "$f" --check
done

# Operator skills must require manual invocation.
for op in $OPERATOR_SKILLS; do
  new_fixture
  f=$fixture
  printf '%s\n' '---' "name: $op" 'description: fixture skill' '---' '' 'Fixture body.' > "$f/.agents/skills/$op/SKILL.md"
  expect_failure "operator skill $op without disable-model-invocation fails install" "$f"
  expect_failure "operator skill $op without disable-model-invocation fails verify" "$f" --check
  assert_output_contains "operator invocation error is actionable" "disable-model-invocation: true"
done

# Lifecycle skills must remain automatically discoverable and metadata values
# must be valid.
new_fixture
f=$fixture
printf '%s\n' '---' 'name: testing' 'description: fixture skill' 'disable-model-invocation: true' '---' '' 'Fixture body.' > "$f/.agents/skills/testing/SKILL.md"
expect_failure "lifecycle skill with disable-model-invocation fails verify" "$f" --check
assert_output_contains "lifecycle manual invocation error is actionable" "lifecycle skill must not set disable-model-invocation: true"

new_fixture
f=$fixture
printf '%s\n' '---' 'name: project-pickup' 'description: fixture skill' 'disable-model-invocation: yes' '---' '' 'Fixture body.' > "$f/.agents/skills/project-pickup/SKILL.md"
expect_failure "invalid disable-model-invocation value fails verify" "$f" --check
assert_output_contains "invalid invocation value error is actionable" "must be true or false"

new_fixture
f=$fixture
printf '%s\n' '---' 'name: planning' 'name: planning' 'description: fixture skill' '---' '' 'Fixture body.' > "$f/.agents/skills/planning/SKILL.md"
expect_failure "duplicate frontmatter field fails verify" "$f" --check
assert_output_contains "duplicate frontmatter error is actionable" "duplicate frontmatter field"

# Only declared skills and the shared contract may appear in skill discovery
# directories; unexpected entries could shadow canonical skills.
new_fixture
f=$fixture
mkdir -p "$f/.agents/skills/extra"
printf '%s\n' '---' 'name: extra' 'description: fixture' '---' '' 'body' > "$f/.agents/skills/extra/SKILL.md"
expect_failure "unexpected canonical skill entry fails verify" "$f" --check
assert_output_contains "unexpected canonical skill error is actionable" "unexpected entry under .agents/skills: extra"

new_fixture
f=$fixture
expect_success "install before unexpected Claude entry validation" "$f"
ln -s ../../.agents/skills/review "$f/.claude/skills/extra"
expect_failure "unexpected Claude skill entry fails verify" "$f" --check
assert_output_contains "unexpected Claude skill error is actionable" "unexpected Claude skill entry .claude/skills/extra"

# The shared contract must document every declared skill.
new_fixture
f=$fixture
printf '# Shared contract\n\nLifecycle skills only.\n' > "$f/.agents/skills/CONTRACT.md"
expect_failure "contract missing declared skills fails verify" "$f" --check
assert_output_contains "contract coverage error is actionable" "does not mention declared skill"

# Missing or empty SKILL.md.
new_fixture
f=$fixture
rm "$f/.agents/skills/review/SKILL.md"
expect_failure "missing SKILL.md fails install" "$f"
expect_failure "missing SKILL.md fails verify" "$f" --check
assert_false "missing SKILL.md leaves .claude untouched" test -e "$f/.claude"

new_fixture
f=$fixture
: > "$f/.agents/skills/release/SKILL.md"
expect_failure "empty SKILL.md fails install" "$f"
expect_failure "empty SKILL.md fails verify" "$f" --check
assert_false "empty SKILL.md leaves .claude untouched" test -e "$f/.claude"

# Malformed SKILL.md frontmatter.
new_fixture
f=$fixture
printf 'No frontmatter here.\n' > "$f/.agents/skills/requirements/SKILL.md"
expect_failure "SKILL.md without frontmatter fails install" "$f"
expect_failure "SKILL.md without frontmatter fails verify" "$f" --check
assert_false "invalid SKILL.md leaves .claude untouched" test -e "$f/.claude"

new_fixture
f=$fixture
printf '%s\n' '---' 'name: testing' 'description: wrong name' '---' '' 'Fixture body.' > "$f/.agents/skills/review/SKILL.md"
expect_failure "SKILL.md with mismatched frontmatter name fails verify" "$f" --check
assert_output_contains "frontmatter name error is actionable" "frontmatter name"

new_fixture
f=$fixture
printf '%s\n' '---' 'name: architecture' 'description: ' '---' '' 'Fixture body.' > "$f/.agents/skills/architecture/SKILL.md"
expect_failure "SKILL.md with empty description fails verify" "$f" --check
assert_output_contains "description error is actionable" "missing description"

new_fixture
f=$fixture
printf '%s\n' '---' 'name: planning' 'description: fixture' '---' '' '   ' > "$f/.agents/skills/planning/SKILL.md"
expect_failure "SKILL.md with empty body fails verify" "$f" --check
assert_output_contains "body error is actionable" "empty body"

new_fixture
f=$fixture
printf '%s\n' '---' 'name: release' 'description: unterminated' > "$f/.agents/skills/release/SKILL.md"
expect_failure "SKILL.md with unterminated frontmatter fails verify" "$f" --check
assert_output_contains "unterminated frontmatter error is actionable" "frontmatter not terminated"

# Missing or empty CONTRACT.md.
new_fixture
f=$fixture
rm "$f/.agents/skills/CONTRACT.md"
expect_failure "missing CONTRACT.md fails install" "$f"
expect_failure "missing CONTRACT.md fails verify" "$f" --check

new_fixture
f=$fixture
: > "$f/.agents/skills/CONTRACT.md"
expect_failure "empty CONTRACT.md fails install" "$f"
expect_failure "empty CONTRACT.md fails verify" "$f" --check

new_fixture
f=$fixture
printf '   \n\t\n' > "$f/.agents/skills/CONTRACT.md"
expect_failure "whitespace-only CONTRACT.md fails install" "$f"
expect_failure "whitespace-only CONTRACT.md fails verify" "$f" --check

# Read-only verification.
new_fixture
f=$fixture
expect_success "install for read-only verification fixture" "$f"
before_snap=$(snapshot_tree "$f")
expect_success "verify succeeds on valid fixture" "$f" --check
after_snap=$(snapshot_tree "$f")
assert_equal "verify makes no filesystem changes" "$before_snap" "$after_snap"

new_fixture
f=$fixture
before_snap=$(snapshot_tree "$f")
expect_failure "verify fails when symlinks are missing" "$f" --check
after_snap=$(snapshot_tree "$f")
assert_equal "failing verify makes no filesystem changes" "$before_snap" "$after_snap"
assert_false "failing verify does not create .claude" test -e "$f/.claude"

# AGENTS.md must exist and be non-empty for AGENTS.md-compatible discovery.
new_fixture
f=$fixture
expect_success "install before AGENTS.md validation" "$f"
rm "$f/AGENTS.md"
expect_failure "verify fails when AGENTS.md is missing" "$f" --check
assert_output_contains "missing AGENTS.md error is actionable" "AGENTS.md missing"

new_fixture
f=$fixture
expect_success "install before empty AGENTS.md validation" "$f"
: > "$f/AGENTS.md"
expect_failure "verify fails when AGENTS.md is empty" "$f" --check
assert_output_contains "empty AGENTS.md error is actionable" "AGENTS.md is empty"

# CLAUDE.md must reference AGENTS.md.
new_fixture
f=$fixture
expect_success "install before CLAUDE.md validation" "$f"
printf '# no agent reference\n' > "$f/CLAUDE.md"
expect_failure "verify fails when CLAUDE.md does not reference AGENTS.md" "$f" --check
assert_output_contains "CLAUDE.md reference error is actionable" "does not reference AGENTS.md"

new_fixture
f=$fixture
expect_success "install before CLAUDE.md path validation" "$f"
printf 'See ../AGENTS.md.bak\n' > "$f/CLAUDE.md"
expect_failure "verify rejects CLAUDE.md with only a misleading AGENTS.md path" "$f" --check

new_fixture
f=$fixture
expect_success "install before missing CLAUDE.md validation" "$f"
rm "$f/CLAUDE.md"
expect_failure "verify fails when CLAUDE.md is missing" "$f" --check

# Global Claude configuration is untouched.
new_fixture
f=$fixture
global_home=$(mktemp -d "$tmp_root/home.XXXXXX")
mkdir -p "$global_home/.claude/skills"
printf '{"model":"sentinel"}\n' > "$global_home/.claude/settings.json"
printf 'sentinel\n' > "$global_home/.claude/skills/global-skill"
before_home=$(snapshot_tree "$global_home")
if HOME="$global_home" sh "$f/scripts/install-skills.sh" >/dev/null 2>&1; then
  ok "install succeeds with isolated HOME"
else
  not_ok "install succeeds with isolated HOME"
fi
if HOME="$global_home" sh "$f/scripts/install-skills.sh" --check >/dev/null 2>&1; then
  ok "verify succeeds with isolated HOME"
else
  not_ok "verify succeeds with isolated HOME"
fi
after_home=$(snapshot_tree "$global_home")
assert_equal "global Claude configuration is unchanged" "$before_home" "$after_home"
assert_true "isolated install created repository-local symlinks" assert_installed_links "$f"

printf '\n%d passed, %d failed\n' "$passed" "$failed"
if [ "$failed" -ne 0 ]; then
  exit 1
fi
