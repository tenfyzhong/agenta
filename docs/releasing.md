# Releasing Agenta

## Prepare the repositories

1. Merge Agenta's implementation into `main`. The tap tests its HEAD build
   against this branch.
2. Merge the Agenta formula and `scripts/update-agenta.mjs` into
   [tenfyzhong/homebrew-tap](https://github.com/tenfyzhong/homebrew-tap).
3. Set the Actions secret `HOMEBREW_TAP_TOKEN` in **tenfyzhong/agenta**.
   Use a fine-grained token limited to **tenfyzhong/homebrew-tap** with
   Contents and Pull requests read/write access. The PR job uses it only
   for the tap branch and pull request. PR tests need no secrets.

## Check the distribution locally

Run these commands from the Agenta checkout with Go 1.25+, Node.js 24,
Ruby, Git, Make and tar. Replace the example tag with your intended release.

```sh
make check
make release TAG=1.2.3
(cd dist && shasum -a 256 -c SHA256SUMS)
```

Packaging writes four `agenta-<tag>-<os>-<arch>.tar.gz` files and
`SHA256SUMS` to `dist/`. Each archive contains `agenta`, `LICENSE` and
`README.md`. To build one platform, pass `TARGET=linux-arm64`. The
manifest covers just the targets of the current invocation. Use a separate
output directory for partial builds, for example
`env DIST=dist/arm64 make release TAG=1.2.3 TARGET=linux-arm64`.
These commands do not create Git tags, publish assets or change the tap.

## Homebrew bottles

The [bottle build](../.github/workflows/homebrew-build.yml) pins the tap's
source recipe to the Git tag and computes its source archive SHA-256. Three
native runners build from that recipe.

| Runner | Bottle tag |
| --- | --- |
| macos-15 | `arm64_sequoia` |
| ubuntu-24.04 | `x86_64_linux` |
| ubuntu-24.04-arm | `arm64_linux` |

Each runner installs with `brew install --build-bottle`, checks linkage,
runs the formula tests and exports a bottle with `brew bottle --json`.
It uninstalls the staging keg and pours the exported bottle to repeat the
version, linkage and formula checks. The script expects a clean runner and
refuses to replace an existing installation. Use `make update VERSION=local`
for day-to-day development.

## Publish and retry

Push a stable Git tag such as `1.2.3` or `v1.2.3` on the intended main
commit. The archive names retain the tag. The CLI reports `1.2.3` in either
case. Use one spelling per release.

The [Release workflow](../.github/workflows/release.yml) verifies the tag
belongs to main, pins its commit, runs the [PR checks](../.github/workflows/test.yml)
and publishes the tested archives for macOS and Linux on amd64 and arm64.
The release also contains three native bottles and `agenta-bottles.json`,
which preserves Homebrew's per-platform SHA-256 digests and merge data.
It checks the remote tag again before creating a GitHub Release. Existing
published assets are never overwritten. If publication failed before a release
was created, retry against the original tag.

```sh
gh workflow run release.yml --ref main -f tag=1.2.3
```

After publication, the [Homebrew workflow](../.github/workflows/homebrew.yml)
checks out the tap, downloads the published bottles and verifies all three
SHA-256 digests against their metadata. It uses
`brew bottle --merge --write --no-commit` to update the tagged source recipe
and opens or updates a signed-off PR for `Formula/agenta.rb`.
The tap tests installation on macOS and Linux. Merge the formula PR to make
the release available to `brew upgrade tenfyzhong/tap/agenta`.

If only the tap update failed, fix the missing credential or updater and
retry just Homebrew. This reuses the existing assets without moving the tag
or rebuilding the binaries. A matching formula needs no PR.

```sh
gh workflow run homebrew.yml --ref main -f tag=1.2.3
```
