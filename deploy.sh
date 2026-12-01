#!/usr/bin/env bash
set -euo pipefail
umask 077

usage() {
    cat <<'EOF'
Usage: ./deploy.sh [--dry-run] <ci-latest|ci-pr-N-SHA12> <full commit SHA>

Verify the GitHub release and deploy its service binaries to c2ln7 via c2ln1.
--dry-run verifies the artifacts locally and exits before connecting to c2ln7.
Set SATELLITE_DEPLOY_PYTHON to select the workstation Python (3.11 or newer).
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
python_bin=${SATELLITE_DEPLOY_PYTHON:-}
if [[ -z $python_bin ]]; then
    python_bin=$(command -v python3.11 || command -v python3 || true)
fi
if [[ -z $python_bin ]] || ! "$python_bin" -c 'import sys; sys.exit(sys.version_info < (3, 11))'; then
    printf 'Python 3.11 or newer is required. Set SATELLITE_DEPLOY_PYTHON if needed.\n' >&2
    exit 2
fi
root=$(cd -- "$(dirname -- "$0")" && pwd -P)
work=$(mktemp -d "${TMPDIR:-/tmp}/satellite-deploy.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
printf 'Verifying %s at %s\n' "$tag" "$revision"
REPO=nuist-fy-lab/satellite-data PYTHONDONTWRITEBYTECODE=1 \
    "$python_bin" "$root/deploy/ci/release.py" stage-services \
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
test "$(hostname -s)" = c2ln7
if ! command -v python3.11 >/dev/null 2>&1; then
    . /etc/profile.d/modules.sh
    module load python/3.11.12
fi
runtime="/tmp/c2ln7-satellite-$(id -u)"
test -d "$runtime" && test -O "$runtime" && test ! -L "$runtime" || exit 1
umask 077
incoming=$(mktemp -d "$runtime/deploy.XXXXXXXX")
trap 'rm -rf -- "$incoming"' EXIT
tar -xf - -C "$incoming"
python3.11 "$incoming/apply-release.py" "$incoming/bundle" "$1"
REMOTE
)
remote_command="bash -c $(quote_shell "$remote") deploy $revision"
ssh_options=(-T -o BatchMode=yes -o StrictHostKeyChecking=yes -o ConnectTimeout=8)
gateway_command="ssh ${ssh_options[*]} c2ln7 $(quote_shell "$remote_command")"
# The gateway receives the locally assembled and quoted inner SSH command.
# shellcheck disable=SC2029
COPYFILE_DISABLE=1 tar -cf - -C "$root/deploy" apply-release.py -C "$work" bundle |
    ssh "${ssh_options[@]}" c2ln1 "$gateway_command"
