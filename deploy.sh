#!/usr/bin/env bash
set -euo pipefail
umask 077

usage() {
    cat <<'EOF'
Usage: ./deploy.sh [--dry-run] <ci-latest|ci-pr-N-SHA12> <full commit SHA>
       ./deploy.sh --check | --repair-runtime | --proxy-metrics-only

Verify the GitHub release and deploy its service binaries to the active Slurm infra-pool via c2ln1.
Normal deployment reconciles the Satellite runtime and checks services before and after activation.
--check inspects the active release, runtime, sockets and proxy summary without changing the site.
--repair-runtime reconciles runtime paths and verifies services without installing a release.
--proxy-metrics-only repairs and verifies the configured metrics forwarder without deploying binaries.
--dry-run verifies the artifacts locally and exits before connecting to the cluster.
Set SATELLITE_DEPLOY_PYTHON to select the workstation Python (3.11 or newer).
Set SATELLITE_DEPLOY_GATEWAY to select the Slurm login host (default c2ln1).
EOF
}

dry_run=false
mode=
case "${1:-}" in
    -h|--help) usage; exit 0 ;;
    --dry-run) dry_run=true; shift ;;
    --check|--repair-runtime|--proxy-metrics-only) mode=$1; shift ;;
esac
root=$(cd -- "$(dirname -- "$0")" && pwd -P)
archive=(-C "$root/deploy" apply-release.py)
if [[ -n $mode ]]; then
    if [[ $# -ne 0 ]]; then
        usage >&2
        exit 2
    fi
    deployment=$mode
else
    if [[ $# -ne 2 || ! $2 =~ ^[0-9a-f]{40}$ ]]; then
        usage >&2
        exit 2
    fi
    tag=$1
    deployment=$2
    python_bin=${SATELLITE_DEPLOY_PYTHON:-}
    if [[ -z $python_bin ]]; then
        python_bin=$(command -v python3.11 || command -v python3 || true)
        if command -v uv >/dev/null 2>&1 && ! "$python_bin" -c 'import sys; sys.exit(sys.version_info < (3, 11))' 2>/dev/null; then
            python_bin=$(uv python find --no-project --no-python-downloads '>=3.11' || true)
        fi
    fi
    if [[ -z $python_bin ]] || ! "$python_bin" -c 'import sys; sys.exit(sys.version_info < (3, 11))'; then
        printf 'Python 3.11 or newer is required. Set SATELLITE_DEPLOY_PYTHON if needed.\n' >&2
        exit 2
    fi
    work=$(mktemp -d "${TMPDIR:-/tmp}/satellite-deploy.XXXXXXXX")
    trap 'rm -rf -- "$work"' EXIT
    printf 'Verifying %s at %s\n' "$tag" "$deployment"
    REPO=nuist-fy-lab/satellite-data PYTHONDONTWRITEBYTECODE=1 \
        "$python_bin" "$root/deploy/ci/release.py" stage-services \
        --tag "$tag" --expected-sha "$deployment" --directory "$work/bundle"
    if "$dry_run"; then
        exit 0
    fi
    archive+=(-C "$work" bundle)
fi

quote_shell() {
    local escaped=${1//\'/\'\\\'\'}
    printf "'%s'" "$escaped"
}

remote=$(cat <<'REMOTE'
set -euo pipefail
allocations=$(squeue --noheader --user "$(id -un)" --name infra-pool --states RUNNING --format '%i %D %N')
job=
while read -r candidate nodes hostname; do
    [[ $candidate =~ ^[0-9]+$ && $nodes == 1 && $hostname =~ ^[a-zA-Z0-9][a-zA-Z0-9.-]*$ ]] || continue
    [[ -s "$HOME/.local/state/infra-pool/jobs/$candidate/stack/active" ]] || continue
    if [[ -n $job ]]; then
        printf 'Multiple running infra-pool allocations have an active marker\n' >&2
        exit 1
    fi
    job=$candidate
    node=$hostname
done <<< "$allocations"
if [[ -z $job ]]; then
    printf 'No active single-node infra-pool allocation found\n' >&2
    exit 1
fi
printf 'Using infra-pool job %s on %s\n' "$job" "$node"
installer=$(cat <<'INSTALL'
set -euo pipefail
[[ "${SLURM_JOB_ID:-}" == "$2" && "$(hostname -s)" == "${3%%.*}" ]]
umask 077
incoming=$(mktemp -d "${TMPDIR:-/tmp}/satellite-deploy.XXXXXXXX")
trap 'rm -rf -- "$incoming"' EXIT
tar -xf - -C "$incoming"
python_bin=$(command -v python3.11 || command -v python3 || true)
if [[ -z $python_bin ]] || ! "$python_bin" -c 'import sys; sys.exit(sys.version_info < (3, 11))'; then
    python_bin="$HOME/miniconda3/bin/python"
fi
if [[ $1 == --proxy-metrics-only || $1 == --check || $1 == --repair-runtime ]]; then
    args=("$1")
else
    args=("$incoming/bundle" "$1")
fi
PYTHONDONTWRITEBYTECODE=1 "$python_bin" "$incoming/apply-release.py" "${args[@]}"
INSTALL
)
exec srun --jobid="$job" --nodelist="$node" --immediate=10 --overlap --nodes=1 --ntasks=1 --cpus-per-task=1 \
    bash -c "$installer" deploy "$1" "$job" "$node"
REMOTE
)
COPYFILE_DISABLE=1 tar --format=ustar -cf - "${archive[@]}" |
    ssh -T -o BatchMode=yes -o StrictHostKeyChecking=yes -o ConnectTimeout=8 -o ServerAliveInterval=15 \
        -- "${SATELLITE_DEPLOY_GATEWAY:-c2ln1}" "bash -c $(quote_shell "$remote") deploy $deployment"
