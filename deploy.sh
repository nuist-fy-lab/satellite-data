#!/usr/bin/env bash
set -euo pipefail
umask 077

usage() {
    cat <<'EOF'
Usage: ./deploy.sh [--dry-run] <ci-latest|ci-pr-N-SHA12> <full commit SHA>
       ./deploy.sh --check | --repair-runtime | --proxy-metrics-only

Verify a release and pass it to the local deployment adapter.
--dry-run verifies the artifacts without invoking an adapter.
Maintenance modes are handled by the configured site adapter.
Set SATELLITE_DEPLOY_PYTHON to select Python 3.11 or newer.
Set SATELLITE_DEPLOY_ADAPTER to the path of a trusted local Bash script.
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
work=
adapter=${SATELLITE_DEPLOY_ADAPTER:-"$root/deploy/site.local.sh"}
if ! "$dry_run" && [[ ! -f $adapter ]]; then
    echo "Configure SATELLITE_DEPLOY_ADAPTER or use --dry-run to verify a release." >&2
    exit 2
fi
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
fi

bash "$adapter" "$deployment" "${work:+$work/bundle}"
