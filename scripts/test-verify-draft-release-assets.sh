#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf -- "${tmp:?}"' EXIT
dist="$tmp/dist"; remote="$tmp/remote"; bin="$tmp/bin"
mkdir -p "$dist" "$remote" "$bin"
printf 'archive bytes\n' > "$dist/StePanel_0.9.0_linux_amd64.tar.gz"
printf 'archive bytes\n' > "$remote/StePanel_0.9.0_linux_amd64.tar.gz"
printf 'checksum\n' > "$dist/SHA256SUMS"; cp "$dist/SHA256SUMS" "$remote/SHA256SUMS"
printf 'sbom\n' > "$dist/SBOM.spdx.json"; cp "$dist/SBOM.spdx.json" "$remote/SBOM.spdx.json"
printf 'evidence\n' > "$dist/RELEASE_EVIDENCE.md"; cp "$dist/RELEASE_EVIDENCE.md" "$remote/RELEASE_EVIDENCE.md"
cat > "$bin/gh" <<'MOCK'
#!/usr/bin/env bash
set -euo pipefail
if [[ $1 == api ]]; then
  printf '{"tag_name":"v0.9.0-beta.1","draft":true}\n'
  exit 0
fi
[[ $1 == release && $2 == download ]] || exit 97
shift 2
tag=$1; shift
[[ $tag == v0.9.0-beta.1 ]] || exit 96
patterns=()
while (( $# > 0 )); do
  case $1 in
    --dir) dest=$2; shift 2 ;;
    --pattern) patterns+=("$2"); shift 2 ;;
    *) exit 95 ;;
  esac
done
for source in "$MOCK_RELEASE_DIR"/*; do
  name=${source##*/}
  for pattern in "${patterns[@]}"; do
    if [[ $name == $pattern ]]; then cp "$source" "$dest/$name"; break; fi
  done
done
MOCK
chmod +x "$bin/gh"
export PATH="$bin:$PATH" MOCK_RELEASE_DIR="$remote" GITHUB_REPOSITORY=cyberducttape/StePanel
bash "$root/scripts/verify-draft-release-assets.sh" "$dist" v0.9.0-beta.1

printf 'changed after verification\n' > "$remote/SHA256SUMS"
if bash "$root/scripts/verify-draft-release-assets.sh" "$dist" v0.9.0-beta.1 >/dev/null 2>&1; then
  echo 'draft release verifier accepted a modified uploaded artifact' >&2
  exit 1
fi
echo 'draft release byte comparison contract passed'
