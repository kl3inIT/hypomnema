#!/bin/sh
# What a worker's machine needs for this repository's checks, run by the node in a Task's new worktree
# (hypomnema.yaml, issue #186), for every profile, reviewers included (issue #718). It installs, for the worker's own
# user and without sudo, what is missing:
#
# - Go at the version go.mod names, from go.dev, checked against its SHA-256, under $HOME/.local/go. The linters and
#   generators come through `go tool`, so nothing else is installed for them.
# - Node 24, the latest 24.x from nodejs.org, checked against the release's SHASUMS256.txt (nodejs.org's "verifying
#   binaries"), under $HOME/.local/node.
# - pnpm at the version web/package.json names (packageManager), through Node's corepack; where that Node has no
#   corepack, corepack from the npm registry, checked against its SHA-512, under $HOME/.local/corepack.
#
# - ripgrep (rg), the pinned release from GitHub, checked against the release's .sha256 asset, under $HOME/.local/bin.
#
# Linux (x86_64, arm64) and macOS on Apple silicon are supported; the platform names are Buildkite agent's
# (install.sh); on any other platform the tools already on the PATH are used and ripgrep is skipped. Their commands
# are linked into $HOME/.local/bin, which the worker's PATH starts with on every OS (internal/node/runner/env.go), as
# a login shell's ~/.profile does on Debian and Ubuntu. A tool already on the PATH at the right version
# is used as it is, and a run that finds everything in place ends in a second or two.
#
# Left out, because they need sudo or an interactive install: gcc, which `make race` needs, and make itself (it has no
# official binary and building it takes a C compiler; on a Mac both come with Xcode's Command Line Tools, installed
# with `xcode-select --install`); without make, AGENTS.md says how the checks run. Playwright's Chromium is not
# installed here: it comes with the web client's packages, `pnpm --dir web install --frozen-lockfile` then
# `pnpm --dir web exec playwright install chromium` (into ~/.cache/ms-playwright), and the system libraries it needs
# are named, not installed, by `pnpm --dir web exec playwright install-deps --dry-run chromium`.
set -eu

prefix="$HOME/.local"
bin="$prefix/bin"
mkdir -p "$bin"
PATH="$bin:$PATH"
export PATH

case "$(uname -s)-$(uname -m)" in
Linux-x86_64) goarch=linux-amd64 nodearch=linux-x64 rgtarget=x86_64-unknown-linux-musl ;;
Linux-aarch64 | Linux-arm64) goarch=linux-arm64 nodearch=linux-arm64 rgtarget=aarch64-unknown-linux-gnu ;;
Darwin-arm64) goarch=darwin-arm64 nodearch=darwin-arm64 rgtarget=aarch64-apple-darwin ;;
*) goarch="" nodearch="" rgtarget="" ;;
esac

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

fetch() { curl -fsSL --retry 2 "$@"; }

# sha256_check reads "<hash>  <file>" lines on stdin and checks them in the current directory: sha256sum where there
# is one (Linux), else shasum (macOS).
sha256_check() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum -c - >/dev/null
	else
		shasum -a 256 -c - >/dev/null
	fi
}

# link puts the named commands of dir into $HOME/.local/bin.
link() {
	dir=$1
	shift
	for name in "$@"; do
		ln -sfn "$dir/$name" "$bin/$name"
	done
}

# place moves an unpacked tree to dest: beside its place first, so a half-written one is never found.
place() {
	rm -rf "$2"
	mv "$1" "$2"
}

# Go.
go_want=$(awk '$1 == "go" { print $2; exit }' go.mod)
go_dest="$prefix/go"
go_is() { [ "$("$1" env GOVERSION 2>/dev/null)" = "go$go_want" ]; }

if go_is "$go_dest/bin/go"; then
	link "$go_dest/bin" go gofmt
elif ! go_is go; then
	[ -n "$goarch" ] || {
		echo "no Go $go_want here, and this script has no Go for $(uname -s) $(uname -m)" >&2
		exit 1
	}
	file="go$go_want.$goarch.tar.gz"
	fetch -o "$tmp/$file" "https://dl.google.com/go/$file"
	echo "$(fetch "https://dl.google.com/go/$file.sha256")  $file" | (cd "$tmp" && sha256_check)
	tar -xzf "$tmp/$file" -C "$tmp"
	place "$tmp/go" "$go_dest"
	link "$go_dest/bin" go gofmt
	"$go_dest/bin/go" version
fi

# Node 24.
node_major=24
node_dest="$prefix/node"
node_is() { "$1" --version 2>/dev/null | grep -q "^v$node_major\."; }

if node_is "$node_dest/bin/node"; then
	link "$node_dest/bin" node npm npx corepack
elif ! node_is node; then
	[ -n "$nodearch" ] || {
		echo "no Node $node_major here, and this script has no Node for $(uname -s) $(uname -m)" >&2
		exit 1
	}
	base="https://nodejs.org/dist/latest-v$node_major.x"
	fetch -o "$tmp/SHASUMS256.txt" "$base/SHASUMS256.txt"
	file=$(awk -v want="-$nodearch.tar.gz" 'substr($2, length($2) - length(want) + 1) == want { print $2; exit }' \
		"$tmp/SHASUMS256.txt")
	[ -n "$file" ] || {
		echo "$base/SHASUMS256.txt names no $nodearch archive" >&2
		exit 1
	}
	fetch -o "$tmp/$file" "$base/$file"
	(cd "$tmp" && grep "  $file\$" SHASUMS256.txt | sha256_check)
	tar -xzf "$tmp/$file" -C "$tmp"
	place "$tmp/${file%.tar.gz}" "$node_dest"
	link "$node_dest/bin" node npm npx corepack
	echo "node $("$node_dest/bin/node" --version)"
fi

# ripgrep, which the workers' own tools search with. The release's archive holds one directory with rg in it.
rg_want=16.0.0
rg_have=$("$bin/rg" --version 2>/dev/null | sed -n '1s/^ripgrep //p' | cut -d' ' -f1)
if [ "$rg_have" != "$rg_want" ] && [ -z "$rgtarget" ]; then
	echo "no ripgrep installed: this script has none for $(uname -s) $(uname -m)" >&2
elif [ "$rg_have" != "$rg_want" ]; then
	rg_name="ripgrep-$rg_want-$rgtarget"
	rg_url="https://github.com/BurntSushi/ripgrep/releases/download/$rg_want/$rg_name.tar.gz"
	fetch -o "$tmp/$rg_name.tar.gz" "$rg_url"
	fetch -o "$tmp/$rg_name.tar.gz.sha256" "$rg_url.sha256"
	(cd "$tmp" && sha256_check <"$rg_name.tar.gz.sha256")
	tar -xzf "$tmp/$rg_name.tar.gz" -C "$tmp"
	rg_new=$(mktemp "$bin/rg.XXXXXX")
	cp "$tmp/$rg_name/rg" "$rg_new"
	chmod +x "$rg_new"
	mv -f "$rg_new" "$bin/rg"
	"$bin/rg" --version | head -n 1
fi

# pnpm, at the version the web client names. Corepack's shim reads packageManager in web/ and bridges/zalo/; the
# global install makes the same version its default where no package.json names one, as at the repository's root.
pnpm_want=$(sed -n 's/.*"packageManager": *"pnpm@\([^"+]*\).*/\1/p' web/package.json)
if [ "$(pnpm --version 2>/dev/null)" != "$pnpm_want" ]; then
	export COREPACK_ENABLE_DOWNLOAD_PROMPT=0
	# A Node 24 that was already there may come without corepack: a distribution's package can leave it out, and
	# Node 25 no longer bundles it (yarnpkg.com/corepack). It is then taken from the npm registry, the package
	# `npm install -g corepack` installs, checked against the integrity (SHA-512) the registry gives, under
	# $HOME/.local/corepack.
	corepack_dest="$prefix/corepack"
	if command -v corepack >/dev/null 2>&1; then
		:
	elif [ -f "$corepack_dest/dist/corepack.js" ]; then
		ln -sfn "$corepack_dest/dist/corepack.js" "$bin/corepack"
	else
		fetch -o "$tmp/corepack.json" https://registry.npmjs.org/corepack/latest
		set -- $(node -e 'const m = require(process.argv[1]); console.log(m.dist.tarball, m.dist.integrity)' \
			"$tmp/corepack.json")
		fetch -o "$tmp/corepack.tgz" "$1"
		node -e '
			const [file, want] = process.argv.slice(1);
			const [algo, sum] = want.split("-");
			const got = require("crypto").createHash(algo).update(require("fs").readFileSync(file)).digest("base64");
			if (algo !== "sha512" || got !== sum) { console.error("corepack: integrity mismatch"); process.exit(1); }
		' "$tmp/corepack.tgz" "$2"
		mkdir "$tmp/corepack"
		tar -xzf "$tmp/corepack.tgz" -C "$tmp/corepack"
		chmod +x "$tmp/corepack/package/dist/"*.js
		place "$tmp/corepack/package" "$corepack_dest"
		ln -sfn "$corepack_dest/dist/corepack.js" "$bin/corepack"
		echo "corepack $(corepack --version)"
	fi
	corepack enable --install-directory "$bin" pnpm
	corepack install --global "pnpm@$pnpm_want" >/dev/null
	echo "pnpm $(pnpm --version)"
fi
