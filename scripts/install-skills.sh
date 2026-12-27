#!/bin/sh
# Install and validate repository-local Claude Code skill symlinks.
#
# Default mode creates missing .claude/skills/<name> symlinks. --check validates
# lifecycle and operator skills, Claude symlinks, AGENTS.md, and CLAUDE.md without modifying files.

set -eu

# Lifecycle skills are scheduled by Detent; operator skills are manually invoked.
LIFECYCLE_SKILLS="requirements architecture planning implementation testing documentation review release"
OPERATOR_SKILLS="skill-review project-pickup"
CANONICAL_SKILLS="$LIFECYCLE_SKILLS $OPERATOR_SKILLS"

usage() {
  cat <<'EOF'
Usage: scripts/install-skills.sh [--check]

Validate lifecycle and operator skills and create any missing relative Claude
skill symlinks under .claude/skills/ without overwriting conflicts.

  --check       validate lifecycle and operator skills, symlinks, AGENTS.md, and CLAUDE.md (read-only)
  -h, --help    show this help
EOF
}

fail() {
  printf 'install-skills: %s\n' "$*" >&2
  exit 1
}

case ${1:-} in
  "") mode=install ;;
  --check) mode=check ;;
  -h|--help)
    usage
    exit 0
    ;;
  *)
    printf 'install-skills: unknown argument: %s\n' "$1" >&2
    usage >&2
    exit 2
    ;;
esac
if [ "$#" -gt 1 ]; then
  printf 'install-skills: too many arguments\n' >&2
  usage >&2
  exit 2
fi

case $0 in
  */*) script_dir=${0%/*} ;;
  *) script_dir=. ;;
esac
script_dir=$(CDPATH= cd "$script_dir" && pwd)
repo_root=$(CDPATH= cd "$script_dir/.." && pwd)

canonical_root=$repo_root/.agents/skills
claude_dir=$repo_root/.claude
claude_root=$claude_dir/skills
contract=$canonical_root/CONTRACT.md

resolve_dir() {
  (CDPATH= cd -P "$1" 2>/dev/null && pwd -P)
}

is_operator_skill() {
  for ios_name in $OPERATOR_SKILLS; do
    if [ "$ios_name" = "$1" ]; then
      return 0
    fi
  done
  return 1
}

is_canonical_skill() {
  for ics_name in $CANONICAL_SKILLS; do
    if [ "$ics_name" = "$1" ]; then
      return 0
    fi
  done
  return 1
}

validate_skill_file() {
  vsf_name=$1
  vsf_file=$2
  vsf_manual=0
  if is_operator_skill "$vsf_name"; then
    vsf_manual=1
  fi
  if ! vsf_error=$(awk -v want="$vsf_name" -v manual="$vsf_manual" '
    NR == 1 {
      if ($0 != "---") {
        bad = "missing frontmatter"
      }
      next
    }
    bad != "" { next }
    !closed && $0 == "---" {
      closed = 1
      next
    }
    !closed {
      line = $0
      gsub(/^[[:space:]]+|[[:space:]]+$/, "", line)
      if (line ~ /^name:/) {
        if (name_seen) { bad = "duplicate frontmatter field: name" }
        name_seen = 1
        name = substr(line, 6)
        gsub(/^[[:space:]]+|[[:space:]]+$/, "", name)
      } else if (line ~ /^description:/) {
        if (description_seen) { bad = "duplicate frontmatter field: description" }
        description_seen = 1
        description = substr(line, 13)
        gsub(/^[[:space:]]+|[[:space:]]+$/, "", description)
      } else if (line ~ /^disable-model-invocation:/) {
        if (invocation_seen) { bad = "duplicate frontmatter field: disable-model-invocation" }
        invocation_seen = 1
        invocation = substr(line, 26)
        gsub(/^[[:space:]]+|[[:space:]]+$/, "", invocation)
      }
      next
    }
    {
      if ($0 ~ /[^[:space:]]/) {
        body = 1
      }
    }
    END {
      if (bad != "") {
        print bad
        exit 1
      }
      if (!closed) {
        print "frontmatter not terminated"
        exit 1
      }
      if (name != want) {
        printf "frontmatter name is %s, expected %s\n", (name == "" ? "<empty>" : name), want
        exit 1
      }
      if (description == "") {
        print "missing description"
        exit 1
      }
      if (invocation_seen && invocation != "true" && invocation != "false") {
        print "disable-model-invocation must be true or false"
        exit 1
      }
      if (manual == "1" && invocation != "true") {
        print "operator skill must set disable-model-invocation: true"
        exit 1
      }
      if (manual != "1" && invocation == "true") {
        print "lifecycle skill must not set disable-model-invocation: true"
        exit 1
      }
      if (!body) {
        print "empty body"
        exit 1
      }
    }
  ' "$vsf_file"); then
    fail "invalid canonical skill file .agents/skills/$vsf_name/SKILL.md: ${vsf_error:-unknown validation error}"
  fi
}

validate_canonical() {
  if [ -L "$repo_root/.agents" ]; then
    fail "conflicting symlink at .agents (expected a directory)"
  fi
  if [ -L "$canonical_root" ]; then
    fail "conflicting symlink at .agents/skills (expected a directory)"
  fi
  [ -d "$canonical_root" ] || fail "canonical skills directory not found: .agents/skills"
  for name in $CANONICAL_SKILLS; do
    skill_dir=$canonical_root/$name
    skill_file=$skill_dir/SKILL.md
    if [ -L "$skill_dir" ]; then
      fail "canonical skill directory must not be a symlink: .agents/skills/$name"
    fi
    [ -d "$skill_dir" ] || fail "canonical skill directory missing: .agents/skills/$name"
    if [ -L "$skill_file" ] || [ ! -f "$skill_file" ]; then
      fail "canonical skill file missing or not a regular file: .agents/skills/$name/SKILL.md"
    fi
    [ -s "$skill_file" ] || fail "canonical skill file is empty: .agents/skills/$name/SKILL.md"
    validate_skill_file "$name" "$skill_file"
  done
  for entry in "$canonical_root"/*; do
    [ -e "$entry" ] || [ -L "$entry" ] || continue
    base=${entry##*/}
    [ "$base" = "CONTRACT.md" ] && continue
    is_canonical_skill "$base" || fail "unexpected entry under .agents/skills: $base (remove it or declare it in the lifecycle/operator skill sets)"
  done
  if [ -L "$contract" ] || [ ! -f "$contract" ]; then
    fail "shared contract missing or not a regular file: .agents/skills/CONTRACT.md"
  fi
  if [ ! -s "$contract" ] || ! grep -q '[^[:space:]]' "$contract"; then
    fail "shared contract is empty: .agents/skills/CONTRACT.md"
  fi
  for name in $CANONICAL_SKILLS; do
    grep -Eq "(^|[^[:alnum:]_-])$name([^[:alnum:]_-]|$)" "$contract" || fail "shared contract does not mention declared skill: $name (.agents/skills/CONTRACT.md)"
  done
}

validate_claude_paths() {
  if [ -L "$claude_dir" ]; then
    fail "conflicting symlink at .claude (expected a directory); refusing to overwrite"
  fi
  if [ -e "$claude_dir" ] && [ ! -d "$claude_dir" ]; then
    fail "conflicting non-directory path at .claude; refusing to overwrite"
  fi
  if [ -L "$claude_root" ]; then
    fail "conflicting symlink at .claude/skills (expected a directory); refusing to overwrite"
  fi
  if [ -e "$claude_root" ] && [ ! -d "$claude_root" ]; then
    fail "conflicting non-directory path at .claude/skills; refusing to overwrite"
  fi
}

# Returns 0 for a correct existing symlink, 1 when the symlink is missing, and
# exits nonzero with an actionable error for any conflict.
check_symlink() {
  cs_name=$1
  cs_link=$claude_root/$cs_name
  cs_rel=.claude/skills/$cs_name
  cs_expected=../../.agents/skills/$cs_name

  if [ -L "$cs_link" ]; then
    cs_target=$(readlink "$cs_link") || fail "cannot read symlink: $cs_rel"
    if [ "$cs_target" != "$cs_expected" ]; then
      if [ -e "$cs_link" ]; then
        fail "incorrect symlink $cs_rel -> $cs_target (expected $cs_expected); refusing to overwrite"
      fi
      fail "broken symlink $cs_rel -> $cs_target (expected $cs_expected); refusing to replace"
    fi
    cs_link_real=$(resolve_dir "$cs_link") || fail "broken symlink $cs_rel -> $cs_target; refusing to replace"
    cs_canonical_real=$(resolve_dir "$canonical_root/$cs_name") || fail "cannot resolve canonical skill directory: .agents/skills/$cs_name"
    if [ "$cs_link_real" != "$cs_canonical_real" ]; then
      fail "symlink $cs_rel resolves to $cs_link_real, expected $cs_canonical_real; refusing to overwrite"
    fi
    return 0
  fi
  if [ -e "$cs_link" ]; then
    if [ -d "$cs_link" ]; then
      fail "conflicting directory at $cs_rel; refusing to overwrite"
    fi
    fail "conflicting non-symlink path at $cs_rel; refusing to overwrite"
  fi
  return 1
}

validate_claude_entries() {
  [ -d "$claude_root" ] || return 0
  for entry in "$claude_root"/*; do
    [ -e "$entry" ] || [ -L "$entry" ] || continue
    base=${entry##*/}
    is_canonical_skill "$base" || fail "unexpected Claude skill entry .claude/skills/$base; remove it or declare it so it cannot shadow canonical skills"
  done
}

validate_claude_md() {
  agents_md=$repo_root/AGENTS.md
  if [ -L "$agents_md" ] || [ ! -f "$agents_md" ]; then
    fail "AGENTS.md missing or not a regular file"
  fi
  if [ ! -s "$agents_md" ] || ! grep -q '[^[:space:]]' "$agents_md"; then
    fail "AGENTS.md is empty"
  fi
  claude_md=$repo_root/CLAUDE.md
  if [ -L "$claude_md" ] || [ ! -f "$claude_md" ]; then
    fail "CLAUDE.md missing or not a regular file"
  fi
  grep -Eq '(^|[[:space:]@])AGENTS\.md([[:space:]]|$)' "$claude_md" || fail "CLAUDE.md does not reference AGENTS.md"
}

validate_canonical
validate_claude_paths
validate_claude_entries

if [ "$mode" = check ]; then
  for name in $CANONICAL_SKILLS; do
    check_symlink "$name" || fail "missing Claude skill symlink: .claude/skills/$name (run 'make install-skills')"
  done
  validate_claude_md
  printf 'Claude skill symlinks verified (10 skills).\n'
  exit 0
fi

missing=
for name in $CANONICAL_SKILLS; do
  if check_symlink "$name"; then
    :
  else
    missing="$missing $name"
  fi
done

if [ -n "$missing" ]; then
  mkdir -p "$claude_root"
  for name in $missing; do
    ln -s "../../.agents/skills/$name" "$claude_root/$name" || fail "failed to create symlink: .claude/skills/$name"
    printf 'installed .claude/skills/%s -> ../../.agents/skills/%s\n' "$name" "$name"
  done
fi
printf 'Claude skill symlinks are ready (10 skills).\n'
