#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf -- "${tmp:?}"' EXIT
dist="$tmp/dist"; remote="$tmp/remote"; bin="$tmp/bin"
mkdir -p "$dist" "$remote" "$bin"
printf 'archive bytes\n' > "$dist/StePanel_0.9.0_linux_amd64.tar.gz"
printf 'checksum\n' > "$dist/SHA256SUMS"
printf 'sbom\n' > "$dist/SBOM.spdx.json"
printf 'evidence\n' > "$dist/RELEASE_EVIDENCE.md"
reset_remote() { rm -f "${remote:?}"/*; cp "$dist"/* "$remote/"; }

# The mock follows GitHub's semantics: a draft is reachable only by release
# id (releases/tags/{tag} returns 404 for it), and assets download by id.
cat > "$bin/gh" <<'MOCK'
#!/usr/bin/env bash
set -euo pipefail
[[ $1 == api ]] || exit 97
shift
accept=''
if [[ $1 == -H ]]; then accept=$2; shift 2; fi
path=$1
case $path in
  repos/cyberducttape/StePanel/releases/tags/*)
    echo 'gh: Not Found (HTTP 404)' >&2; exit 1 ;;
  "repos/cyberducttape/StePanel/releases/$MOCK_RELEASE_ID")
    {
      printf '{"id":%s,"tag_name":"%s","draft":%s,"assets":[' "$MOCK_RELEASE_ID" "$MOCK_RELEASE_TAG" "${MOCK_DRAFT:-true}"
      index=0
      for source in "$MOCK_RELEASE_DIR"/*; do
        (( index == 0 )) || printf ','
        index=$((index + 1))
        printf '{"id":%s,"name":"%s"}' "$((900 + index))" "${source##*/}"
      done
      printf ']}\n'
    } ;;
  repos/cyberducttape/StePanel/releases/assets/*)
    [[ $accept == 'Accept: application/octet-stream' ]] || exit 94
    wanted=$(( ${path##*/} - 900 ))
    index=0
    for source in "$MOCK_RELEASE_DIR"/*; do
      index=$((index + 1))
      if (( index == wanted )); then cat -- "$source"; exit 0; fi
    done
    exit 1 ;;
  *) echo 'gh: Not Found (HTTP 404)' >&2; exit 1 ;;
esac
MOCK
chmod +x "$bin/gh"
export PATH="$bin:$PATH" MOCK_RELEASE_DIR="$remote" MOCK_RELEASE_ID=506102615 MOCK_RELEASE_TAG=v0.9.0-beta.3 GITHUB_REPOSITORY=cyberducttape/StePanel
verify() { bash "$root/scripts/verify-draft-release-assets.sh" "$dist" v0.9.0-beta.3 "${1:-506102615}"; }
expect_reject() {
  local label=$1; shift
  if "$@" >/dev/null 2>&1; then echo "draft release verifier accepted $label" >&2; exit 1; fi
}

reset_remote
verify >/dev/null || { echo 'draft release verifier rejected an exact draft reachable only by id' >&2; exit 1; }

reset_remote; printf 'changed after verification\n' > "$remote/SHA256SUMS"
expect_reject 'a modified uploaded artifact' verify
reset_remote; printf 'extra\n' > "$remote/unexpected.txt"
expect_reject 'an unexpected extra asset' verify
reset_remote; rm "$remote/SBOM.spdx.json"
expect_reject 'a draft missing an asset' verify
reset_remote
expect_reject 'a different release id' verify 506102616
MOCK_RELEASE_TAG=v0.9.0-beta.2 expect_reject 'a draft for another tag' verify
MOCK_DRAFT=false expect_reject 'an already published release' verify
expect_reject 'a non-numeric release id' verify 'v0.9.0-beta.3'
echo 'draft release byte comparison contract passed'
