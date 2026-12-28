#!/usr/bin/env bash
set -euo pipefail

usage() {
    cat <<'EOF'
Usage: bash scripts/install-skill.sh [--force]
Link skills/chrome-hub into $HOME/.agents/skills and $HOME/.claude/skills.
Existing entries are skipped. HOME must be an absolute path.
  --force     Replace symlinks only, never real files or directories.
  -h, --help  Show this help.
EOF
}

force=false
case "$#:${1-}" in
    0:) ;;
    1:--force) force=true ;;
    1:-h|1:--help) usage; exit 0 ;;
    *) usage >&2; exit 2 ;;
esac

if [[ ${HOME-} != /* ]]; then
    echo 'Set HOME to an absolute path before installing.' >&2
    exit 2
fi
root=$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd -P)
skill=$root/skills/chrome-hub
for file in \
    SKILL.md \
    references/playbooks.md \
    references/diagnostics-and-network.md \
    scripts/chrome-hub.mjs \
    scripts/README.md \
    scripts/src/archive.mjs \
    scripts/src/http.mjs \
    scripts/src/installer.mjs \
    scripts/src/runtime.mjs; do
    if [[ ! -f $skill/$file || ! -s $skill/$file ]]; then
        echo "Missing or empty skill file: $skill/$file" >&2
        exit 1
    fi
done

for dir in "$HOME/.agents/skills" "$HOME/.claude/skills"; do
    dest=$dir/chrome-hub
    if [[ -L $dest && $force == true ]]; then
        rm -- "$dest"
    elif [[ -e $dest || -L $dest ]]; then
        echo "Skipped existing entry: $dest"
        continue
    fi
    mkdir -p "$dir"
    ln -s "$skill" "$dest"
    echo "Linked $dest -> $skill"
done
