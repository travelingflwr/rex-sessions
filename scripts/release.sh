#!/bin/sh
# Release Rex Sessions: build rexs for macOS and Linux and rexs-ui for Apple Silicon Macs,
# publish a GitHub release, and update the Homebrew formula in travelingflwr/homebrew-tap.
#
# Usage: scripts/release.sh vX.Y.Z [notes-file]
#        scripts/release.sh --build vX.Y.Z   build dist/vX.Y.Z only: no tag, no release, no tap
set -eu

build_only=
if [ "${1:-}" = "--build" ]; then build_only=1; shift; fi
version=${1:?usage: scripts/release.sh [--build] vX.Y.Z [notes-file]}
notes=${2:-}
case $version in v[0-9]*) ;; *) echo "version must look like v0.1.0" >&2; exit 2 ;; esac
plain=${version#v}
repo=travelingflwr/rex-sessions
tap=travelingflwr/homebrew-tap
root=$(cd "$(dirname "$0")/.." && pwd)
dist="$root/dist/$version"

cd "$root"
if [ -z "$build_only" ] && [ -n "$(git status --porcelain)" ]; then
  echo "commit your changes first" >&2
  exit 1
fi
go vet ./...
go test ./...

# The Rune view: Apple Silicon Macs only (it needs Metal; Intel Macs and Linux use the text view).
(cd ui && cargo build --release --locked)
ui_bin="$root/ui/target/release/rexs-ui"

rm -rf "$dist"
mkdir -p "$dist"
for target in darwin/arm64 darwin/amd64 linux/arm64 linux/amd64; do
  os=${target%/*}
  arch=${target#*/}
  # No version in the name, so .../releases/latest/download/NAME always works.
  name="rex-sessions_${os}_${arch}"
  stage="$dist/$name"
  mkdir -p "$stage"
  GOOS=$os GOARCH=$arch CGO_ENABLED=0 go build -trimpath \
    -ldflags "-s -w -X main.version=$version" -o "$stage/rexs" .
  cp LICENSE README.md rex/rexs.lua "$stage/"
  files="rexs rexs.lua LICENSE README.md"
  if [ "$target" = darwin/arm64 ]; then
    cp "$ui_bin" "$stage/rexs-ui"
    files="rexs rexs-ui rexs.lua LICENSE README.md"
  fi
  # Files at the top, so `tar -xz -C ~/.local/bin rexs rexs-ui` installs them.
  # shellcheck disable=SC2086
  tar -C "$stage" -czf "$dist/$name.tar.gz" $files
  rm -rf "$stage"
  echo "built $name.tar.gz"
done
(cd "$dist" && shasum -a 256 ./*.tar.gz | sed 's| \./| |' > checksums.txt)

if [ -n "$build_only" ]; then
  echo "built $dist (nothing published)"
  exit 0
fi

git tag -a "$version" -m "Rex Sessions $version"
git push origin "$version"
if [ -n "$notes" ]; then
  gh release create "$version" "$dist"/*.tar.gz "$dist/checksums.txt" --repo "$repo" --title "Rex Sessions $version" --notes-file "$notes"
else
  gh release create "$version" "$dist"/*.tar.gz "$dist/checksums.txt" --repo "$repo" --title "Rex Sessions $version" --generate-notes
fi

# The Homebrew formula.
sum() { grep "rex-sessions_$1.tar.gz" "$dist/checksums.txt" | cut -d' ' -f1; }
url="https://github.com/$repo/releases/download/$version"
formula=$(cat <<EOF
class RexSessions < Formula
  desc "Every Rex session and agent, on every host, one key away"
  homepage "https://github.com/$repo"
  version "$plain"
  license "MIT"

  on_macos do
    on_arm do
      url "$url/rex-sessions_darwin_arm64.tar.gz"
      sha256 "$(sum darwin_arm64)"
    end
    on_intel do
      url "$url/rex-sessions_darwin_amd64.tar.gz"
      sha256 "$(sum darwin_amd64)"
    end
  end

  on_linux do
    on_arm do
      url "$url/rex-sessions_linux_arm64.tar.gz"
      sha256 "$(sum linux_arm64)"
    end
    on_intel do
      url "$url/rex-sessions_linux_amd64.tar.gz"
      sha256 "$(sum linux_amd64)"
    end
  end

  def install
    bin.install "rexs"
    bin.install "rexs-ui" if File.exist?("rexs-ui")
    pkgshare.install "rexs.lua"
  end

  def caveats
    <<~EOS
      To add "Switch Session…" to Rex, with Ctrl-A Z:
        cp #{opt_pkgshare}/rexs.lua ~/.config/rex/
      then add to ~/.config/rex/init.lua:
        pcall(function() require("rexs").setup{ key = "ctrl+a>z" } end)
      and run: rex config reload
    EOS
  end

  test do
    assert_match "rexs $version", shell_output("#{bin}/rexs --version")
  end
end
EOF
)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
gh repo clone "$tap" "$work/tap" -- --quiet
mkdir -p "$work/tap/Formula"
printf '%s\n' "$formula" > "$work/tap/Formula/rex-sessions.rb"
cd "$work/tap"
git add Formula/rex-sessions.rb
git commit -qm "rex-sessions $version"
git push -q
cd "$root"
echo "released $version: https://github.com/$repo/releases/tag/$version"
