#!/bin/sh
# Installs tm from its GitHub releases.
#
#   curl -fsSL https://raw.githubusercontent.com/ysmood/tm/main/install.sh | sh
#
# Environment:
#   TM_VERSION      release tag to install, e.g. v0.2.0 (default: the latest)
#   TM_INSTALL_DIR  where to put the binary (default: /usr/local/bin when
#                   writable, else ~/.local/bin)
set -eu

repo="ysmood/tm"

fail() {
	echo "install.sh: $*" >&2
	exit 1
}

need() {
	command -v "$1" >/dev/null 2>&1 || fail "$1 is required"
}

detect_os() {
	case "$(uname -s)" in
	Linux)
		# Termux: Android's own build, which resolves names the way Android does.
		if [ "$(uname -o 2>/dev/null)" = Android ]; then
			echo android
		else
			echo linux
		fi
		;;
	Darwin) echo darwin ;;
	*) fail "unsupported OS: $(uname -s) (download a build from https://github.com/$repo/releases)" ;;
	esac
}

detect_arch() {
	case "$(uname -m)" in
	x86_64 | amd64) echo amd64 ;;
	arm64 | aarch64) echo arm64 ;;
	*) fail "unsupported architecture: $(uname -m)" ;;
	esac
}

# download URL FILE fetches URL into FILE with curl or wget.
download() {
	if command -v curl >/dev/null 2>&1; then
		curl -fsSL "$1" -o "$2"
	elif command -v wget >/dev/null 2>&1; then
		wget -q "$1" -O "$2"
	else
		fail "curl or wget is required"
	fi
}

# sha256 FILE prints FILE's SHA-256 digest.
sha256() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | cut -d' ' -f1
	elif command -v shasum >/dev/null 2>&1; then
		shasum -a 256 "$1" | cut -d' ' -f1
	else
		fail "sha256sum or shasum is required"
	fi
}

# install_dir OS prints where to put the binary.
install_dir() {
	if [ -n "${TM_INSTALL_DIR:-}" ]; then
		echo "$TM_INSTALL_DIR"
	elif [ "$1" = android ] && [ -w "${PREFIX:-}/bin" ]; then
		echo "$PREFIX/bin" # Termux's own bin, on its PATH
	elif [ -w /usr/local/bin ]; then
		echo /usr/local/bin
	else
		echo "$HOME/.local/bin"
	fi
}

main() {
	need uname
	need tar

	os=$(detect_os)
	arch=$(detect_arch)
	asset="tm_${os}_${arch}.tar.gz"

	version="${TM_VERSION:-latest}"
	if [ "$version" = latest ]; then
		base="https://github.com/$repo/releases/latest/download"
	else
		base="https://github.com/$repo/releases/download/$version"
	fi

	tmp=$(mktemp -d)
	trap 'rm -rf "$tmp"' EXIT INT TERM

	echo "downloading $asset ($version)"
	download "$base/$asset" "$tmp/$asset"
	download "$base/checksums.txt" "$tmp/checksums.txt"

	want=$(grep " $asset\$" "$tmp/checksums.txt" | cut -d' ' -f1)
	[ -n "$want" ] || fail "$asset is not listed in checksums.txt"
	[ "$(sha256 "$tmp/$asset")" = "$want" ] || fail "checksum mismatch for $asset"

	tar -xzf "$tmp/$asset" -C "$tmp" tm

	dir=$(install_dir "$os")
	mkdir -p "$dir"
	# Install through a temporary name and rename it into place, so a tm that is
	# running keeps its old binary instead of having it overwritten under it.
	cp "$tmp/tm" "$dir/.tm.new"
	chmod 755 "$dir/.tm.new"
	mv "$dir/.tm.new" "$dir/tm"

	echo "installed tm to $dir/tm"

	case ":$PATH:" in
	*":$dir:"*) ;;
	*) echo "note: $dir is not on your PATH; add it to run tm by name" ;;
	esac
}

main "$@"
