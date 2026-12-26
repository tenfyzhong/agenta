#!/usr/bin/env bash
set -euo pipefail

: "${FORMULA_PATH:?}" "${TAP_NAME:?}" "${RELEASE_TAG:?}" "${BOTTLE_ROOT_URL:?}"
brew_bin=${BREW:-brew}
version=${RELEASE_TAG#v}
if [[ ! "$version" =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; then
    echo "Expected a stable release tag" >&2
    exit 1
fi

shopt -s nullglob dotglob
entries=(*)
if [[ ${#entries[@]} -ne 0 ]]; then
    echo "Use an empty directory for bottle output" >&2
    exit 1
fi

export HOMEBREW_NO_AUTO_UPDATE=1 HOMEBREW_NO_INSTALL_CLEANUP=1
qualified="$TAP_NAME/agenta"
if "$brew_bin" list --versions "$qualified" >/dev/null 2>&1; then
    echo "Refusing to replace an existing installation of $qualified" >&2
    exit 1
fi

tap_directory=$("$brew_bin" --repository "$TAP_NAME")
formula="$tap_directory/Formula/agenta.rb"
if [[ ! -f "$formula" || -L "$formula" || "$formula" -ef "$FORMULA_PATH" ]]; then
    echo "Expected a separate regular formula file in the installed tap" >&2
    exit 1
fi
cp -p "$formula" original.rb
cleanup() {
    local status=$?
    if "$brew_bin" list --versions "$qualified" >/dev/null 2>&1; then
        "$brew_bin" uninstall --force "$qualified" || status=1
    fi
    mv -f original.rb "$formula" || status=1
    exit "$status"
}
trap cleanup EXIT
cp "$FORMULA_PATH" "$formula"

check_installation() {
    local prefix
    prefix=$("$brew_bin" --prefix "$qualified")
    if [[ "$("$prefix/bin/agenta" version)" != "$version" ]]; then
        echo "Installed Agenta version does not match $version" >&2
        return 1
    fi
    "$brew_bin" linkage --test "$qualified"
    "$brew_bin" test "$qualified"
}

"$brew_bin" install --build-bottle "$qualified"
check_installation
"$brew_bin" bottle --json --no-rebuild --root-url "$BOTTLE_ROOT_URL" "$qualified"
archives=(agenta--"$version".*.bottle.tar.gz)
metadata=(agenta--"$version".*.bottle.json)
if [[ ${#archives[@]} -ne 1 || ${#metadata[@]} -ne 1 ]]; then
    echo "Expected one bottle archive and one metadata file for $version" >&2
    exit 1
fi

"$brew_bin" uninstall --force "$qualified"
HOMEBREW_DEVELOPER=1 "$brew_bin" install --force-bottle "$PWD/${archives[0]}"
check_installation

# Homebrew uses the double hyphen locally and a single hyphen in public URLs.
mv "${archives[0]}" "${archives[0]/agenta--/agenta-}"
