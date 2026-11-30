#!/usr/bin/env bash
set -euo pipefail
umask 077

usage() {
    cat <<'EOF'
Usage: ./deploy.sh [--dry-run] <ci-latest|ci-pr-N-SHA12> <full commit SHA>

Verify the GitHub release and deploy its service binaries to c2ln6 via c2ln1.
--dry-run verifies the artifacts locally and exits before connecting to c2ln6.
EOF
}

case "${1:-}" in
    -h|--help) usage; exit 0 ;;
    --dry-run) dry_run=true; shift ;;
    *) dry_run=false ;;
esac
if [[ $# -ne 2 || ! $2 =~ ^[0-9a-f]{40}$ ]]; then
    usage >&2
    exit 2
fi

tag=$1
revision=$2
root=$(cd -- "$(dirname -- "$0")" && pwd -P)
work=$(mktemp -d "${TMPDIR:-/tmp}/satellite-deploy.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
printf 'Verifying %s at %s\n' "$tag" "$revision"
REPO=nuist-fy-lab/satellite-data PYTHONDONTWRITEBYTECODE=1 \
    python3 "$root/deploy/ci/release.py" stage-services \
    --tag "$tag" --expected-sha "$revision" --directory "$work/bundle"
if "$dry_run"; then
    exit 0
fi

quote_shell() {
    local escaped=${1//\'/\'\\\'\'}
    printf "'%s'" "$escaped"
}

remote=$(cat <<'REMOTE'
set -eu
test "$(hostname -s)" = c2ln6
runtime="/tmp/c2ln6-satellite-$(id -u)"
test -d "$runtime" && test -O "$runtime" && test ! -L "$runtime" || exit 1
umask 077
incoming=$(mktemp -d "$runtime/deploy.XXXXXXXX")
trap 'rm -rf -- "$incoming"' EXIT
tar -xf - -C "$incoming"
python3 "$incoming/apply-release.py" "$incoming/bundle" "$1"
REMOTE
)
remote_command="bash -c $(quote_shell "$remote") deploy $revision"
ssh_options=(-T -o BatchMode=yes -o StrictHostKeyChecking=yes -o ConnectTimeout=8)
gateway_command="ssh ${ssh_options[*]} c2ln6 $(quote_shell "$remote_command")"
# The gateway receives the locally assembled and quoted inner SSH command.
# shellcheck disable=SC2029
COPYFILE_DISABLE=1 tar -cf - -C "$root/deploy" apply-release.py -C "$work" bundle |
    ssh "${ssh_options[@]}" c2ln1 "$gateway_command"
