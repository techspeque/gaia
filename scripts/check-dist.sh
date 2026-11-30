#!/bin/sh
# check-dist.sh DIR: checks a GoReleaser output directory holds exactly the
# release artifacts: one archive per release target, a SHA256SUMS that
# lists every archive with a matching sha256, and one SBOM per archive.
# When any .sigstore.json bundle is present (a real, signed release), every
# archive and SHA256SUMS must have one.
set -eu

dir=${1:?usage: check-dist.sh DIR}
targets="darwin-amd64 darwin-arm64 linux-amd64 linux-arm64 windows-amd64 windows-arm64"

fail() {
	echo "check-dist: $*" >&2
	exit 1
}

sha256() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | cut -d' ' -f1
	else
		shasum -a 256 "$1" | cut -d' ' -f1
	fi
}

[ -f "$dir/SHA256SUMS" ] || fail "no SHA256SUMS in $dir"

signed=no
if ls "$dir"/*.sigstore.json >/dev/null 2>&1; then
	signed=yes
	[ -f "$dir/SHA256SUMS.sigstore.json" ] || fail "no signature bundle for SHA256SUMS"
fi

n=0
for t in $targets; do
	case $t in windows-*) ext=zip ;; *) ext=tar.gz ;; esac
	set -- "$dir"/gaia-v*-"$t".$ext
	[ $# -eq 1 ] && [ -f "$1" ] || fail "want exactly one $t archive, found: $*"
	a=$1
	name=$(basename "$a")
	want=$(awk -v f="$name" '$2 == f { print $1 }' "$dir/SHA256SUMS")
	[ -n "$want" ] || fail "$name is not in SHA256SUMS"
	[ "$want" = "$(sha256 "$a")" ] || fail "$name does not match its checksum"
	[ -s "$a.sbom.json" ] || fail "no SBOM for $name"
	if [ $signed = yes ]; then
		[ -f "$a.sigstore.json" ] || fail "no signature bundle for $name"
	fi
	n=$((n + 1))
done

archives=$(ls "$dir" | grep -cE '\.(tar\.gz|zip)$' || true)
[ "$archives" -eq 6 ] || fail "want 6 archives, found $archives"
echo "check-dist: $n archives, SHA256SUMS and $n SBOMs OK (signed: $signed)"
