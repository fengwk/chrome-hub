#!/usr/bin/env bash
set -euo pipefail
trap 'echo "Skill test failed at line $LINENO" >&2' ERR

root=$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd -P)
skill=$root/skills/chrome-hub
[[ $(find "$root/skills" -name SKILL.md) == "$skill/SKILL.md" ]]
grep -Fxq 'name: chrome-hub' "$skill/SKILL.md"
grep -Eq '^description:[[:space:]]*[^[:space:]]' "$skill/SKILL.md"
grep -Fq '(references/playbooks.md)' "$skill/SKILL.md"
grep -Fq '(references/diagnostics-and-network.md)' "$skill/SKILL.md"
[[ -s $skill/references/playbooks.md ]]
[[ -s $skill/references/diagnostics-and-network.md ]]
[[ -x $skill/scripts/chrome-hub.mjs ]]
[[ -s $skill/scripts/README.md ]]
[[ ! -e $skill/references/commands.md ]]
[[ ! -e $skill/references/setup-cli.md ]]

tmp=$(mktemp -d "${TMPDIR:-/tmp}/chrome-hub.XXXXXXXX")
trap 'rm -rf -- "$tmp"' EXIT
export HOME="$tmp/test home"
cd "$tmp"
installer=$root/scripts/install-skill.sh
agents=$HOME/.agents/skills/chrome-hub
claude=$HOME/.claude/skills/chrome-hub

reject() {
    if bash "$installer" "$@" >/dev/null 2>&1; then
        echo "Unexpected success: $*" >&2
        exit 1
    fi
}

bash "$installer" -h >/dev/null
bash "$installer" --help >/dev/null
reject ''
reject --unknown
reject --force --force
reject --help extra
HOME='' reject
HOME=relative reject
[[ ! -e $HOME && ! -e relative ]]

check_links() {
    for link in "$agents" "$claude"; do
        [[ -L $link && $link -ef $skill ]]
    done
}

bash "$installer"
check_links
rm "$agents" "$claude"
ln -s "$tmp/missing" "$agents"
ln -s "$tmp" "$claude"
bash "$installer"
[[ $(readlink "$agents") == "$tmp/missing" && $claude -ef $tmp ]]
bash "$installer" --force
check_links

rm "$agents" "$claude"
mkdir "$agents"
echo keep > "$claude"
bash "$installer"
bash "$installer" --force
[[ -d $agents && ! -L $agents && ! -e $agents/chrome-hub ]]
[[ -f $claude && $(<"$claude") == keep ]]
node --test "$skill/scripts/tests/chrome-hub.test.mjs"
echo 'Skill installation tests passed.'
